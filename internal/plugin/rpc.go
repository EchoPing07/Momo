package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"momo/internal/comm"
)

type Manifest struct {
	Name        string         `yaml:"name" json:"name"`
	Version     string         `yaml:"version" json:"version"`
	Description string         `yaml:"description" json:"description"`
	Enabled     *bool          `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Command     []string       `yaml:"command" json:"command"`
	Hooks       []HookName     `yaml:"hooks" json:"hooks"`
	Tools       []ToolSpec     `yaml:"tools" json:"tools"`
	TimeoutSec  int            `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	Config      map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

type rpcResponse struct {
	Result json.RawMessage
	Error  *rpcError
}

// ExternalPlugin manages an external subprocess communicating via NDJSON JSON-RPC 2.0 over stdio.
type ExternalPlugin struct {
	manifest     Manifest
	manifestPath string
	dir          string
	host         CoreHost
	timeout      time.Duration

	mu       sync.Mutex
	writeMu  sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	pending  map[string]chan rpcResponse
	nextID   atomic.Int64
	running  bool
	closed   bool
	status   string
	restarts int
}

var (
	_ Plugin             = (*ExternalPlugin)(nil)
	_ ConfigurablePlugin = (*ExternalPlugin)(nil)
)

func cloneConfigValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return cloneConfigMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = cloneConfigValue(item)
		}
		return out
	default:
		return val
	}
}

func cloneConfigMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneConfigValue(v)
	}
	return out
}

func LoadExternalPlugin(manifestPath string, host CoreHost) (*ExternalPlugin, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", manifestPath, err)
	}
	if m.Name == "" {
		m.Name = filepath.Base(filepath.Dir(manifestPath))
	}
	if len(m.Command) == 0 {
		return nil, fmt.Errorf("plugin %s missing command", m.Name)
	}
	timeout := 15 * time.Second
	if m.TimeoutSec > 0 {
		timeout = time.Duration(m.TimeoutSec) * time.Second
	}

	ep := &ExternalPlugin{
		manifest:     m,
		manifestPath: manifestPath,
		dir:          filepath.Dir(manifestPath),
		host:         host,
		timeout:      timeout,
		pending:      make(map[string]chan rpcResponse),
		status:       "stopped",
	}

	if !ep.Enabled() {
		ep.status = "disabled"
		return ep, nil
	}

	if err := ep.startLocked(); err != nil {
		ep.status = fmt.Sprintf("skipped: %v", err)
		log.Printf("[plugin:%s] skipped starting external plugin: %v", m.Name, err)
		return ep, nil
	}
	return ep, nil
}

func (p *ExternalPlugin) Name() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.manifest.Name
}

func (p *ExternalPlugin) Version() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.manifest.Version
}

func (p *ExternalPlugin) Description() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.manifest.Description
}

func (p *ExternalPlugin) Kind() string { return "external" }

func (p *ExternalPlugin) Hooks() []HookName {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.manifest.Hooks)
}

func (p *ExternalPlugin) Tools() []ToolSpec {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.manifest.Tools)
}

func (p *ExternalPlugin) enabledLocked() bool {
	if p.manifest.Enabled != nil {
		return *p.manifest.Enabled
	}
	return true
}

func (p *ExternalPlugin) Enabled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.enabledLocked()
}

func (p *ExternalPlugin) Status() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

func (p *ExternalPlugin) Dir() string          { return p.dir }
func (p *ExternalPlugin) ManifestPath() string { return p.manifestPath }

func (p *ExternalPlugin) Command() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.manifest.Command)
}

func (p *ExternalPlugin) TimeoutSec() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.manifest.TimeoutSec > 0 {
		return p.manifest.TimeoutSec
	}
	return int(p.timeout / time.Second)
}

func (p *ExternalPlugin) Restarts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restarts
}

func (p *ExternalPlugin) ConfigSnapshot() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneConfigMap(p.manifest.Config)
}

