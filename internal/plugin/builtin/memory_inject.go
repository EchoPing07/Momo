package builtin

import (
	"context"
	"fmt"
	"sort"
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
func (p *MemoryInjectPlugin) Version() string     { return "0.3.0" }
func (p *MemoryInjectPlugin) Description() string { return "热读取并注入自我设定、人物分层记忆（总体+渠道）与群名片，并提供人物称呼/外号更新工具" }
func (p *MemoryInjectPlugin) Kind() string        { return "builtin" }
func (p *MemoryInjectPlugin) Hooks() []plugin.HookName {
	return []plugin.HookName{plugin.HookBeforeThink}
}
func (p *MemoryInjectPlugin) Tools() []plugin.ToolSpec {
	return []plugin.ToolSpec{
		{
			Name:        "update_person_profile",
			Description: "更新人物名字或外号：当你得知某位朋友的真实称呼/名字，或想给对方记住一个外号时调用",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"person_id": map[string]any{
						"type":        "string",
						"description": "人物 ID（必填，见人物名片中的 id）",
					},
					"name": map[string]any{
						"type":        "string",
						"description": "新的显示名字（可选，当得知对方真实名字或更准确称呼时填写）",
					},
					"add_aliases": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "要追加记住的外号或昵称列表（可选）",
					},
				},
				"required": []string{"person_id"},
			},
		},
	}
}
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
	currentScope := comm.FormatMemoryScope(in.Channel, in.ConvKey)

	if in.PersonID != "" {
		if person, err := p.contacts.GetPerson(in.PersonID); err == nil {
			var b strings.Builder
			fmt.Fprintf(&b, "【当前对话人物名片】id=%s, 名字=%s", person.ID, person.Name)
			if len(person.Aliases) > 0 {
				fmt.Fprintf(&b, ", 外号=%s", strings.Join(person.Aliases, "/"))
			}
			if person.Relation != "" {
				fmt.Fprintf(&b, ", 关系=%s", person.Relation)
			}
			b.WriteString("\n")
			if strings.TrimSpace(person.OwnerNotes) != "" {
				fmt.Fprintf(&b, "- 统筹者备注（不可违背）：%s\n", strings.TrimSpace(person.OwnerNotes))
			}
			if strings.TrimSpace(person.LongTermMemory) != "" {
				fmt.Fprintf(&b, "- 总体记忆：\n%s\n", strings.TrimSpace(person.LongTermMemory))
			}
			if len(person.ChannelMemories) > 0 {
				scopes := make([]string, 0, len(person.ChannelMemories))
				for sc, body := range person.ChannelMemories {
					if strings.TrimSpace(sc) != "" && strings.TrimSpace(body) != "" {
						scopes = append(scopes, sc)
					}
				}
				sort.Strings(scopes)
				if len(scopes) > 0 {
					fmt.Fprintf(&b, "- 全部渠道记忆（当前会话场景：%s）：\n", currentScope)
					for _, sc := range scopes {
						marker := ""
						if sc == currentScope {
							marker = "（当前会话）"
						}
						fmt.Fprintf(&b, "### %s%s\n%s\n", sc, marker, strings.TrimSpace(person.ChannelMemories[sc]))
					}
				}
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

func (p *MemoryInjectPlugin) ExecuteTool(_ context.Context, in plugin.ToolCallInput) (plugin.ToolCallResult, error) {
	if in.ToolName != "update_person_profile" {
		err := fmt.Errorf("unknown tool %q", in.ToolName)
		return plugin.ToolCallResult{Error: err.Error()}, err
	}
	if p.contacts == nil {
		err := fmt.Errorf("contacts manager not configured")
		return plugin.ToolCallResult{Error: err.Error()}, err
	}

	personID, _ := in.Args["person_id"].(string)
	personID = strings.TrimSpace(personID)
	if personID == "" {
		err := fmt.Errorf("person_id 不能为空")
		return plugin.ToolCallResult{Error: err.Error()}, err
	}

	name, _ := in.Args["name"].(string)
	name = strings.TrimSpace(name)

	var addAliases []string
	switch v := in.Args["add_aliases"].(type) {
	case []string:
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				addAliases = append(addAliases, s)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					addAliases = append(addAliases, trimmed)
				}
			}
		}
	case string:
		for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '，' || r == '/' }) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				addAliases = append(addAliases, trimmed)
			}
		}
	}

	if name == "" && len(addAliases) == 0 {
		err := fmt.Errorf("请至少提供 name 或 add_aliases")
		return plugin.ToolCallResult{Error: err.Error()}, err
	}

	updated, err := p.contacts.UpdatePersonIdentityByBot(personID, name, addAliases)
	if err != nil {
		return plugin.ToolCallResult{Error: err.Error()}, err
	}

	aliasDesc := "无"
	if len(updated.Aliases) > 0 {
		aliasDesc = strings.Join(updated.Aliases, "、")
	}
	return plugin.ToolCallResult{
		Output: fmt.Sprintf("已更新人物名片 %s：当前名字为「%s」，外号：%s。", updated.ID, updated.Name, aliasDesc),
	}, nil
}
