package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"momo/internal/comm"
)

type mockCoreHost struct {
	contactCalled bool
	llmCalled     bool
	emitConvKey   string
	emitBatch     []comm.Message
}

func (m *mockCoreHost) EmitBatch(convKey string, batch []comm.Message) {
	m.emitConvKey = convKey
	m.emitBatch = append([]comm.Message(nil), batch...)
}

func (m *mockCoreHost) LLMCall(_ context.Context, role, sys, user string, _ []string) (string, error) {
	m.llmCalled = true
	return fmt.Sprintf("mock_llm(%s):%s", role, user), nil
}

func (m *mockCoreHost) ContactGet(kind, id string) (map[string]any, error) {
	m.contactCalled = true
	return map[string]any{"kind": kind, "id": id, "name": "张三"}, nil
}

func (m *mockCoreHost) ProactiveSend(_ context.Context, _, _, _ string) error { return nil }
func (m *mockCoreHost) RunDream(_ context.Context, _, _ string, _ bool) (*DreamReport, error) {
	return nil, nil
}
func (m *mockCoreHost) Contacts() *comm.ContactManager { return nil }

// TestHelperRPCProcess acts as a fake external plugin subprocess when invoked with MOMO_RPC_HELPER=1.
func TestHelperRPCProcess(t *testing.T) {
	if os.Getenv("MOMO_RPC_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	write := func(v any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	for sc.Scan() {
		var env map[string]any
		if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
			continue
		}
		method, _ := env["method"].(string)
		id := env["id"]
		switch method {
		case "hook.before_think":
			// Make a reverse RPC call to core.contact_get before replying
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      "rev-1",
				"method":  "core.contact_get",
				"params":  map[string]any{"kind": "person", "id": "zhangsan"},
			})
			if !sc.Scan() {
				os.Exit(1)
			}
			var revResp struct {
				Result map[string]any `json:"result"`
			}
			_ = json.Unmarshal(sc.Bytes(), &revResp)
			name, _ := revResp.Result["name"].(string)
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"prompt_snippets": []string{"helper saw person: " + name},
				},
			})
		case "tool.execute":
			// Also exercise reverse RPC core.emit_batch
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      "rev-2",
				"method":  "core.emit_batch",
				"params": map[string]any{
					"conv_key": "dm:zhangsan",
					"messages": []map[string]any{
						{"id": "rpc_m1", "channel": "webchat", "conv_key": "dm:zhangsan", "sender_id": "zhangsan", "segments": []map[string]any{{"type": "text", "text": "batched"}}},
					},
				},
			})
			if !sc.Scan() {
				os.Exit(1)
			}
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result":  map[string]any{"output": "tool_ok_42"},
			})
		}
	}
	os.Exit(0)
}

func TestExternalPluginBidirectionalRPC(t *testing.T) {
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "mock_rpc")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOMO_RPC_HELPER", "1")

	manifest := fmt.Sprintf(`name: mock_rpc
version: "0.1.0"
description: test rpc plugin
command: [%q, "-test.run=TestHelperRPCProcess"]
hooks:
  - before_think
tools:
  - name: mock_tool
    description: test tool
`, exe)

	manifestPath := filepath.Join(pluginDir, "plugin.yaml")
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	host := &mockCoreHost{}
	mgr := NewManager()
	if err := mgr.LoadExternalDir(dir, host); err != nil {
		t.Fatalf("LoadExternalDir: %v", err)
	}
	defer mgr.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	snippets, ran := mgr.RunBeforeThink(ctx, BeforeThinkInput{ConvKey: "dm:zhangsan", PersonID: "zhangsan"})
	if len(ran) != 1 || ran[0] != "mock_rpc" {
		t.Fatalf("expected mock_rpc to run, got %v", ran)
	}
	if len(snippets) != 1 || snippets[0] != "helper saw person: 张三" {
		t.Fatalf("unexpected snippets: %v", snippets)
	}
	if !host.contactCalled {
		t.Fatalf("expected reverse RPC core.contact_get to be invoked")
	}

	res, pName, err := mgr.RunTool(ctx, ToolCallInput{ToolName: "mock_tool"})
	if err != nil || pName != "mock_rpc" || res.Output != "tool_ok_42" {
		t.Fatalf("unexpected tool result: res=%+v plugin=%q err=%v", res, pName, err)
	}
	if host.emitConvKey != "dm:zhangsan" || len(host.emitBatch) != 1 || host.emitBatch[0].ID != "rpc_m1" {
		t.Fatalf("expected reverse RPC core.emit_batch, got conv=%q batch=%+v", host.emitConvKey, host.emitBatch)
	}
}
