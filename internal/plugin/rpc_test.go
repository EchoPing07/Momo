package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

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
			params, _ := env["params"].(map[string]any)
			toolName, _ := params["tool_name"].(string)
			switch toolName {
			case "get_pid":
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"output": fmt.Sprintf("%d", os.Getpid())},
				})
			case "get_env_config":
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"output": os.Getenv("MOMO_PLUGIN_CONFIG")},
				})
			default:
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

func setupTestExternalPlugin(t *testing.T) (*Manager, string, string) {
	t.Helper()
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
version: "0.2.0"
description: lifecycle test plugin
command: [%q, "-test.run=TestHelperRPCProcess"]
timeout_sec: 10
hooks:
  - before_think
tools:
  - name: get_pid
    description: return subprocess pid
  - name: get_env_config
    description: return MOMO_PLUGIN_CONFIG
config:
  initial: "yes"
`, exe)

	manifestPath := filepath.Join(pluginDir, "plugin.yaml")
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager()
	if err := mgr.LoadExternalDir(dir, &mockCoreHost{}); err != nil {
		t.Fatalf("LoadExternalDir: %v", err)
	}
	t.Cleanup(mgr.CloseAll)
	return mgr, manifestPath, exe
}

func TestExternalPluginSetEnabledAndRestart(t *testing.T) {
	mgr, manifestPath, _ := setupTestExternalPlugin(t)

	info, ok := mgr.GetInfo("mock_rpc")
	if !ok {
		t.Fatalf("expected GetInfo to find mock_rpc")
	}
	if !info.HasManifest || info.TimeoutSec != 10 || !info.Enabled || info.Status != "running" || len(info.Command) == 0 || info.Dir == "" {
		t.Fatalf("unexpected PluginInfo: %+v", info)
	}
	if info.Config["initial"] != "yes" {
		t.Fatalf("expected initial config in PluginInfo, got %+v", info.Config)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Disable plugin
	if err := mgr.SetExternalEnabled("mock_rpc", false); err != nil {
		t.Fatalf("SetExternalEnabled(false): %v", err)
	}
	info, _ = mgr.GetInfo("mock_rpc")
	if info.Enabled || info.Status != "disabled" {
		t.Fatalf("expected disabled status, got enabled=%v status=%q", info.Enabled, info.Status)
	}

	// Verify persisted enabled: false in plugin.yaml
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile manifest: %v", err)
	}
	var persisted Manifest
	if err := yaml.Unmarshal(data, &persisted); err != nil {
		t.Fatalf("unmarshal persisted manifest: %v", err)
	}
	if persisted.Enabled == nil || *persisted.Enabled {
		t.Fatalf("expected persisted enabled=false, got %v", persisted.Enabled)
	}

	// Restart while disabled should fail
	if err := mgr.RestartExternal("mock_rpc"); err == nil {
		t.Fatalf("expected RestartExternal to fail when disabled")
	}

	// Re-enable plugin
	if err := mgr.SetExternalEnabled("mock_rpc", true); err != nil {
		t.Fatalf("SetExternalEnabled(true): %v", err)
	}
	info, _ = mgr.GetInfo("mock_rpc")
	if !info.Enabled || info.Status != "running" {
		t.Fatalf("expected running after re-enable, got enabled=%v status=%q", info.Enabled, info.Status)
	}

	res1, _, err := mgr.RunTool(ctx, ToolCallInput{ToolName: "get_pid"})
	if err != nil || res1.Output == "" {
		t.Fatalf("get_pid after re-enable failed: res=%+v err=%v", res1, err)
	}

	// Restart plugin and confirm new PID & clean RPC
	if err := mgr.RestartExternal("mock_rpc"); err != nil {
		t.Fatalf("RestartExternal: %v", err)
	}
	res2, _, err := mgr.RunTool(ctx, ToolCallInput{ToolName: "get_pid"})
	if err != nil || res2.Output == "" {
		t.Fatalf("get_pid after restart failed: res=%+v err=%v", res2, err)
	}
	if res1.Output == res2.Output {
		t.Fatalf("expected new subprocess pid after restart, both were %q", res1.Output)
	}
}

func TestExternalPluginUpdateConfigStructuredAndRawYAML(t *testing.T) {
	mgr, manifestPath, exe := setupTestExternalPlugin(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Structured config update + timeout + restart
	newTimeout := 25
	if err := mgr.UpdateExternalConfig("mock_rpc", map[string]any{
		"greeting": "hello",
		"limit":    5,
	}, &newTimeout, "", true); err != nil {
		t.Fatalf("UpdateExternalConfig structured: %v", err)
	}

	view, err := mgr.GetExternalManifest("mock_rpc")
	if err != nil {
		t.Fatalf("GetExternalManifest: %v", err)
	}
	if view.TimeoutSec != 25 || view.Config["greeting"] != "hello" {
		t.Fatalf("unexpected manifest view: %+v", view)
	}

	envRes, _, err := mgr.RunTool(ctx, ToolCallInput{ToolName: "get_env_config"})
	if err != nil {
		t.Fatalf("get_env_config after structured update: %v", err)
	}
	var envCfg map[string]any
	if err := json.Unmarshal([]byte(envRes.Output), &envCfg); err != nil {
		t.Fatalf("unmarshal MOMO_PLUGIN_CONFIG (%q): %v", envRes.Output, err)
	}
	if envCfg["greeting"] != "hello" || envCfg["limit"] != float64(5) {
		t.Fatalf("unexpected MOMO_PLUGIN_CONFIG: %+v", envCfg)
	}

	// 2. Invalid rawYAML (missing command) must fail without breaking plugin
	if err := mgr.UpdateExternalConfig("mock_rpc", nil, nil, "version: '1.0'\n", true); err == nil {
		t.Fatalf("expected error for rawYAML missing command")
	}

	// 3. Valid rawYAML omitting name (must preserve existing name) + updating config & timeout
	rawYAML := fmt.Sprintf(`# custom comment
version: "0.3.0"
description: updated via raw yaml
command: [%q, "-test.run=TestHelperRPCProcess"]
timeout_sec: 30
hooks:
  - before_think
tools:
  - name: get_env_config
    description: return MOMO_PLUGIN_CONFIG
config:
  mode: raw_yaml
`, exe)
	if err := mgr.UpdateExternalConfig("mock_rpc", nil, nil, rawYAML, true); err != nil {
		t.Fatalf("UpdateExternalConfig rawYAML: %v", err)
	}

	info, ok := mgr.GetInfo("mock_rpc")
	if !ok || info.Version != "0.3.0" || info.TimeoutSec != 30 {
		t.Fatalf("unexpected info after rawYAML update: ok=%v info=%+v", ok, info)
	}
	rawOnDisk, err := os.ReadFile(manifestPath)
	if err != nil || !strings.Contains(string(rawOnDisk), "# custom comment") {
		t.Fatalf("expected rawYAML persisted to disk, err=%v content=%q", err, string(rawOnDisk))
	}

	envRes2, _, err := mgr.RunTool(ctx, ToolCallInput{ToolName: "get_env_config"})
	if err != nil {
		t.Fatalf("get_env_config after rawYAML update: %v", err)
	}
	var envCfg2 map[string]any
	if err := json.Unmarshal([]byte(envRes2.Output), &envCfg2); err != nil {
		t.Fatalf("unmarshal MOMO_PLUGIN_CONFIG (%q): %v", envRes2.Output, err)
	}
	if envCfg2["mode"] != "raw_yaml" {
		t.Fatalf("expected mode=raw_yaml in MOMO_PLUGIN_CONFIG, got %+v", envCfg2)
	}

	// 4. rawYAML disabling plugin stops subprocess, then enabling starts it again
	disabledYAML := rawYAML + "enabled: false\n"
	if err := mgr.UpdateExternalConfig("mock_rpc", nil, nil, disabledYAML, false); err != nil {
		t.Fatalf("UpdateExternalConfig disable via rawYAML: %v", err)
	}
	info, _ = mgr.GetInfo("mock_rpc")
	if info.Enabled || info.Status != "disabled" {
		t.Fatalf("expected disabled after rawYAML enabled=false, got %+v", info)
	}

	enabledYAML := rawYAML + "enabled: true\n"
	if err := mgr.UpdateExternalConfig("mock_rpc", nil, nil, enabledYAML, false); err != nil {
		t.Fatalf("UpdateExternalConfig enable via rawYAML: %v", err)
	}
	info, _ = mgr.GetInfo("mock_rpc")
	if !info.Enabled || info.Status != "running" {
		t.Fatalf("expected running after rawYAML enabled=true, got %+v", info)
	}
}
