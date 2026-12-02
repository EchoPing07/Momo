package core

import (
	"sync"
	"time"

	"momo/internal/comm"
)

type Event struct {
	Type      string    `json:"type"` // "message" | "trace" | "dream" | "contacts_updated" | "status"
	Data      any       `json:"data"`
	Timestamp time.Time `json:"timestamp"`
}

type ReplyTrace struct {
	TargetConv    string                `json:"target_conv"`
	TargetChannel string                `json:"target_channel"`
	Intent        string                `json:"intent"`
	ReplyerText   string                `json:"replyer_text"`
	Bubbles       []comm.OutgoingBubble `json:"bubbles,omitempty"`
	SentCount     int                   `json:"sent_count"`
}

type TurnTrace struct {
	ID              string              `json:"id"`
	ConvKey         string              `json:"conv_key"`
	Channel         string              `json:"channel"`
	Timestamp       time.Time           `json:"timestamp"`
	Status          string              `json:"status"` // "thinking" | "replied" | "ignored" | "interrupted" | "dropped" | "error"
	IncomingCount   int                 `json:"incoming_count"`
	IncomingPreview string              `json:"incoming_preview"`
	Person          *comm.Person        `json:"person,omitempty"`
	Group           *comm.Group         `json:"group,omitempty"`
	StrangerCreated bool                `json:"stranger_created,omitempty"`
	PluginsRun      map[string][]string `json:"plugins_run,omitempty"`
	PlannerRaw      string              `json:"planner_raw,omitempty"`
	PlannerDecision *PlannerDecision    `json:"planner_decision,omitempty"`
	ToolCalls       []ToolHistoryItem   `json:"tool_calls,omitempty"`
	ReplyerText     string              `json:"replyer_text,omitempty"`
	Replies         []ReplyTrace        `json:"replies,omitempty"`
	Error           string              `json:"error,omitempty"`
	DurationMs      int64               `json:"duration_ms"`
}

type DreamLogEntry struct {
	ID           string    `json:"id"`
	ConvKey      string    `json:"conv_key"`
	Reason       string    `json:"reason"` // "nap" | "deep_dream" | "manual"
	Timestamp    time.Time `json:"timestamp"`
	NewMessages  int       `json:"new_messages"`
	Skipped      bool      `json:"skipped"`
	SkipReason   string    `json:"skip_reason,omitempty"`
	Summary      string    `json:"summary"`
	UpdatedFiles []string  `json:"updated_files,omitempty"`
	Error        string    `json:"error,omitempty"`
}

type EventBus struct {
	mu   sync.RWMutex
	subs map[chan Event]struct{}
}

func NewEventBus() *EventBus {
	return &EventBus{
		subs: make(map[chan Event]struct{}),
	}
}

func (b *EventBus) Subscribe() chan Event {
	ch := make(chan Event, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *EventBus) Unsubscribe(ch chan Event) {
	b.mu.Lock()
	if _, ok := b.subs[ch]; ok {
		delete(b.subs, ch)
		close(ch)
	}
	b.mu.Unlock()
}

func (b *EventBus) Publish(evType string, data any) {
	ev := Event{
		Type:      evType,
		Data:      data,
		Timestamp: time.Now(),
	}
	b.mu.RLock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Drop for slow subscriber instead of blocking core pipeline
		}
	}
	b.mu.RUnlock()
}