func (p *ExternalPlugin) ReadManifestRaw() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.manifestPath == "" {
		return "", errors.New("manifest path is empty")
	}
	data, err := os.ReadFile(p.manifestPath)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (p *ExternalPlugin) writeManifestBytesLocked(data []byte) error {
	if p.manifestPath == "" {
		return errors.New("manifest path is empty")
	}
	dir := filepath.Dir(p.manifestPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir plugin dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(dir, ".plugin-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("create temp manifest: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("write temp manifest: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("close temp manifest: %w", err)
	}
	if err := os.Rename(tmpPath, p.manifestPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("rename temp manifest: %w", err)
	}
	return nil
}

func (p *ExternalPlugin) detachProcessLocked(newStatus string) (*exec.Cmd, io.WriteCloser) {
	cmd := p.cmd
	p.cmd = nil
	p.running = false
	p.status = newStatus

	p.writeMu.Lock()
	stdin := p.stdin
	p.stdin = nil
	p.writeMu.Unlock()

	for id, ch := range p.pending {
		ch <- rpcResponse{Error: &rpcError{Code: -32000, Message: "plugin subprocess stopped"}}
		delete(p.pending, id)
	}
	return cmd, stdin
}

func terminateProcess(cmd *exec.Cmd, stdin io.WriteCloser) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func (p *ExternalPlugin) SetEnabled(enabled bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	next := p.manifest
	en := enabled
	next.Enabled = &en
	data, err := yaml.Marshal(&next)
	if err != nil {
		return fmt.Errorf("marshal plugin.yaml: %w", err)
	}
	if err := p.writeManifestBytesLocked(data); err != nil {
		return err
	}
	p.manifest = next

	if !enabled {
		oldCmd, oldStdin := p.detachProcessLocked("disabled")
		terminateProcess(oldCmd, oldStdin)
		return nil
	}

	if !p.running {
		p.restarts = 0
		p.closed = false
		if err := p.startLocked(); err != nil {
			p.status = fmt.Sprintf("start failed: %v", err)
			return err
		}
	}
	return nil
}

func (p *ExternalPlugin) Restart() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.enabledLocked() {
		return errors.New("插件已停用，请先启用后再重启")
	}
	oldCmd, oldStdin := p.detachProcessLocked("restarting")
	terminateProcess(oldCmd, oldStdin)

	p.restarts = 0
	p.closed = false
	if err := p.startLocked(); err != nil {
		p.status = fmt.Sprintf("restart failed: %v", err)
		return err
	}
	return nil
}

func (p *ExternalPlugin) UpdateConfig(cfg map[string]any, timeoutSec *int, rawYAML string, restart bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	var next Manifest
	var data []byte
	if strings.TrimSpace(rawYAML) != "" {
		if err := yaml.Unmarshal([]byte(rawYAML), &next); err != nil {
			return fmt.Errorf("parse plugin.yaml: %w", err)
		}
		if len(next.Command) == 0 {
			return errors.New("plugin.yaml missing command")
		}
		if strings.TrimSpace(next.Name) == "" {
			next.Name = p.manifest.Name
		}
		data = []byte(rawYAML)
	} else {
		next = p.manifest
		if cfg != nil {
			next.Config = cloneConfigMap(cfg)
		}
		if timeoutSec != nil && *timeoutSec > 0 {
			next.TimeoutSec = *timeoutSec
		}
		var err error
		data, err = yaml.Marshal(&next)
		if err != nil {
			return fmt.Errorf("marshal plugin.yaml: %w", err)
		}
	}

	if err := p.writeManifestBytesLocked(data); err != nil {
		return err
	}
	p.manifest = next
	timeout := 15 * time.Second
	if next.TimeoutSec > 0 {
		timeout = time.Duration(next.TimeoutSec) * time.Second
	}
	p.timeout = timeout

	if !p.enabledLocked() {
		if p.running || p.cmd != nil {
			oldCmd, oldStdin := p.detachProcessLocked("disabled")
			terminateProcess(oldCmd, oldStdin)
		} else {
			p.status = "disabled"
		}
		return nil
	}

	if restart {
		oldCmd, oldStdin := p.detachProcessLocked("restarting")
		terminateProcess(oldCmd, oldStdin)
		p.restarts = 0
		p.closed = false
		if err := p.startLocked(); err != nil {
			p.status = fmt.Sprintf("restart failed: %v", err)
			return err
		}
		return nil
	}

	if !p.running {
		p.restarts = 0
		p.closed = false
		if err := p.startLocked(); err != nil {
			p.status = fmt.Sprintf("start failed: %v", err)
			return err
		}
	}
	return nil
}

func resolveExecutable(bin string) (string, error) {
	if path, err := exec.LookPath(bin); err == nil {
		return path, nil
	}
	// Convenience fallback for python3 <-> python across Linux/Windows
	if bin == "python3" {
		if path, err := exec.LookPath("python"); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH", bin)
}

func (p *ExternalPlugin) startLocked() error {
	if p.closed {
		return errors.New("plugin closed")
	}
	if len(p.manifest.Command) == 0 {
		return errors.New("plugin missing command")
	}
	exe, err := resolveExecutable(p.manifest.Command[0])
	if err != nil {
		return err
	}
	args := p.manifest.Command[1:]
	cmd := exec.Command(exe, args...)
	cmd.Dir = p.dir

	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "MOMO_PLUGIN_CONFIG=") {
			continue
		}
		env = append(env, kv)
	}
	if len(p.manifest.Config) > 0 {
		if cfgJSON, err := json.Marshal(p.manifest.Config); err == nil {
			env = append(env, "MOMO_PLUGIN_CONFIG="+string(cfgJSON))
		}
	}
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	name := p.manifest.Name
	p.cmd = cmd
	p.writeMu.Lock()
	p.stdin = stdin
	p.writeMu.Unlock()
	p.running = true
	p.status = "running"

	go p.readStdout(stdout, cmd, name)
	go p.readStderr(stderr, name)
	go p.watchExit(cmd)

	log.Printf("[plugin:%s] started subprocess (%s %v)", name, exe, args)
	return nil
}

