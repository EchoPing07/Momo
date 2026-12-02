package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

type wsState struct {
	sessionID string
	lastSeq   atomic.Int64
}

func (c *Channel) runWebSocketLoop(ctx context.Context) {
	defer c.wg.Done()

	state := &wsState{}
	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			c.setStatus("stopped", "")
			return
		}

		c.setStatus("connecting", "")
		connectedOnce, closeCode, err := c.runWebSocketSession(ctx, state)
		if ctx.Err() != nil {
			c.setStatus("stopped", "")
			return
		}
		if connectedOnce {
			backoff = time.Second
		}

		// Handle QQ official gateway close codes (aligned with QQ API v2 & MaiBot-QQ-Adapter).
		waitDur := backoff
		if closeCode != 0 {
			switch {
			case closeCode == 4914 || closeCode == 4915:
				msg := fmt.Sprintf("QQ 网关不可恢复断开 (code=%d)，请检查机器人上线状态及权限", closeCode)
				log.Printf("[qq] %s", msg)
				c.setStatus("error", msg)
				return
			case closeCode == 4004:
				if api := c.getAPI(); api != nil {
					api.tokens.Invalidate()
				}
			case closeCode == 4006 || closeCode == 4007 || closeCode == 4009 || (closeCode >= 4900 && closeCode <= 4913):
				state.sessionID = ""
				state.lastSeq.Store(0)
				if api := c.getAPI(); api != nil {
					api.tokens.Invalidate()
				}
			case closeCode == 4008:
				if waitDur < 60*time.Second {
					waitDur = 60 * time.Second
				}
			}
		}

		if err != nil {
			log.Printf("[qq] websocket session ended (close_code=%d): %v (reconnecting in %s)", closeCode, err, waitDur)
			c.setStatus("error", err.Error())
		} else {
			log.Printf("[qq] websocket session closed cleanly (close_code=%d, reconnecting in %s)", closeCode, waitDur)
		}

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			c.setStatus("stopped", "")
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *Channel) runWebSocketSession(ctx context.Context, state *wsState) (bool, int, error) {
	api := c.getAPI()
	if api == nil {
		return false, 0, errors.New("qq api client not initialized")
	}

	gw, err := api.GetGateway(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("get gateway: %w", err)
	}
	gwURL := strings.TrimSpace(gw.URL)
	if gwURL == "" {
		return false, 0, errors.New("empty gateway url returned by qq")
	}

	tok, err := api.tokens.GetToken(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("get access token: %w", err)
	}

	dialer := c.wsDialer
	if dialer == nil {
		dialer = websocket.DefaultDialer
	}
	conn, resp, err := dialer.DialContext(ctx, gwURL, nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return false, 0, fmt.Errorf("dial gateway %s: %w", gwURL, err)
	}

	// Ensure context cancellation immediately closes the socket so ReadMessage unblocks.
	sessionDone := make(chan struct{})
	defer close(sessionDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-sessionDone:
		}
	}()
	defer conn.Close()

	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(v)
	}

	// 1. Wait for OpCode 10 Hello
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, helloRaw, err := conn.ReadMessage()
	if err != nil {
		return false, extractWSCloseCode(err), fmt.Errorf("read hello: %w", err)
	}
	_ = conn.SetReadDeadline(time.Time{})

	var helloPayload Payload
	if err := json.Unmarshal(helloRaw, &helloPayload); err != nil {
		return false, 0, fmt.Errorf("decode hello: %w", err)
	}
	if helloPayload.Op != OpHello {
		return false, 0, fmt.Errorf("expected op=10 hello, got op=%d", helloPayload.Op)
	}
	var hello HelloData
	if err := json.Unmarshal(helloPayload.D, &hello); err != nil {
		return false, 0, fmt.Errorf("decode hello data: %w", err)
	}
	hbInterval := time.Duration(hello.HeartbeatInterval) * time.Millisecond
	if hbInterval <= 0 {
		hbInterval = 30 * time.Second
	}

	// 2. Send OpCode 6 Resume (if we have a session) or OpCode 2 Identify
	authToken := "QQBot " + tok
	resuming := false
	if state.sessionID != "" && state.lastSeq.Load() > 0 {
		resuming = true
		resume := ResumePayload{
			Op: OpResume,
			D: ResumeData{
				Token:     authToken,
				SessionID: state.sessionID,
				Seq:       state.lastSeq.Load(),
			},
		}
		if err := writeJSON(resume); err != nil {
			return false, extractWSCloseCode(err), fmt.Errorf("send resume: %w", err)
		}
		log.Printf("[qq] sent gateway resume (session=%s seq=%d)", state.sessionID, state.lastSeq.Load())
	} else {
		intents := c.effectiveIntents()
		identify := IdentifyPayload{
			Op: OpIdentify,
			D: IdentifyData{
				Token:   authToken,
				Intents: intents,
				Shard:   [2]int{0, 1},
				Properties: map[string]string{
					"$os":      runtime.GOOS,
					"$browser": "momo",
					"$device":  "momo",
				},
			},
		}
		if err := writeJSON(identify); err != nil {
			return false, extractWSCloseCode(err), fmt.Errorf("send identify: %w", err)
		}
		log.Printf("[qq] sent gateway identify (intents=%d, C2C+Group only)", intents)
	}

	// 3. Start periodic heartbeat loop
	var missedACKs atomic.Int32
	sendHeartbeat := func() error {
		seq := state.lastSeq.Load()
		var d *int64
		if seq > 0 {
			d = &seq
		}
		return writeJSON(HeartbeatPayload{Op: OpHeartbeat, D: d})
	}

	hbStop := make(chan struct{})
	defer close(hbStop)
	go func() {
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-hbStop:
				return
			case <-ticker.C:
				if missedACKs.Add(1) > 2 {
					log.Printf("[qq] gateway heartbeat ACK timeout, closing to reconnect")
					_ = conn.Close()
					return
				}
				if err := sendHeartbeat(); err != nil {
					log.Printf("[qq] send heartbeat failed: %v", err)
					_ = conn.Close()
					return
				}
			}
		}
	}()

	// 4. Main event read loop
	connectedOnce := false
	for {
		_, rawMsg, err := conn.ReadMessage()
		if err != nil {
			return connectedOnce, extractWSCloseCode(err), err
		}
		var payload Payload
		if err := json.Unmarshal(rawMsg, &payload); err != nil {
			log.Printf("[qq] decode gateway payload error: %v", err)
			continue
		}
		if payload.S > 0 {
			state.lastSeq.Store(payload.S)
		}

		switch payload.Op {
		case OpDispatch:
			switch payload.T {
			case EventReady:
				var ready ReadyEvent
				if err := json.Unmarshal(payload.D, &ready); err == nil {
					state.sessionID = ready.SessionID
					c.setBotUser(ready.User)
					log.Printf("[qq] gateway READY (bot=%s id=%s session=%s)", ready.User.Username, ready.User.ID, ready.SessionID)
				}
				resuming = false
				connectedOnce = true
				c.setStatus("online", "")
			case EventResumed:
				resuming = false
				connectedOnce = true
				c.setStatus("online", "")
				log.Printf("[qq] gateway RESUMED (session=%s)", state.sessionID)
			default:
				// Replayed events during Resume may arrive before RESUMED; mark online immediately.
				if resuming {
					resuming = false
					connectedOnce = true
					c.setStatus("online", "")
				}
				go c.handleDispatchEvent(ctx, payload)
			}

		case OpHeartbeat:
			_ = sendHeartbeat()

		case OpHeartbeatACK:
			missedACKs.Store(0)

		case OpReconnect:
			log.Printf("[qq] gateway requested RECONNECT (op=7)")
			return connectedOnce, 0, nil

		case OpInvalidSession:
			var resumable bool
			_ = json.Unmarshal(payload.D, &resumable)
			log.Printf("[qq] gateway INVALID SESSION (op=9, resumable=%v)", resumable)
			if !resumable {
				state.sessionID = ""
				state.lastSeq.Store(0)
				api.tokens.Invalidate()
			}
			return connectedOnce, 0, errors.New("qq gateway invalid session")
		}
	}
}

func extractWSCloseCode(err error) int {
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return 0
}
