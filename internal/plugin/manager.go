package plugin

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"momo/internal/comm"
)

type Manager struct {
	mu      sync.RWMutex
	plugins []Plugin
}

func NewManager() *Manager {
	return &Manager{}
}

func (m *Manager) Register(p Plugin) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plugins = append(m.plugins, p)
}

// LoadExternalDir scans plugins/*/plugin.yaml and loads external subprocess plugins.
func (m *Manager) LoadExternalDir(dir string, host CoreHost) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		manifestPath := filepath.Join(dir, entry.Name(), "plugin.yaml")
		if _, err := os.Stat(manifestPath); err != nil {
			continue
		}
		ep, err := LoadExternalPlugin(manifestPath, host)
		if err != nil {
			log.Printf("[plugin] failed loading %s: %v", manifestPath, err)
			continue
		}
		m.Register(ep)
	}
	return nil
}

func (m *Manager) ListInfo() []PluginInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]PluginInfo, 0, len(m.plugins))
	for _, p := range m.plugins {
		info := PluginInfo{
			Name:        p.Name(),
			Version:     p.Version(),
			Description: p.Description(),
			Kind:        p.Kind(),
			Hooks:       p.Hooks(),
			Tools:       p.Tools(),
			Enabled:     p.Enabled(),
			Status:      p.Status(),
		}
		if cp, ok := p.(ConfigurablePlugin); ok {
			info.Config = cp.ConfigSnapshot()
		}
		out = append(out, info)
	}
	return out
}

func (m *Manager) AllTools() []ToolSpec {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var specs []ToolSpec
	for _, p := range m.plugins {
		if !p.Enabled() || p.Status() != "running" {
			continue
		}
		specs = append(specs, p.Tools()...)
	}
	return specs
}

func (m *Manager) snapshotForHook(hook HookName) []Plugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var list []Plugin
	for _, p := range m.plugins {
		if !p.Enabled() || p.Status() != "running" {
			continue
		}
		if slices.Contains(p.Hooks(), hook) {
			list = append(list, p)
		}
	}
	return list
}

func (m *Manager) RunOnInbound(ctx context.Context, in InboundInput) (InboundResult, []string) {
	curr := in
	var ran []string
	for _, p := range m.snapshotForHook(HookOnInbound) {
		res, err := p.OnInbound(ctx, curr)
		if err != nil {
			log.Printf("[plugin:%s] on_inbound error (isolated): %v", p.Name(), err)
			continue
		}
		ran = append(ran, p.Name())
		if res.Action == "drop" || res.Action == "hold" {
			return res, ran
		}
		if res.Message != nil {
			curr.Message = *res.Message
		}
	}
	return InboundResult{Action: "pass", Message: &curr.Message}, ran
}

func (m *Manager) RunBeforeThink(ctx context.Context, in BeforeThinkInput) ([]string, []string) {
	var snippets []string
	var ran []string
	for _, p := range m.snapshotForHook(HookBeforeThink) {
		res, err := p.BeforeThink(ctx, in)
		if err != nil {
			log.Printf("[plugin:%s] before_think error (isolated): %v", p.Name(), err)
			continue
		}
		ran = append(ran, p.Name())
		snippets = append(snippets, res.PromptSnippets...)
	}
	return snippets, ran
}

func (m *Manager) RunTool(ctx context.Context, in ToolCallInput) (ToolCallResult, string, error) {
	m.mu.RLock()
	var target Plugin
	for _, p := range m.plugins {
		if !p.Enabled() || p.Status() != "running" {
			continue
		}
		for _, t := range p.Tools() {
			if t.Name == in.ToolName {
				target = p
				break
			}
		}
		if target != nil {
			break
		}
	}
	m.mu.RUnlock()

	if target == nil {
		return ToolCallResult{Error: fmt.Sprintf("tool %q not found", in.ToolName)}, "", fmt.Errorf("tool %q not found", in.ToolName)
	}
	res, err := target.ExecuteTool(ctx, in)
	return res, target.Name(), err
}

func (m *Manager) RunBeforeSend(ctx context.Context, in BeforeSendInput) ([]comm.OutgoingBubble, []string) {
	bubbles := in.Bubbles
	if len(bubbles) == 0 && in.Text != "" {
		bubbles = []comm.OutgoingBubble{{Text: in.Text}}
	}
	var ran []string
	for _, p := range m.snapshotForHook(HookBeforeSend) {
		curr := in
		curr.Bubbles = bubbles
		res, err := p.BeforeSend(ctx, curr)
		if err != nil {
			log.Printf("[plugin:%s] before_send error (isolated): %v", p.Name(), err)
			continue
		}
		ran = append(ran, p.Name())
		if res.Intercepted {
			return nil, ran
		}
		if len(res.Bubbles) > 0 {
			bubbles = res.Bubbles
		}
	}
	return bubbles, ran
}

func (m *Manager) RunOnIdle(ctx context.Context, in OnIdleInput) ([]OnIdleResult, []string) {
	var results []OnIdleResult
	var ran []string
	for _, p := range m.snapshotForHook(HookOnIdle) {
		res, err := p.OnIdle(ctx, in)
		if err != nil {
			log.Printf("[plugin:%s] on_idle error (isolated): %v", p.Name(), err)
			continue
		}
		ran = append(ran, p.Name())
		if res.Handled {
			results = append(results, res)
		}
	}
	return results, ran
}

func (m *Manager) CloseAll() {
	m.mu.RLock()
	list := append([]Plugin(nil), m.plugins...)
	m.mu.RUnlock()
	for _, p := range list {
		_ = p.Close()
	}
}