func (p *ExternalPlugin) readStderr(r io.Reader, name string) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 32*1024), 1024*1024)
	for sc.Scan() {
		log.Printf("[plugin:%s:stderr] %s", name, sc.Text())
	}
}

func (p *ExternalPlugin) readStdout(r io.Reader, cmd *exec.Cmd, name string) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var env rpcEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			log.Printf("[plugin:%s] invalid jsonrpc line: %v", name, err)
			continue
		}
		// Reverse RPC call from plugin -> core
		if env.Method != "" && len(env.Result) == 0 && env.Error == nil {
			go p.handleReverseCall(env)
			continue
		}
		// Response to an outbound request from core -> plugin
		idKey := string(env.ID)
		p.mu.Lock()
		ch, ok := p.pending[idKey]
		if ok {
			delete(p.pending, idKey)
		}
		p.mu.Unlock()
		if ok {
			ch <- rpcResponse{Result: env.Result, Error: env.Error}
		}
	}
}

func (p *ExternalPlugin) watchExit(cmd *exec.Cmd) {
	err := cmd.Wait()
	p.mu.Lock()
	if p.cmd != cmd {
		p.mu.Unlock()
		return
	}
	name := p.manifest.Name
	p.running = false
	p.writeMu.Lock()
	p.stdin = nil
	p.writeMu.Unlock()
	for id, ch := range p.pending {
		ch <- rpcResponse{Error: &rpcError{Code: -32000, Message: "plugin subprocess exited"}}
		delete(p.pending, id)
	}
	if p.closed {
		p.status = "stopped"
		p.mu.Unlock()
		return
	}
	if !p.enabledLocked() {
		p.status = "disabled"
		p.mu.Unlock()
		return
	}
	p.restarts++
	restarts := p.restarts
	p.status = fmt.Sprintf("crashed (%v), restarting", err)
	p.mu.Unlock()

	log.Printf("[plugin:%s] exited unexpectedly: %v (attempt %d)", name, err, restarts)
	if restarts > 5 {
		p.mu.Lock()
		if p.cmd == cmd {
			p.status = "failed (too many restarts)"
		}
		p.mu.Unlock()
		return
	}
	backoff := time.Duration(restarts) * 2 * time.Second
	time.Sleep(backoff)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || !p.enabledLocked() || p.cmd != cmd {
		return
	}
	if startErr := p.startLocked(); startErr != nil {
		p.status = fmt.Sprintf("restart failed: %v", startErr)
		log.Printf("[plugin:%s] restart failed: %v", p.manifest.Name, startErr)
	}
}

