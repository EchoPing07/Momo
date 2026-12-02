package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"momo/internal/comm"
	"momo/internal/plugin"
)

type PlannerAction struct {
	Type          string         `json:"type"` // "ignore" | "use_tool" | "reply"
	TargetConv    string         `json:"target_conv,omitempty"`
	TargetPerson  string         `json:"target_person,omitempty"`
	TargetChannel string         `json:"target_channel,omitempty"`
	Intent        string         `json:"intent,omitempty"`
	ToolName      string         `json:"tool_name,omitempty"`
	Args          map[string]any `json:"args,omitempty"`
}

type PlannerDecision struct {
	Thought string          `json:"thought"`
	Actions []PlannerAction `json:"actions"`
}

type DreamLLMOutput struct {
	Summary        string            `json:"summary"`
	PersonMemories map[string]string `json:"person_memories,omitempty"`
	GroupMemory    string            `json:"group_memory,omitempty"`
}

type ToolHistoryItem struct {
	ToolName string         `json:"tool_name"`
	Args     map[string]any `json:"args,omitempty"`
	Output   string         `json:"output"`
	Plugin   string         `json:"plugin,omitempty"`
}

type Brain struct {
	llm       *LLMClient
	agentName string
}

func NewBrain(llm *LLMClient, agentName string) *Brain {
	if strings.TrimSpace(agentName) == "" {
		agentName = "毛毛"
	}
	return &Brain{llm: llm, agentName: agentName}
}

type PlannerInput struct {
	ConvKey        string
	Channel        string
	IsGroup        bool
	SelfProfile    string
	PluginSnippets []string
	RecentMessages []comm.Message
	IncomingBatch  []comm.Message
	Tools          []plugin.ToolSpec
	ToolHistory    []ToolHistoryItem
}

