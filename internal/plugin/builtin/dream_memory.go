package builtin

import (
	"context"

	"momo/internal/config"
	"momo/internal/plugin"
)

type DreamMemoryPlugin struct {
	plugin.BasePlugin
	cfgMgr *config.Manager
	host   plugin.CoreHost
}

func NewDreamMemoryPlugin(cfgMgr *config.Manager, host plugin.CoreHost) *DreamMemoryPlugin {
	return &DreamMemoryPlugin{cfgMgr: cfgMgr, host: host}
}

func (p *DreamMemoryPlugin) currentCfg() config.DreamMemoryConfig {
	if p.cfgMgr == nil {
		return config.DreamMemoryConfig{Enabled: true}
	}
	return p.cfgMgr.Get().Plugins.Builtin.DreamMemory
}

func (p *DreamMemoryPlugin) Name() string        { return "dream_memory" }
func (p *DreamMemoryPlugin) Version() string     { return "0.2.0" }
func (p *DreamMemoryPlugin) Description() string { return "安静 5 分钟后自动做梦复盘，精简人物/群长期记忆" }
func (p *DreamMemoryPlugin) Kind() string        { return "builtin" }
func (p *DreamMemoryPlugin) Hooks() []plugin.HookName {
	return []plugin.HookName{plugin.HookOnIdle}
}
func (p *DreamMemoryPlugin) Tools() []plugin.ToolSpec { return nil }
func (p *DreamMemoryPlugin) Enabled() bool            { return p.currentCfg().Enabled }
func (p *DreamMemoryPlugin) Status() string {
	if p.Enabled() {
		return "running"
	}
	return "disabled"
}

func (p *DreamMemoryPlugin) ConfigSnapshot() map[string]any {
	c := p.currentCfg()
	return map[string]any{
		"enabled": c.Enabled,
	}
}

func (p *DreamMemoryPlugin) OnIdle(ctx context.Context, in plugin.OnIdleInput) (plugin.OnIdleResult, error) {
	if p.host == nil || in.ConvKey == "" {
		return plugin.OnIdleResult{}, nil
	}
	report, err := p.host.RunDream(ctx, in.ConvKey, in.Reason, in.Force)
	if err != nil {
		return plugin.OnIdleResult{}, err
	}
	if report == nil || report.Skipped {
		return plugin.OnIdleResult{Handled: false}, nil
	}
	return plugin.OnIdleResult{
		Handled:      true,
		Summary:      report.Summary,
		UpdatedFiles: report.UpdatedFiles,
	}, nil
}
