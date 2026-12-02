package builtin

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
)

type captureHost struct {
	mu      sync.Mutex
	batches [][]comm.Message
	convKey string
	doneCh  chan struct{}
}

func (h *captureHost) EmitBatch(convKey string, batch []comm.Message) {
	h.mu.Lock()
	h.convKey = convKey
	cp := append([]comm.Message(nil), batch...)
	h.batches = append(h.batches, cp)
	ch := h.doneCh
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *captureHost) LLMCall(context.Context, string, string, string, []string) (string, error) {
	return "", nil
}
func (h *captureHost) ContactGet(string, string) (map[string]any, error) { return nil, nil }
func (h *captureHost) ProactiveSend(context.Context, string, string, string) error {
	return nil
}
func (h *captureHost) RunDream(context.Context, string, string, bool) (*plugin.DreamReport, error) {
	return nil, nil
}
func (h *captureHost) Contacts() *comm.ContactManager { return nil }

func TestDebouncePluginHoldAndEmitBatch(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("plugins:\n  builtin:\n    debounce:\n      enabled: true\n      wait_ms: 80\n"), 0o644)
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	host := &captureHost{doneCh: make(chan struct{}, 2)}
	dp := NewDebouncePlugin(cfgMgr, host)
	defer dp.Close()

	// Send 3 rapid messages within the debounce window -> all should return "hold"
	for i, txt := range []string{"在吗", "周六下午打不打球", "带护膝哦"} {
		res, err := dp.OnInbound(context.Background(), plugin.InboundInput{
			Message: comm.Message{
				ID:       "m" + string(rune('1'+i)),
				ConvKey:  "dm:zhangsan",
				Segments: []comm.Segment{{Type: comm.SegText, Text: txt}},
			},
		})
		if err != nil {
			t.Fatalf("OnInbound %d: %v", i, err)
		}
		if res.Action != "hold" {
			t.Fatalf("expected action=hold for msg %d, got %q", i, res.Action)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Wait for debounce timer to flush once
	select {
	case <-host.doneCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for EmitBatch")
	}

	time.Sleep(120 * time.Millisecond)

	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.batches) != 1 {
		t.Fatalf("expected exactly 1 emitted batch, got %d", len(host.batches))
	}
	if host.convKey != "dm:zhangsan" || len(host.batches[0]) != 3 {
		t.Fatalf("expected 3 merged messages for dm:zhangsan, got conv=%q len=%d", host.convKey, len(host.batches[0]))
	}
	if host.batches[0][0].ID != "m1" || host.batches[0][1].ID != "m2" || host.batches[0][2].ID != "m3" {
		t.Fatalf("unexpected message order: %+v", host.batches[0])
	}
}

func TestDebouncePluginDisabledPassesImmediately(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("plugins:\n  builtin:\n    debounce:\n      enabled: true\n      wait_ms: 500\n"), 0o644)
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	host := &captureHost{}
	dp := NewDebouncePlugin(cfgMgr, host)
	defer dp.Close()

	// Disable live via config manager
	disabled := false
	if err := cfgMgr.UpdateBuiltinPlugin(config.BuiltinPluginUpdate{
		Name:    "debounce",
		Enabled: &disabled,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := dp.OnInbound(context.Background(), plugin.InboundInput{
		Message: comm.Message{ID: "m1", ConvKey: "dm:zhangsan"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "pass" {
		t.Fatalf("expected action=pass when disabled, got %q", res.Action)
	}
}
