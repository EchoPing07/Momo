package core

import (
	"context"
	"sync"
	"time"

	"momo/internal/comm"
)

// sessionTurnFunc executes a ready message batch for a conversation.
// tryMarkSent MUST be called right before emitting a reply bubble; if it returns false,
// the turn was already cancelled by a barge-in and must abort without sending.
type sessionTurnFunc func(ctx context.Context, convKey string, batch []comm.Message, tryMarkSent func() bool)
type sessionIdleFunc func(convKey string, reason string)

// turnGate guarantees linearizable coordination between barge-in Cancel() and bubble TryMarkSent().
type turnGate struct {
	mu        sync.Mutex
	batch     []comm.Message
	cancelFn  context.CancelFunc
	cancelled bool
	sentAny   bool
	completed bool
}

func (g *turnGate) Cancel() (shouldCarry bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancelled {
		return false
	}
	g.cancelled = true
	if g.cancelFn != nil {
		g.cancelFn()
	}
	return !g.sentAny && !g.completed
}

func (g *turnGate) TryMarkSent() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancelled {
		return false
	}
	g.sentAny = true
	return true
}

func (g *turnGate) MarkCompleted() {
	g.mu.Lock()
	g.completed = true
	g.mu.Unlock()
}

// Session is a per-conversation Actor goroutine managing serial turn dispatch,
// barge-in cancellation, un-replied batch retention, and idle dream wakeups.
// It contains NO debounce logic — debouncing belongs to `on_inbound` plugins.
type Session struct {
	convKey   string
	inboundCh chan struct{}
	batchCh   chan []comm.Message
	turnDone  chan *turnGate
	idleDurFn func() time.Duration
	onTurn    sessionTurnFunc
	onIdle    sessionIdleFunc
	stopCh    chan struct{}
	stopOnce  sync.Once
}

func NewSession(
	convKey string,
	idleDurFn func() time.Duration,
	onTurn sessionTurnFunc,
	onIdle sessionIdleFunc,
) *Session {
	s := &Session{
		convKey:   convKey,
		inboundCh: make(chan struct{}, 64),
		batchCh:   make(chan []comm.Message, 64),
		turnDone:  make(chan *turnGate, 16),
		idleDurFn: idleDurFn,
		onTurn:    onTurn,
		onIdle:    onIdle,
		stopCh:    make(chan struct{}),
	}
	go s.loop()
	return s
}

// NotifyInbound signals that a new non-dropped message arrived for this conversation.
// It immediately triggers barge-in cancellation (retaining un-replied batches) and resets the idle timer.
func (s *Session) NotifyInbound() {
	select {
	case s.inboundCh <- struct{}{}:
	case <-s.stopCh:
	}
}

// EnqueueBatch submits a ready batch of messages (from `pass` or `core.emit_batch`) for thinking.
func (s *Session) EnqueueBatch(batch []comm.Message) {
	if len(batch) == 0 {
		return
	}
	cp := make([]comm.Message, len(batch))
	copy(cp, batch)
	select {
	case s.batchCh <- cp:
	case <-s.stopCh:
	}
}

func (s *Session) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
}

func (s *Session) loop() {
	var idleTimer *time.Timer
	var idleC <-chan time.Time

	var active *turnGate
	var carried []comm.Message

	resetIdle := func() {
		d := s.idleDurFn()
		if d <= 0 {
			if idleTimer != nil {
				idleTimer.Stop()
			}
			idleC = nil
			return
		}
		if idleTimer == nil {
			idleTimer = time.NewTimer(d)
		} else {
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(d)
		}
		idleC = idleTimer.C
	}

	cancelActive := func() {
		if active == nil {
			return
		}
		if active.Cancel() {
			carried = mergeUniqueMessages(carried, active.batch)
		}
		active = nil
	}

	defer func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
		cancelActive()
	}()

	for {
		select {
		case <-s.stopCh:
			return

		case <-s.inboundCh:
			cancelActive()
			resetIdle()

		case doneGate := <-s.turnDone:
			if active == doneGate {
				active = nil
			}

		case batch := <-s.batchCh:
			cancelActive()
			resetIdle()

			merged := batch
			if len(carried) > 0 {
				merged = mergeUniqueMessages(carried, batch)
				carried = nil
			}

			turnCtx, cancel := context.WithCancel(context.Background())
			gate := &turnGate{
				batch:    merged,
				cancelFn: cancel,
			}
			active = gate

			go func(ctx context.Context, g *turnGate, b []comm.Message) {
				defer func() {
					g.MarkCompleted()
					cancel()
					select {
					case s.turnDone <- g:
					case <-s.stopCh:
					}
				}()
				s.onTurn(ctx, s.convKey, b, g.TryMarkSent)
			}(turnCtx, gate, merged)

		case <-idleC:
			idleC = nil
			if s.onIdle != nil {
				go s.onIdle(s.convKey, "nap")
			}
		}
	}
}

func mergeUniqueMessages(first, second []comm.Message) []comm.Message {
	seen := make(map[string]struct{}, len(first)+len(second))
	out := make([]comm.Message, 0, len(first)+len(second))
	appendUnique := func(list []comm.Message) {
		for _, m := range list {
			if m.ID != "" {
				if _, dup := seen[m.ID]; dup {
					continue
				}
				seen[m.ID] = struct{}{}
			}
			out = append(out, m)
		}
	}
	appendUnique(first)
	appendUnique(second)
	return out
}