func (b *Brain) Plan(ctx context.Context, in PlannerInput) (*PlannerDecision, string, error) {
	var sys strings.Builder
	fmt.Fprintf(&sys, "你是「%s」的决策大脑（Planner）。你像一个拿着手机看聊天记录的真实朋友，负责阅读消息、人物/群名片和上下文，并决定下一步行动。\n\n", b.agentName)
	sys.WriteString("【你的自我设定】\n")
	sys.WriteString(strings.TrimSpace(in.SelfProfile))
	sys.WriteString("\n\n")

	if len(in.PluginSnippets) > 0 {
		sys.WriteString("【上下文与名片信息】\n")
		for _, s := range in.PluginSnippets {
			if strings.TrimSpace(s) != "" {
				sys.WriteString(strings.TrimSpace(s))
				sys.WriteString("\n\n")
			}
		}
	}

	if len(in.Tools) > 0 {
		sys.WriteString("【可用工具列表】\n")
		for _, t := range in.Tools {
			paramBytes, _ := json.Marshal(t.Parameters)
			fmt.Fprintf(&sys, "- %s: %s (parameters: %s)\n", t.Name, t.Description, string(paramBytes))
		}
		sys.WriteString("\n")
	}

	sys.WriteString(`【输出格式要求（严格遵守）】
你必须只输出一个合法 JSON 对象（不要用 markdown 代码块包裹，不要输出额外解释），结构如下：
{
  "thought": "你内心简短真实的想法与判断理由",
  "actions": [
    {"type": "ignore"}
    // 或 {"type": "use_tool", "tool_name": "工具名", "args": {...}}
    // 或 {"type": "reply", "target_conv": "current", "target_person": "", "target_channel": "", "intent": "要表达的核心意思、语气、要点（不是最终成品，交由回复层说人话）"}
  ]
}

决策原则：
1. 私聊一般应回复（除非明显是无意义刷屏或对方只是发了个告别句号）。
2. 群聊里如果话题与你无关、大家在闲聊且没人提到你，可以选择 {"type": "ignore"} 潜水不打扰；如果提到你、问大家意见或你有自然接梗的冲动，则选择 reply。
3. target_channel 默认留空 ""（表示原路从当前渠道回复）；只有明确要切换平台时才填写平台渠道名（如 "qq" 或 "webchat"），绝不要填 "group" 或群 ID。
4. 严禁泄露私聊秘密到群聊；如需跨会话私聊提醒某人，可额外追加一个 reply action 并填写 target_person（如 "zhangsan"）。
5. 若需要查询工具才能回答，先输出 use_tool，不要瞎编实时信息。`)

	var user strings.Builder
	convKind := "私聊"
	if in.IsGroup {
		convKind = "群聊"
	}
	fmt.Fprintf(&user, "当前会话：%s（%s，渠道：%s）\n\n", in.ConvKey, convKind, in.Channel)

	if len(in.RecentMessages) > 0 {
		user.WriteString("【近期聊天记录】\n")
		for _, m := range in.RecentMessages {
			who := displaySpeaker(m, b.agentName)
			fmt.Fprintf(&user, "[%s] %s: %s\n", m.Timestamp.Format("15:04:05"), who, m.TextSummary())
		}
		user.WriteString("\n")
	}

	user.WriteString("【刚刚收到的新消息】\n")
	var batchImages []string
	for _, m := range in.IncomingBatch {
		who := displaySpeaker(m, b.agentName)
		fmt.Fprintf(&user, "[%s] %s: %s\n", m.Timestamp.Format("15:04:05"), who, m.TextSummary())
		batchImages = append(batchImages, m.ImageURLs()...)
	}

	if len(in.ToolHistory) > 0 {
		user.WriteString("\n【本轮已执行的工具结果】\n")
		for _, th := range in.ToolHistory {
			argsJSON, _ := json.Marshal(th.Args)
			fmt.Fprintf(&user, "- tool=%s args=%s => %s\n", th.ToolName, string(argsJSON), th.Output)
		}
		user.WriteString("请结合以上工具结果做出最终决策（reply 或 ignore）。\n")
	}

	raw, err := b.llm.Chat(ctx, "planner", []ChatMessage{
		{Role: "system", Text: sys.String()},
		{Role: "user", Text: user.String(), ImageURLs: batchImages},
	})
	if err != nil {
		return nil, "", err
	}

	decision, err := ParsePlannerOutput(raw)
	return decision, raw, err
}

type ReplyerInput struct {
	ConvKey        string
	IsGroup        bool
	SelfProfile    string
	PluginSnippets []string
	RecentMessages []comm.Message
	IncomingBatch  []comm.Message
	Intent         string
	Thought        string
}

func (b *Brain) Reply(ctx context.Context, in ReplyerInput) (string, error) {
	var sys strings.Builder
	fmt.Fprintf(&sys, "你是「%s」，现在正在手机上和朋友发消息。\n\n", b.agentName)
	sys.WriteString("【你的自我设定】\n")
	sys.WriteString(strings.TrimSpace(in.SelfProfile))
	sys.WriteString("\n\n")

	if len(in.PluginSnippets) > 0 {
		sys.WriteString("【关于对方与当前聊天的信息】\n")
		for _, s := range in.PluginSnippets {
			if strings.TrimSpace(s) != "" {
				sys.WriteString(strings.TrimSpace(s))
				sys.WriteString("\n\n")
			}
		}
	}

	sys.WriteString(`【说话规范】
1. 直接输出要发出去的聊天内容本身，不要输出 JSON、不要输出引号包裹、不要输出“毛毛：”前缀、不要使用 Markdown 标题或列表格式。
2. 像真人在微信/QQ聊天一样自然、口语化、简短有活人感，绝不出现“作为AI”“请问还有什么可以帮您”等客服腔。
3. 严禁机械对应对方发了几条消息就回几句：简单寒暄、回应或一句话就能表达清楚的，就只回简短自然的一句；只有确实包含多层意思或需要顺口追问时，才用换行自然分成 2~3 句短话。`)

	var user strings.Builder
	if len(in.RecentMessages) > 0 {
		user.WriteString("【最近聊天记录】\n")
		for _, m := range in.RecentMessages {
			who := displaySpeaker(m, b.agentName)
			fmt.Fprintf(&user, "%s: %s\n", who, m.TextSummary())
		}
		user.WriteString("\n")
	}

	var batchImages []string
	for _, m := range in.IncomingBatch {
		batchImages = append(batchImages, m.ImageURLs()...)
	}

	fmt.Fprintf(&user, "【本条回复你想表达的意思（Intent）】\n%s\n", strings.TrimSpace(in.Intent))
	if strings.TrimSpace(in.Thought) != "" {
		fmt.Fprintf(&user, "【你的内心想法参考】\n%s\n", strings.TrimSpace(in.Thought))
	}
	user.WriteString("\n请直接说出你要发的消息：")

	raw, err := b.llm.Chat(ctx, "replyer", []ChatMessage{
		{Role: "system", Text: sys.String()},
		{Role: "user", Text: user.String(), ImageURLs: batchImages},
	})
	if err != nil {
		return "", err
	}
	cleaned := strings.TrimSpace(stripThinkBlocks(raw))
	return cleaned, nil
}

