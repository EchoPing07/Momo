package builtin

import (
	"context"
	"fmt"
	"strings"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
)

type MemoryInjectPlugin struct {
	plugin.BasePlugin
	cfgMgr   *config.Manager
	contacts *comm.ContactManager
}

func NewMemoryInjectPlugin(cfgMgr *config.Manager, contacts *comm.ContactManager) *MemoryInjectPlugin {
	return &MemoryInjectPlugin{cfgMgr: cfgMgr, contacts: contacts}
}

func (p *MemoryInjectPlugin) currentCfg() config.MemoryInjectConfig {
	if p.cfgMgr == nil {
		return config.MemoryInjectConfig{Enabled: true, RecentMessages: 20}
	}
	return p.cfgMgr.Get().Plugins.Builtin.MemoryInject
}

func (p *MemoryInjectPlugin) Name() string        { return "memory_inject" }
func (p *MemoryInjectPlugin) Version() string     { return "0.2.0" }
func (p *MemoryInjectPlugin) Description() string { return "热读取并注入自我设定、人物/群名片与近期上下文" }
func (p *MemoryInjectPlugin) Kind() string        { return "builtin" }
func (p *MemoryInjectPlugin) Hooks() []plugin.HookName {
	return []plugin.HookName{plugin.HookBeforeThink}
}
func (p *MemoryInjectPlugin) Tools() []plugin.ToolSpec { return nil }
func (p *MemoryInjectPlugin) Enabled() bool            { return p.currentCfg().Enabled }
func (p *MemoryInjectPlugin) Status() string {
	if p.Enabled() {
		return "running"
	}
	return "disabled"
}

func (p *MemoryInjectPlugin) ConfigSnapshot() map[string]any {
	c := p.currentCfg()
	return map[string]any{
		"enabled":         c.Enabled,
		"recent_messages": c.RecentMessages,
	}
}

func (p *MemoryInjectPlugin) BeforeThink(_ context.Context, in plugin.BeforeThinkInput) (plugin.BeforeThinkResult, error) {
	if p.contacts == nil {
		return plugin.BeforeThinkResult{}, nil
	}
	var snippets []string

	if in.PersonID != "" {
		if person, err := p.contacts.GetPerson(in.PersonID); err == nil {
			var b strings.Builder
			fmt.Fprintf(&b, "【当前对话人物名片】id=%s, 名字=%s", person.ID, person.Name)
			if len(person.Aliases) > 0 {
				fmt.Fprintf(&b, ", 昵称=%s", strings.Join(person.Aliases, "/"))
			}
			if person.Relation != "" {
				fmt.Fprintf(&b, ", 关系=%s", person.Relation)
			}
			b.WriteString("\n")
			if strings.TrimSpace(person.OwnerNotes) != "" {
				fmt.Fprintf(&b, "- 统筹者备注（不可违背）：%s\n", strings.TrimSpace(person.OwnerNotes))
			}
			if strings.TrimSpace(person.LongTermMemory) != "" {
				fmt.Fprintf(&b, "- 长期记忆：\n%s\n", strings.TrimSpace(person.LongTermMemory))
			}
			snippets = append(snippets, strings.TrimSpace(b.String()))
		}
	}

	if in.GroupID != "" {
		if group, err := p.contacts.GetGroup(in.GroupID); err == nil {
			var b strings.Builder
			fmt.Fprintf(&b, "【当前群聊名片】id=%s, 群名=%s\n", group.ID, group.Name)
			if strings.TrimSpace(group.OwnerNotes) != "" {
				fmt.Fprintf(&b, "- 群规与统筹者备注（不可违背）：%s\n", strings.TrimSpace(group.OwnerNotes))
			}
			if strings.TrimSpace(group.GroupMemory) != "" {
				fmt.Fprintf(&b, "- 群记忆与共同梗：\n%s\n", strings.TrimSpace(group.GroupMemory))
			}
			snippets = append(snippets, strings.TrimSpace(b.String()))
		}
	}

	return plugin.BeforeThinkResult{PromptSnippets: snippets}, nil
}
