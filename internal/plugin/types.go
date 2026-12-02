package plugin

import (
	"context"

	"momo/internal/comm"
)

type HookName string

const (
	HookOnInbound   HookName = "on_inbound"
	HookBeforeThink HookName = "before_think"
	HookBeforeSend  HookName = "before_send"
	HookOnIdle      HookName = "on_idle"
)

type ToolSpec struct {
	Name        string         `yaml:"name" json:"name"`
	Description string         `yaml:"description" json:"description"`
	Parameters  map[string]any `yaml:"parameters,omitempty" json:"parameters,omitempty"`
}

type InboundInput struct {
	Message     comm.Message `json:"message"`
	ConvSummary string       `json:"conv_summary,omitempty"`
}

type InboundResult struct {
	Action  string         `json:"action"` // "pass" | "drop" | "hold"
	Message *comm.Message  `json:"message,omitempty"`
	Reason  string         `json:"reason,omitempty"`
	Meta    map[string]any `json:"meta,omitempty"`
}

type BeforeThinkInput struct {
	ConvKey  string         `json:"conv_key"`
	Channel  string         `json:"channel"`
	PersonID string         `json:"person_id,omitempty"`
	GroupID  string         `json:"group_id,omitempty"`
	Messages []comm.Message `json:"messages"`
}

type BeforeThinkResult struct {
	PromptSnippets []string `json:"prompt_snippets,omitempty"`
}

type ToolCallInput struct {
	ConvKey  string         `json:"conv_key"`
	ToolName string         `json:"tool_name"`
	Args     map[string]any `json:"args,omitempty"`
}

type ToolCallResult struct {
	Output string `json:"output"`
	Error  string `json:"error,omitempty"`
}

type BeforeSendInput struct {
	ConvKey string                `json:"conv_key"`
	Channel string                `json:"channel"`
	Text    string                `json:"text"`
	Intent  string                `json:"intent,omitempty"`
	Bubbles []comm.OutgoingBubble `json:"bubbles,omitempty"`
}

type BeforeSendResult struct {
	Bubbles     []comm.OutgoingBubble `json:"bubbles,omitempty"`
	Intercepted bool                  `json:"intercepted,omitempty"`
}

type OnIdleInput struct {
	Reason  string `json:"reason"` // "nap" | "deep_dream" | "manual"
	ConvKey string `json:"conv_key,omitempty"`
	Force   bool   `json:"force,omitempty"`
}

type OnIdleResult struct {
	Handled      bool     `json:"handled"`
	Summary      string   `json:"summary,omitempty"`
	UpdatedFiles []string `json:"updated_files,omitempty"`
}

type DreamReport struct {
	ConvKey      string   `json:"conv_key"`
	Reason       string   `json:"reason"`
	Skipped      bool     `json:"skipped"`
	SkipReason   string   `json:"skip_reason,omitempty"`
	NewMessages  int      `json:"new_messages"`
	Summary      string   `json:"summary"`
	UpdatedFiles []string `json:"updated_files,omitempty"`
}

// CoreHost exposes safe core capabilities to both builtin and external plugins.
type CoreHost interface {
	EmitBatch(convKey string, batch []comm.Message)
	LLMCall(ctx context.Context, role string, systemPrompt string, userContent string, imageURLs []string) (string, error)
	ContactGet(kind string, id string) (map[string]any, error)
	ProactiveSend(ctx context.Context, convKey string, channel string, intent string) error
	RunDream(ctx context.Context, convKey string, reason string, force bool) (*DreamReport, error)
	Contacts() *comm.ContactManager
}

type Plugin interface {
	Name() string
	Version() string
	Description() string
	Kind() string // "builtin" | "external"
	Hooks() []HookName
	Tools() []ToolSpec
	Enabled() bool
	Status() string
	OnInbound(ctx context.Context, in InboundInput) (InboundResult, error)
	BeforeThink(ctx context.Context, in BeforeThinkInput) (BeforeThinkResult, error)
	ExecuteTool(ctx context.Context, in ToolCallInput) (ToolCallResult, error)
	BeforeSend(ctx context.Context, in BeforeSendInput) (BeforeSendResult, error)
	OnIdle(ctx context.Context, in OnIdleInput) (OnIdleResult, error)
	Close() error
}

// ConfigurablePlugin can expose live runtime configuration fields to the Dashboard.
type ConfigurablePlugin interface {
	ConfigSnapshot() map[string]any
}

type PluginInfo struct {
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Description string         `json:"description"`
	Kind        string         `json:"kind"`
	Hooks       []HookName     `json:"hooks"`
	Tools       []ToolSpec     `json:"tools,omitempty"`
	Enabled     bool           `json:"enabled"`
	Status      string         `json:"status"`
	Config      map[string]any `json:"config,omitempty"`
	Dir         string         `json:"dir,omitempty"`
	Command     []string       `json:"command,omitempty"`
	TimeoutSec  int            `json:"timeout_sec,omitempty"`
	Restarts    int            `json:"restarts,omitempty"`
	HasManifest bool           `json:"has_manifest,omitempty"`
}

type ExternalManifestView struct {
	Name       string         `json:"name"`
	Path       string         `json:"path"`
	RawYAML    string         `json:"raw_yaml"`
	Config     map[string]any `json:"config,omitempty"`
	TimeoutSec int            `json:"timeout_sec"`
	Enabled    bool           `json:"enabled"`
}

// BasePlugin provides no-op defaults for hooks so concrete plugins only implement what they need.
type BasePlugin struct{}

func (BasePlugin) OnInbound(_ context.Context, in InboundInput) (InboundResult, error) {
	return InboundResult{Action: "pass", Message: &in.Message}, nil
}

func (BasePlugin) BeforeThink(_ context.Context, _ BeforeThinkInput) (BeforeThinkResult, error) {
	return BeforeThinkResult{}, nil
}

func (BasePlugin) ExecuteTool(_ context.Context, _ ToolCallInput) (ToolCallResult, error) {
	return ToolCallResult{Error: "tool not supported"}, nil
}

func (BasePlugin) BeforeSend(_ context.Context, in BeforeSendInput) (BeforeSendResult, error) {
	if len(in.Bubbles) > 0 {
		return BeforeSendResult{Bubbles: in.Bubbles}, nil
	}
	return BeforeSendResult{
		Bubbles: []comm.OutgoingBubble{{Text: in.Text}},
	}, nil
}

func (BasePlugin) OnIdle(_ context.Context, _ OnIdleInput) (OnIdleResult, error) {
	return OnIdleResult{}, nil
}

func (BasePlugin) Close() error { return nil }
