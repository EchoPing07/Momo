package core

import "testing"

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
	raw := "```json\n{\"summary\":\"记录了张三换工作的进展\",\"person_memories\":{\"zhangsan\":\"- 拿到 Go 岗 offer\"},\"group_memory\":\"\"}\n```"
	out, err := ParseDreamOutput(raw)
	if err != nil {
		t.Fatalf("ParseDreamOutput failed: %v", err)
	}
	if out.Summary != "记录了张三换工作的进展" || out.PersonMemories["zhangsan"] != "- 拿到 Go 岗 offer" {
		t.Fatalf("unexpected dream output: %+v", out)
	}
}
