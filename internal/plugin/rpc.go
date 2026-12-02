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
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"momo/internal/comm"
)

type Manifest struct {
	Name        string     `yaml:"name"`
	Version     string     `yaml:"version"`
	Description string     `yaml:"description"`
	Enabled     *bool      `yaml:"enabled,omitempty"`
	Command     []string   `yaml:"command"`
	Hooks       []HookName `yaml:"hooks"`
	Tools       []ToolSpec `yaml:"tools"`
	TimeoutSec  int        `yaml:"timeout_sec,omitempty"`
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
	manifest Manifest
	dir      string
	host     CoreHost
	timeout  time.Duration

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
		manifest: m,
		dir:      filepath.Dir(manifestPath),
		host:     host,
		timeout:  timeout,
		pending:  make(map[string]chan rpcResponse),
		status:   "stopped",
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

func (p *ExternalPlugin) Name() string        { return p.manifest.Name }
func (p *ExternalPlugin) Version() string     { return p.manifest.Version }
func (p *ExternalPlugin) Description() string { return p.manifest.Description }
func (p *ExternalPlugin) Kind() string        { return "external" }
func (p *ExternalPlugin) Hooks() []HookName   { return p.manifest.Hooks }
func (p *ExternalPlugin) Tools() []ToolSpec   { return p.manifest.Tools }

func (p *ExternalPlugin) Enabled() bool {
	if p.manifest.Enabled != nil {
		return *p.manifest.Enabled
	}
	return true
}

func (p *ExternalPlugin) Status() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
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
	exe, err := resolveExecutable(p.manifest.Command[0])
	if err != nil {
		return err
	}
	args := p.manifest.Command[1:]
	cmd := exec.Command(exe, args...)
	cmd.Dir = p.dir
	cmd.Env = os.Environ()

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

	p.cmd = cmd
	p.stdin = stdin
	p.running = true
	p.status = "running"

	go p.readStdout(stdout, cmd)
	go p.readStderr(stderr)
	go p.watchExit(cmd)

	log.Printf("[plugin:%s] started subprocess (%s %v)", p.manifest.Name, exe, args)
	return nil
}

func (p *ExternalPlugin) readStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 32*1024), 1024*1024)
	for sc.Scan() {
		log.Printf("[plugin:%s:stderr] %s", p.manifest.Name, sc.Text())
	}
}

func (p *ExternalPlugin) readStdout(r io.Reader, cmd *exec.Cmd) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var env rpcEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			log.Printf("[plugin:%s] invalid jsonrpc line: %v", p.manifest.Name, err)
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
	p.running = false
	for id, ch := range p.pending {
		ch <- rpcResponse{Error: &rpcError{Code: -32000, Message: "plugin subprocess exited"}}
		delete(p.pending, id)
	}
	if p.closed {
		p.status = "stopped"
		p.mu.Unlock()
		return
	}
	p.restarts++
	restarts := p.restarts
	p.status = fmt.Sprintf("crashed (%v), restarting", err)
	p.mu.Unlock()

	log.Printf("[plugin:%s] exited unexpectedly: %v (attempt %d)", p.manifest.Name, err, restarts)
	if restarts > 5 {
		p.mu.Lock()
		p.status = "failed (too many restarts)"
		p.mu.Unlock()
		return
	}
	backoff := time.Duration(restarts) * 2 * time.Second
	time.Sleep(backoff)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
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
	if !p.running {
		p.mu.Unlock()
		return fmt.Errorf("plugin %s is not running (%s)", p.manifest.Name, p.status)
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

	callCtx, cancel := context.WithTimeout(ctx, p.timeout)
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
		return fmt.Errorf("plugin %s call %s timeout/canceled: %w", p.manifest.Name, method, callCtx.Err())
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
	cmd := p.cmd
	stdin := p.stdin
	p.running = false
	p.status = "stopped"
	p.mu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return nil
}