type DreamInput struct {
	ConvKey     string
	IsGroup     bool
	NewMessages []comm.Message
	People      map[string]*comm.Person
	Group       *comm.Group
}

func (b *Brain) Dream(ctx context.Context, in DreamInput) (*DreamLLMOutput, string, error) {
	var sys strings.Builder
	fmt.Fprintf(&sys, "你是「%s」的长记忆整理大脑（做梦模式）。你负责在聊天安静后复盘新增对话，把真正有长期价值的信息提炼、合并、去重并精简到名片的「长期记忆」区。\n\n", b.agentName)
	sys.WriteString(`【整理原则】
1. 只保留有长期价值的事实（人物性格、喜好、近况、重要约定、关系变化、群内共同梗等），丢弃一次性寒暄和无营养闲聊。
2. 将新事实与旧的长期记忆自然融合、合并重复项、更新过时信息，每张名片保持精炼（3~10 条以 "- " 开头的 Markdown 列表）。
3. 严禁虚构对话中没出现过的事实；如果某人的记忆没有实质新增或变化，可原样保留或省略该人 key。
4. 只输出严格合法的 JSON 对象（不要用 markdown 代码块包裹），结构如下：
{
  "summary": "用1~2句自然中文总结这次做梦整理了什么（方便统筹者查看）",
  "person_memories": {
    "<person_id>": "- 精简后的完整长期记忆条目1\n- 条目2"
  },
  "group_memory": "- 若为群聊，填写精简后的完整群记忆与共同梗；私聊留空字符串"
}`)

	var user strings.Builder
	fmt.Fprintf(&user, "会话：%s\n\n", in.ConvKey)

	if len(in.People) > 0 {
		user.WriteString("【涉及人物现有长期记忆】\n")
		for id, p := range in.People {
			fmt.Fprintf(&user, "person_id=%s (%s):\n%s\n\n", id, p.Name, emptyFallback(p.LongTermMemory, "（暂无）"))
		}
	}
	if in.Group != nil {
		fmt.Fprintf(&user, "【现有群记忆与共同梗】group_id=%s (%s):\n%s\n\n", in.Group.ID, in.Group.Name, emptyFallback(in.Group.GroupMemory, "（暂无）"))
	}

	user.WriteString("【待复盘的新增对话】\n")
	for _, m := range in.NewMessages {
		who := displaySpeaker(m, b.agentName)
		fmt.Fprintf(&user, "[%s] %s (id=%s): %s\n", m.Timestamp.Format("2006-01-02 15:04"), who, m.SenderID, m.TextSummary())
	}

	raw, err := b.llm.Chat(ctx, "memory", []ChatMessage{
		{Role: "system", Text: sys.String()},
		{Role: "user", Text: user.String()},
	})
	if err != nil {
		return nil, "", err
	}

	out, err := ParseDreamOutput(raw)
	return out, raw, err
}

