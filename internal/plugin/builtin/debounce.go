package builtin

import (
	"context"
	"sync"
	"time"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
)

type debounceBucket struct {
	msgs  []comm.Message
	timer *time.Timer
	gen   uint64
}

// DebouncePlugin buffers rapid consecutive messages per conversation using `on_inbound` hold
// and flushes the merged batch back to core via `CoreHost.EmitBatch`.
type DebouncePlugin struct {
	plugin.BasePlugin
	cfgMgr *config.Manager
	host   plugin.CoreHost

	mu      sync.Mutex
	buffers map[string]*debounceBucket
	closed  bool
}

func NewDebouncePlugin(cfgMgr *config.Manager, host plugin.CoreHost) *DebouncePlugin {
	return &DebouncePlugin{
		cfgMgr:  cfgMgr,
		host:    host,
		buffers: make(map[string]*debounceBucket),
	}
}

func (p *DebouncePlugin) currentCfg() config.DebounceConfig {
	if p.cfgMgr == nil {
		return config.DebounceConfig{Enabled: true, WaitMs: 4500}
	}
	return p.cfgMgr.Get().Plugins.Builtin.Debounce
}

func (p *DebouncePlugin) Name() string        { return "debounce" }
func (p *DebouncePlugin) Version() string     { return "0.2.0" }
func (p *DebouncePlugin) Description() string { return "连发攒批防抖插件（on_inbound 扣留合并后通过 core.emit_batch 批量送入核心）" }
func (p *DebouncePlugin) Kind() string        { return "builtin" }
func (p *DebouncePlugin) Hooks() []plugin.HookName {
	return []plugin.HookName{plugin.HookOnInbound}
}
func (p *DebouncePlugin) Tools() []plugin.ToolSpec { return nil }
func (p *DebouncePlugin) Enabled() bool            { return p.currentCfg().Enabled }
func (p *DebouncePlugin) Status() string {
	if p.Enabled() {
		return "running"
	}
	return "disabled"
}

func (p *DebouncePlugin) ConfigSnapshot() map[string]any {
	c := p.currentCfg()
	return map[string]any{
		"enabled": c.Enabled,
		"wait_ms": c.WaitMs,
	}
}

func (p *DebouncePlugin) OnInbound(_ context.Context, in plugin.InboundInput) (plugin.InboundResult, error) {
	cfg := p.currentCfg()
	if !cfg.Enabled || cfg.WaitMs <= 0 || p.host == nil {
		return plugin.InboundResult{
			Action:  "pass",
			Message: &in.Message,
		}, nil
	}

	wait := time.Duration(cfg.WaitMs) * time.Millisecond
	convKey := in.Message.ConvKey

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return plugin.InboundResult{Action: "pass", Message: &in.Message}, nil
	}
	b, ok := p.buffers[convKey]
	if !ok {
		b = &debounceBucket{}
		p.buffers[convKey] = b
	}
	b.msgs = append(b.msgs, in.Message)
	b.gen++
	myGen := b.gen
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer = time.AfterFunc(wait, func() {
		p.flush(convKey, b, myGen)
	})
	bufferedCount := len(b.msgs)
	p.mu.Unlock()

	return plugin.InboundResult{
		Action:  "hold",
		Message: &in.Message,
		Reason:  "debounce buffering",
		Meta: map[string]any{
			"debounce_wait_ms": cfg.WaitMs,
			"buffered_count":   bufferedCount,
		},
	}, nil
}

func (p *DebouncePlugin) flush(convKey string, target *debounceBucket, expectedGen uint64) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	cur, ok := p.buffers[convKey]
	if !ok || cur != target || cur.gen != expectedGen {
		p.mu.Unlock()
		return
	}
	batch := cur.msgs
	delete(p.buffers, convKey)
	p.mu.Unlock()

	if len(batch) > 0 && p.host != nil {
		p.host.EmitBatch(convKey, batch)
	}
}

func (p *DebouncePlugin) Close() error {
	p.mu.Lock()
	p.closed = true
	for k, b := range p.buffers {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(p.buffers, k)
	}
	p.mu.Unlock()
	return nil
}