func (p *ExternalPlugin) handleReverseCall(req rpcEnvelope) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var result any
	var callErr error

	if p.host == nil {
		callErr = errors.New("core host unavailable")
	} else {
		switch req.Method {
		case "core.emit_batch":
			var params struct {
				ConvKey  string         `json:"conv_key"`
				Messages []comm.Message `json:"messages"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				callErr = err
			} else if params.ConvKey == "" || len(params.Messages) == 0 {
				callErr = errors.New("core.emit_batch requires non-empty conv_key and messages")
			} else {
				p.host.EmitBatch(params.ConvKey, params.Messages)
				result = map[string]any{"ok": true}
			}
		case "core.llm_call":
			var params struct {
				Role         string   `json:"role"`
				SystemPrompt string   `json:"system_prompt"`
				UserContent  string   `json:"user_content"`
				ImageURLs    []string `json:"image_urls"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				callErr = err
			} else {
				text, err := p.host.LLMCall(ctx, params.Role, params.SystemPrompt, params.UserContent, params.ImageURLs)
				if err != nil {
					callErr = err
				} else {
					result = map[string]any{"text": text}
				}
			}
		case "core.contact_get":
			var params struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				callErr = err
			} else {
				result, callErr = p.host.ContactGet(params.Kind, params.ID)
			}
		case "core.proactive_send":
			var params struct {
				ConvKey string `json:"conv_key"`
				Channel string `json:"channel"`
				Intent  string `json:"intent"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				callErr = err
			} else {
				if err := p.host.ProactiveSend(ctx, params.ConvKey, params.Channel, params.Intent); err != nil {
					callErr = err
				} else {
					result = map[string]any{"ok": true}
				}
			}
		default:
			callErr = fmt.Errorf("unknown core method %q", req.Method)
		}
	}

	if len(req.ID) == 0 {
		return // notification
	}
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(req.ID),
	}
	if callErr != nil {
		resp["error"] = map[string]any{"code": -32001, "message": callErr.Error()}
	} else {
		resp["result"] = result
	}
	_ = p.writeJSON(resp)
}

func (p *ExternalPlugin) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')

	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.stdin == nil {
		return errors.New("plugin stdin closed")
	}
	_, err = p.stdin.Write(b)
	return err
}

func (p *ExternalPlugin) call(ctx context.Context, method string, params any, out any) error {
	p.mu.Lock()
	name := p.manifest.Name
	timeout := p.timeout
	if !p.running {
		status := p.status
		p.mu.Unlock()
		return fmt.Errorf("plugin %s is not running (%s)", name, status)
	}
	id := p.nextID.Add(1)
	idKey := fmt.Sprintf("%d", id)
	ch := make(chan rpcResponse, 1)
	p.pending[idKey] = ch
	p.mu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := p.writeJSON(req); err != nil {
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
		return err
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode rpc result: %w", err)
			}
		}
		return nil
	case <-callCtx.Done():
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
		return fmt.Errorf("plugin %s call %s timeout/canceled: %w", name, method, callCtx.Err())
	}
}

func (p *ExternalPlugin) OnInbound(ctx context.Context, in InboundInput) (InboundResult, error) {
	var res InboundResult
	if err := p.call(ctx, "hook.on_inbound", in, &res); err != nil {
		return InboundResult{Action: "pass", Message: &in.Message}, err
	}
	if res.Action == "" {
		res.Action = "pass"
	}
	if res.Message == nil {
		res.Message = &in.Message
	}
	return res, nil
}

func (p *ExternalPlugin) BeforeThink(ctx context.Context, in BeforeThinkInput) (BeforeThinkResult, error) {
	var res BeforeThinkResult
	if err := p.call(ctx, "hook.before_think", in, &res); err != nil {
		return BeforeThinkResult{}, err
	}
	return res, nil
}

func (p *ExternalPlugin) ExecuteTool(ctx context.Context, in ToolCallInput) (ToolCallResult, error) {
	var res ToolCallResult
	if err := p.call(ctx, "tool.execute", in, &res); err != nil {
		return ToolCallResult{Error: err.Error()}, err
	}
	return res, nil
}

func (p *ExternalPlugin) BeforeSend(ctx context.Context, in BeforeSendInput) (BeforeSendResult, error) {
	var res BeforeSendResult
	if err := p.call(ctx, "hook.before_send", in, &res); err != nil {
		return BeforeSendResult{Bubbles: in.Bubbles}, err
	}
	return res, nil
}

func (p *ExternalPlugin) OnIdle(ctx context.Context, in OnIdleInput) (OnIdleResult, error) {
	var res OnIdleResult
	if err := p.call(ctx, "hook.on_idle", in, &res); err != nil {
		return OnIdleResult{}, err
	}
	return res, nil
}

func (p *ExternalPlugin) Close() error {
	p.mu.Lock()
	p.closed = true
	oldCmd, oldStdin := p.detachProcessLocked("stopped")
	p.mu.Unlock()

	terminateProcess(oldCmd, oldStdin)
	return nil
}