var (
	thinkBlockRe = regexp.MustCompile(`(?is)<think>.*?</think>`)
	codeFenceRe  = regexp.MustCompile("(?is)```(?:json)?\\s*(.*?)\\s*```")
)

func stripThinkBlocks(s string) string {
	return strings.TrimSpace(thinkBlockRe.ReplaceAllString(s, ""))
}

func extractJSONObject(raw string) string {
	cleaned := stripThinkBlocks(raw)
	if m := codeFenceRe.FindStringSubmatch(cleaned); len(m) >= 2 {
		cleaned = strings.TrimSpace(m[1])
	}
	start := strings.Index(cleaned, "{")
	end := strings.LastIndex(cleaned, "}")
	if start >= 0 && end > start {
		return cleaned[start : end+1]
	}
	return cleaned
}

// ParsePlannerOutput robustly strips <think> blocks and markdown fences,
// parses PlannerDecision JSON, and gracefully falls back if JSON is imperfect.
func ParsePlannerOutput(raw string) (*PlannerDecision, error) {
	jsonStr := extractJSONObject(raw)

	var dec PlannerDecision
	if err := json.Unmarshal([]byte(jsonStr), &dec); err == nil && len(dec.Actions) > 0 {
		return &dec, nil
	}

	// Fallback if model returned single action object instead of actions array
	var single struct {
		Thought string         `json:"thought"`
		Action  *PlannerAction `json:"action"`
		Type    string         `json:"type"`
		Intent  string         `json:"intent"`
	}
	if err := json.Unmarshal([]byte(jsonStr), &single); err == nil {
		if single.Action != nil && single.Action.Type != "" {
			return &PlannerDecision{
				Thought: single.Thought,
				Actions: []PlannerAction{*single.Action},
			}, nil
		}
		if single.Type != "" {
			return &PlannerDecision{
				Thought: single.Thought,
				Actions: []PlannerAction{{Type: single.Type, Intent: single.Intent, TargetConv: "current"}},
			}, nil
		}
		if single.Thought != "" && len(dec.Actions) == 0 {
			return &PlannerDecision{
				Thought: single.Thought,
				Actions: []PlannerAction{{Type: "reply", TargetConv: "current", Intent: single.Thought}},
			}, nil
		}
	}

	// Ultimate graceful fallback so chat never crashes on malformed LLM output
	fallbackText := strings.TrimSpace(stripThinkBlocks(raw))
	if fallbackText == "" {
		return &PlannerDecision{
			Thought: "决策输出为空，暂不回复",
			Actions: []PlannerAction{{Type: "ignore"}},
		}, fmt.Errorf("empty planner output")
	}
	return &PlannerDecision{
		Thought: "JSON解析回退：直接使用模型输出作为表达意图",
		Actions: []PlannerAction{{
			Type:       "reply",
			TargetConv: "current",
			Intent:     fallbackText,
		}},
	}, nil
}

func ParseDreamOutput(raw string) (*DreamLLMOutput, error) {
	jsonStr := extractJSONObject(raw)
	var out DreamLLMOutput
	if err := json.Unmarshal([]byte(jsonStr), &out); err != nil {
		return nil, fmt.Errorf("parse dream json: %w (raw=%s)", err, raw)
	}
	if strings.TrimSpace(out.Summary) == "" {
		out.Summary = "已完成本轮记忆复盘。"
	}
	return &out, nil
}

func displaySpeaker(m comm.Message, agentName string) string {
	if m.IsSelf {
		return agentName + "(我)"
	}
	if strings.TrimSpace(m.SenderName) != "" {
		return m.SenderName
	}
	return m.SenderID
}

func emptyFallback(s, fb string) string {
	if strings.TrimSpace(s) == "" {
		return fb
	}
	return strings.TrimSpace(s)
}
