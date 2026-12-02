package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
	"momo/internal/plugin/builtin"
)

type stubChannel struct{ name string }

func (s stubChannel) Name() string                                      { return s.name }
func (s stubChannel) Info() comm.ChannelInfo                            { return comm.ChannelInfo{Name: s.name, Enabled: true} }
func (s stubChannel) Start(context.Context, comm.InboundHandler) error  { return nil }
func (s stubChannel) Send(context.Context, comm.SendRequest) error      { return nil }
func (s stubChannel) Stop(context.Context) error                        { return nil }

func TestResolveTargetIgnoresInvalidPlannerTargetChannel(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := comm.NewContactManager(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := contacts.ResolveGroup("qq", "QQ_GRP_OPENID_123", "测试群")
	if err != nil {
		t.Fatal(err)
	}
	reg := comm.NewChannelRegistry()
	reg.Register(stubChannel{name: "webchat"})
	reg.Register(stubChannel{name: "qq"})
	eng := NewEngine(cfgMgr, contacts, plugin.NewManager(), reg)

	src := comm.Message{
		Channel:  "qq",
		ConvKey:  "group:" + g.ID,
		SenderID: "stranger_1",
		GroupID:  g.ID,
	}

	// Regression: Planner outputting "group" or group_id in target_channel must NOT break routing
	for _, bogus := range []string{"group", g.ID, "dm"} {
		_, ch, _, gid, platformID := eng.resolveTarget(src, PlannerAction{
			Type:          "reply",
			TargetConv:    "current",
			TargetChannel: bogus,
		})
		if ch != "qq" || gid != g.ID || platformID != "QQ_GRP_OPENID_123" {
			t.Fatalf("bogus target_channel=%q broke routing: ch=%q gid=%q platformID=%q", bogus, ch, gid, platformID)
		}
	}
}

func TestParsePlannerOutputWithFencesAndThink(t *testing.T) {
	raw := `<think>
先看看张三说啥，他问现在几点了，我应该调用一下时间工具。
</think>
` + "```json\n" + `{
  "thought": "张三问现在几点了，先查一下服务器时间再回他",
  "actions": [
    {"type": "use_tool", "tool_name": "get_current_time", "args": {}}
  ]
}
` + "```"

	dec, err := ParsePlannerOutput(raw)
	if err != nil {
		t.Fatalf("ParsePlannerOutput failed: %v", err)
	}
	if len(dec.Actions) != 1 || dec.Actions[0].Type != "use_tool" || dec.Actions[0].ToolName != "get_current_time" {
		t.Fatalf("unexpected decision: %+v", dec)
	}
}

func TestParsePlannerOutputIgnoreAndMultiAction(t *testing.T) {
	raw := `{"thought":"群里在闲聊跟自己无关，潜水","actions":[{"type":"ignore"}]}`
	dec, err := ParsePlannerOutput(raw)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(dec.Actions) != 1 || dec.Actions[0].Type != "ignore" {
		t.Fatalf("expected ignore action, got %+v", dec)
	}

	// Malformed plain text should fall back safely instead of panicking/erroring
	fb, err := ParsePlannerOutput("哈哈没问题，周六下午球场见！")
	if err != nil {
		t.Fatalf("expected graceful fallback, got err: %v", err)
	}
	if len(fb.Actions) != 1 || fb.Actions[0].Type != "reply" || fb.Actions[0].Intent == "" {
		t.Fatalf("unexpected fallback decision: %+v", fb)
	}
}

func TestParseDreamOutput(t *testing.T) {
	raw := "```json\n" + `{
  "summary": "记录了张三换工作的进展与外号",
  "person_memories": {"zhangsan": "- 拿到 Go 岗 offer"},
  "person_channel_memories": {"zhangsan": "- 在 QQ 私聊里分享了面试心得"},
  "person_names": {"stranger_01": "小李"},
  "person_aliases": {"zhangsan": ["三总"]},
  "group_memory": ""
}` + "\n```"
	out, err := ParseDreamOutput(raw)
	if err != nil {
		t.Fatalf("ParseDreamOutput failed: %v", err)
	}
	if out.Summary != "记录了张三换工作的进展与外号" || out.PersonMemories["zhangsan"] != "- 拿到 Go 岗 offer" {
		t.Fatalf("unexpected dream output: %+v", out)
	}
	if out.PersonChannelMemories["zhangsan"] != "- 在 QQ 私聊里分享了面试心得" {
		t.Fatalf("unexpected channel memories: %+v", out.PersonChannelMemories)
	}
	if out.PersonNames["stranger_01"] != "小李" {
		t.Fatalf("unexpected person names: %+v", out.PersonNames)
	}
	if len(out.PersonAliases["zhangsan"]) != 1 || out.PersonAliases["zhangsan"][0] != "三总" {
		t.Fatalf("unexpected person aliases: %+v", out.PersonAliases)
	}
}

func TestResolveTargetUsesPrimaryAccountAndAliases(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := comm.NewContactManager(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	reg := comm.NewChannelRegistry()
	reg.Register(stubChannel{name: "webchat"})
	reg.Register(stubChannel{name: "qq"})
	eng := NewEngine(cfgMgr, contacts, plugin.NewManager(), reg)

	// Seed zhangsan has accounts.webui: "user_zhangsan"; resolving for "webchat" should match via PrimaryAccount!
	src := comm.Message{
		Channel:  "webchat",
		ConvKey:  "dm:zhangsan",
		SenderID: "zhangsan",
	}
	_, ch, _, _, platformID := eng.resolveTarget(src, PlannerAction{Type: "reply", TargetConv: "current"})
	if ch != "webchat" || platformID != "user_zhangsan" {
		t.Fatalf("expected webchat/user_zhangsan via PrimaryAccount, got ch=%q platformID=%q", ch, platformID)
	}
}

func TestTieredMemoryInjectAndBotIdentityTool(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := comm.NewContactManager(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := contacts.UpdatePersonChannelMemory("zhangsan", "qq:dm", "- 在 QQ 私聊里约了周末打球"); err != nil {
		t.Fatal(err)
	}
	if _, err := contacts.UpdatePersonChannelMemory("zhangsan", "webchat:dm", "- 在网页测试频道聊了 Go 架构"); err != nil {
		t.Fatal(err)
	}

	mi := builtin.NewMemoryInjectPlugin(cfgMgr, contacts)
	res, err := mi.BeforeThink(context.Background(), plugin.BeforeThinkInput{
		ConvKey:  "dm:zhangsan",
		Channel:  "qq",
		PersonID: "zhangsan",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PromptSnippets) != 1 {
		t.Fatalf("expected 1 snippet, got %d", len(res.PromptSnippets))
	}
	snip := res.PromptSnippets[0]
	for _, want := range []string{"总体记忆", "### qq:dm（当前会话）", "### webchat:dm", "在 QQ 私聊里约了周末打球", "在网页测试频道聊了 Go 架构"} {
		if !strings.Contains(snip, want) {
			t.Fatalf("expected snippet to contain %q, got:\n%s", want, snip)
		}
	}

	// Execute update_person_profile tool (must preserve owner_notes and accounts!)
	tRes, err := mi.ExecuteTool(context.Background(), plugin.ToolCallInput{
		ConvKey:  "dm:zhangsan",
		ToolName: "update_person_profile",
		Args: map[string]any{
			"person_id":   "zhangsan",
			"name":        "张三丰",
			"add_aliases": []any{"球王", "三哥"},
		},
	})
	if err != nil || tRes.Error != "" {
		t.Fatalf("ExecuteTool failed: err=%v res=%+v", err, tRes)
	}
	updated, err := contacts.GetPerson("zhangsan")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "张三丰" {
		t.Fatalf("expected updated name 张三丰, got %q", updated.Name)
	}
	if !strings.Contains(updated.OwnerNotes, "说话爱反讽") {
		t.Fatalf("owner_notes must be preserved, got %q", updated.OwnerNotes)
	}
	if updated.PrimaryAccount("webchat") != "user_zhangsan" {
		t.Fatalf("accounts must be preserved, got %+v", updated.Accounts)
	}
	foundAlias := false
	for _, a := range updated.Aliases {
		if a == "球王" {
			foundAlias = true
		}
	}
	if !foundAlias {
		t.Fatalf("expected alias 球王 to be added, got %+v", updated.Aliases)
	}
}

func TestRunDreamTieredMemoriesAndIdentity(t *testing.T) {
	var seenPrompt string
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) >= 2 {
			if s, ok := req.Messages[1].Content.(string); ok {
				seenPrompt = s
			}
		}
		replyJSON := `{
			"summary": "整理了张三的总体与 QQ 私聊记忆，并补充了外号",
			"person_memories": {"zhangsan": "- 热爱打篮球和后端开发\n- 刚拿到新 offer"},
			"person_channel_memories": {"zhangsan": "- 在 QQ 私聊约了周六一起吃火锅"},
			"person_aliases": {"zhangsan": ["火锅侠"]}
		}`
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": replyJSON}},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer mockLLM.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgYAML := "agent:\n  name: 毛毛\n  data_dir: \"" + filepath.ToSlash(filepath.Join(dir, "data")) + "\"\nllm:\n  default:\n    base_url: \"" + mockLLM.URL + "\"\n    api_key: \"test-key\"\n    model: \"mock-model\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := comm.NewContactManager(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(cfgMgr, contacts, plugin.NewManager(), comm.NewChannelRegistry())

	// Append a QQ DM message for zhangsan
	_, err = contacts.AppendLog("dm:zhangsan", comm.Message{
		ID:         "m1",
		Channel:    "qq",
		ConvKey:    "dm:zhangsan",
		SenderID:   "zhangsan",
		SenderName: "张三",
		Segments:   []comm.Segment{{Type: comm.SegText, Text: "我拿到新 offer 了，周六一起吃火锅吧"}},
		Timestamp:  time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}

	rep, err := eng.RunDream(context.Background(), "dm:zhangsan", "manual", true)
	if err != nil {
		t.Fatalf("RunDream failed: %v", err)
	}
	if rep.Skipped || len(rep.UpdatedFiles) != 1 {
		t.Fatalf("expected 1 deduplicated updated file, got rep=%+v", rep)
	}
	if !strings.Contains(seenPrompt, "qq:dm") {
		t.Fatalf("expected dream prompt to include scope qq:dm, got:\n%s", seenPrompt)
	}

	p, err := contacts.GetPerson("zhangsan")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.LongTermMemory, "刚拿到新 offer") {
		t.Fatalf("expected overall memory updated, got: %s", p.LongTermMemory)
	}
	if !strings.Contains(p.ChannelMemories["qq:dm"], "周六一起吃火锅") {
		t.Fatalf("expected qq:dm channel memory updated, got: %+v", p.ChannelMemories)
	}
	if !strings.Contains(p.OwnerNotes, "说话爱反讽") {
		t.Fatalf("owner_notes must remain intact, got: %s", p.OwnerNotes)
	}

	// Verify ContactGet includes channel_memories & bindings
	info, err := eng.ContactGet("person", "zhangsan")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := info["channel_memories"]; !ok {
		t.Fatalf("expected channel_memories in ContactGet person")
	}
	if _, ok := info["bindings"]; !ok {
		t.Fatalf("expected bindings in ContactGet person")
	}
}
