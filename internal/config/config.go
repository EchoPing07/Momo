package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Agent     AgentConfig     `yaml:"agent" json:"agent"`
	Dashboard DashboardConfig `yaml:"dashboard" json:"dashboard"`
	LLM       LLMConfig       `yaml:"llm" json:"llm"`
	Dream     DreamConfig     `yaml:"dream" json:"dream"`
	Channels  ChannelsConfig  `yaml:"channels" json:"channels"`
	Plugins   PluginsConfig   `yaml:"plugins" json:"plugins"`
}

type AgentConfig struct {
	Name    string `yaml:"name" json:"name"`
	DataDir string `yaml:"data_dir" json:"data_dir"`
}

type DashboardConfig struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Addr     string `yaml:"addr" json:"addr"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
}

type LLMEndpointConfig struct {
	BaseURL     string   `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	APIKey      string   `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	Model       string   `yaml:"model,omitempty" json:"model,omitempty"`
	TimeoutSec  int      `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	Temperature *float64 `yaml:"temperature,omitempty" json:"temperature,omitempty"`
}

type LLMConfig struct {
	Default LLMEndpointConfig `yaml:"default" json:"default"`
	Planner LLMEndpointConfig `yaml:"planner,omitempty" json:"planner,omitempty"`
	Replyer LLMEndpointConfig `yaml:"replyer,omitempty" json:"replyer,omitempty"`
	Memory  LLMEndpointConfig `yaml:"memory,omitempty" json:"memory,omitempty"`
}

type DreamConfig struct {
	IdleMinutes    int    `yaml:"idle_minutes" json:"idle_minutes"`
	MinNewMessages int    `yaml:"min_new_messages" json:"min_new_messages"`
	DeepDreamCron  string `yaml:"deep_dream_cron,omitempty" json:"deep_dream_cron,omitempty"`
}

type ChannelsConfig struct {
	WebChat WebChatConfig `yaml:"webchat" json:"webchat"`
	QQ      QQConfig      `yaml:"qq" json:"qq"`
	// LegacyWebUI preserves backwards compatibility with v0.1 config.yaml files.
	LegacyWebUI *LegacyWebUIConfig `yaml:"webui,omitempty" json:"-"`
}

type WebChatConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
}

type LegacyWebUIConfig struct {
	Enabled  *bool  `yaml:"enabled,omitempty"`
	Addr     string `yaml:"addr,omitempty"`
	Password string `yaml:"password,omitempty"`
}

type QQConfig struct {
	Enabled         bool   `yaml:"enabled" json:"enabled"`
	AppID           string `yaml:"app_id,omitempty" json:"app_id,omitempty"`
	ClientSecret    string `yaml:"client_secret,omitempty" json:"client_secret,omitempty"`
	Mode            string `yaml:"mode,omitempty" json:"mode,omitempty"`                           // "websocket" (default) | "webhook"
	Sandbox         bool   `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`                     // true -> use sandbox API host when api_base_url is empty
	APIBaseURL      string `yaml:"api_base_url,omitempty" json:"api_base_url,omitempty"`           // default: https://api.bot.qq.com
	TokenURL        string `yaml:"token_url,omitempty" json:"token_url,omitempty"`                 // default: https://api.bot.qq.com/app/getAppAccessToken
	SendMode        string `yaml:"send_mode,omitempty" json:"send_mode,omitempty"`                 // "proactive" (default) | "passive_first"
	PassiveFallback *bool  `yaml:"passive_fallback,omitempty" json:"passive_fallback,omitempty"`   // default: true (fallback to passive reply if proactive fails & fresh msg_id exists)
	Intents         int    `yaml:"intents,omitempty" json:"intents,omitempty"`                     // default: 1<<25 (GROUP_AND_C2C_EVENT only, no guild)
	WebhookAddr     string `yaml:"webhook_addr,omitempty" json:"webhook_addr,omitempty"`           // default: 0.0.0.0:8080 (webhook mode)
	WebhookPath     string `yaml:"webhook_path,omitempty" json:"webhook_path,omitempty"`           // default: /qq/webhook
	WebhookTLSCert  string `yaml:"webhook_tls_cert,omitempty" json:"webhook_tls_cert,omitempty"`   // optional TLS cert file for direct HTTPS webhook
	WebhookTLSKey   string `yaml:"webhook_tls_key,omitempty" json:"webhook_tls_key,omitempty"`     // optional TLS key file for direct HTTPS webhook
	VerifySignature *bool  `yaml:"verify_signature,omitempty" json:"verify_signature,omitempty"`   // default: true (Ed25519 signature check in webhook mode)
}

type PluginsConfig struct {
	Dir     string               `yaml:"dir" json:"dir"`
	Builtin BuiltinPluginsConfig `yaml:"builtin" json:"builtin"`
}

type BuiltinPluginsConfig struct {
	Debounce     DebounceConfig     `yaml:"debounce" json:"debounce"`
	MemoryInject MemoryInjectConfig `yaml:"memory_inject" json:"memory_inject"`
	DreamMemory  DreamMemoryConfig  `yaml:"dream_memory" json:"dream_memory"`
	HumanSplit   HumanSplitConfig   `yaml:"human_split" json:"human_split"`
}

type DebounceConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	WaitMs  int  `yaml:"wait_ms" json:"wait_ms"`
}

type MemoryInjectConfig struct {
	Enabled        bool `yaml:"enabled" json:"enabled"`
	RecentMessages int  `yaml:"recent_messages" json:"recent_messages"`
}

type DreamMemoryConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
}

type HumanSplitConfig struct {
	Enabled    bool `yaml:"enabled" json:"enabled"`
	MinDelayMs int  `yaml:"min_delay_ms" json:"min_delay_ms"`
	MaxDelayMs int  `yaml:"max_delay_ms" json:"max_delay_ms"`
}

type LLMUpdate struct {
	BaseURL      string   `json:"base_url"`
	Model        string   `json:"model"`
	APIKey       string   `json:"api_key"`
	TimeoutSec   int      `json:"timeout_sec"`
	PlannerModel string   `json:"planner_model,omitempty"`
	ReplyerModel string   `json:"replyer_model,omitempty"`
	MemoryModel  string   `json:"memory_model,omitempty"`
	PlannerTemp  *float64 `json:"planner_temp,omitempty"`
	ReplyerTemp  *float64 `json:"replyer_temp,omitempty"`
	MemoryTemp   *float64 `json:"memory_temp,omitempty"`
}

type LLMSettingsView struct {
	BaseURL          string  `json:"base_url"`
	Model            string  `json:"model"`
	APIKeyConfigured bool    `json:"api_key_configured"`
	APIKeyHint       string  `json:"api_key_hint"`
	TimeoutSec       int     `json:"timeout_sec"`
	PlannerModel     string  `json:"planner_model"`
	ReplyerModel     string  `json:"replyer_model"`
	MemoryModel      string  `json:"memory_model"`
	PlannerTemp      float64 `json:"planner_temp"`
	ReplyerTemp      float64 `json:"replyer_temp"`
	MemoryTemp       float64 `json:"memory_temp"`
}

type DreamUpdate struct {
	IdleMinutes    *int    `json:"idle_minutes,omitempty"`
	MinNewMessages *int    `json:"min_new_messages,omitempty"`
	DeepDreamCron  *string `json:"deep_dream_cron,omitempty"`
}

type BuiltinPluginUpdate struct {
	Name           string `json:"name"` // "debounce" | "memory_inject" | "dream_memory" | "human_split"
	Enabled        *bool  `json:"enabled,omitempty"`
	WaitMs         *int   `json:"wait_ms,omitempty"`
	RecentMessages *int   `json:"recent_messages,omitempty"`
	MinDelayMs     *int   `json:"min_delay_ms,omitempty"`
	MaxDelayMs     *int   `json:"max_delay_ms,omitempty"`
}

type QQSettingsView struct {
	Enabled                bool   `json:"enabled"`
	AppID                  string `json:"app_id"`
	ClientSecretConfigured bool   `json:"client_secret_configured"`
	ClientSecretHint       string `json:"client_secret_hint"`
	Mode                   string `json:"mode"`
	Sandbox                bool   `json:"sandbox"`
	APIBaseURL             string `json:"api_base_url"`
	TokenURL               string `json:"token_url"`
	SendMode               string `json:"send_mode"`
	PassiveFallback        bool   `json:"passive_fallback"`
	WebhookAddr            string `json:"webhook_addr"`
	WebhookPath            string `json:"webhook_path"`
	VerifySignature        bool   `json:"verify_signature"`
}

type ChannelsSettingsView struct {
	WebChat WebChatConfig  `json:"webchat"`
	QQ      QQSettingsView `json:"qq"`
}

type ChannelConfigUpdate struct {
	Channel         string  `json:"channel"` // "webchat" | "qq"
	Enabled         *bool   `json:"enabled,omitempty"`
	AppID           *string `json:"app_id,omitempty"`
	ClientSecret    *string `json:"client_secret,omitempty"` // empty string = keep existing
	Mode            *string `json:"mode,omitempty"`
	Sandbox         *bool   `json:"sandbox,omitempty"`
	APIBaseURL      *string `json:"api_base_url,omitempty"`
	TokenURL        *string `json:"token_url,omitempty"`
	SendMode        *string `json:"send_mode,omitempty"`
	PassiveFallback *bool   `json:"passive_fallback,omitempty"`
	WebhookAddr     *string `json:"webhook_addr,omitempty"`
	WebhookPath     *string `json:"webhook_path,omitempty"`
	VerifySignature *bool   `json:"verify_signature,omitempty"`
}

var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func ExpandEnv(s string) string {
	return envPattern.ReplaceAllStringFunc(s, func(match string) string {
		sub := envPattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return ""
		}
		return os.Getenv(sub[1])
	})
}

func floatPtr(v float64) *float64 { return &v }

func DefaultConfig() Config {
	return Config{
		Agent: AgentConfig{
			Name:    "毛毛",
			DataDir: "./data",
		},
		Dashboard: DashboardConfig{
			Enabled:  true,
			Addr:     "0.0.0.0:10088",
			Password: "password",
		},
		LLM: LLMConfig{
			Default: LLMEndpointConfig{
				BaseURL:    "https://api.deepseek.com/v1",
				APIKey:     "${MOMO_API_KEY}",
				Model:      "deepseek-v4.1-flash",
				TimeoutSec: 45,
			},
			Planner: LLMEndpointConfig{Temperature: floatPtr(0.3)},
			Replyer: LLMEndpointConfig{Temperature: floatPtr(0.85)},
			Memory:  LLMEndpointConfig{Temperature: floatPtr(0.2)},
		},
		Dream: DreamConfig{
			IdleMinutes:    5,
			MinNewMessages: 3,
			DeepDreamCron:  "0 4 * * *",
		},
		Channels: ChannelsConfig{
			WebChat: WebChatConfig{Enabled: true},
		},
		Plugins: PluginsConfig{
			Dir: "./plugins",
			Builtin: BuiltinPluginsConfig{
				Debounce:     DebounceConfig{Enabled: true, WaitMs: 4500},
				MemoryInject: MemoryInjectConfig{Enabled: true, RecentMessages: 20},
				DreamMemory:  DreamMemoryConfig{Enabled: true},
				HumanSplit:   HumanSplitConfig{Enabled: true, MinDelayMs: 400, MaxDelayMs: 1500},
			},
		},
	}
}

type Manager struct {
	mu       sync.RWMutex
	path     string
	raw      Config
	resolved Config
}

func Load(path string) (*Manager, error) {
	raw := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			m := &Manager{path: path, raw: raw}
			m.resolved = resolveConfig(raw)
			return m, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	// Detect whether top-level `dashboard:` was explicitly present in file
	var rawMap map[string]any
	_ = yaml.Unmarshal(data, &rawMap)
	_, hasDashboard := rawMap["dashboard"]

	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	// Migrate legacy channels.webui -> dashboard + channels.webchat if dashboard wasn't configured
	if raw.Channels.LegacyWebUI != nil {
		leg := raw.Channels.LegacyWebUI
		if !hasDashboard {
			if leg.Enabled != nil {
				raw.Dashboard.Enabled = *leg.Enabled
				raw.Channels.WebChat.Enabled = *leg.Enabled
			}
			if leg.Addr != "" {
				raw.Dashboard.Addr = leg.Addr
			}
			// Preserve explicit empty password if legacy key had it
			raw.Dashboard.Password = leg.Password
		}
		raw.Channels.LegacyWebUI = nil
	}

	applyDefaults(&raw)
	m := &Manager{
		path:     path,
		raw:      raw,
		resolved: resolveConfig(raw),
	}
	return m, nil
}

func applyDefaults(c *Config) {
	if strings.TrimSpace(c.Agent.Name) == "" {
		c.Agent.Name = "毛毛"
	}
	if strings.TrimSpace(c.Agent.DataDir) == "" {
		c.Agent.DataDir = "./data"
	}
	if strings.TrimSpace(c.Dashboard.Addr) == "" {
		c.Dashboard.Addr = "0.0.0.0:10088"
	}
	if c.LLM.Default.TimeoutSec <= 0 {
		c.LLM.Default.TimeoutSec = 45
	}
	if c.LLM.Planner.Temperature == nil {
		c.LLM.Planner.Temperature = floatPtr(0.3)
	}
	if c.LLM.Replyer.Temperature == nil {
		c.LLM.Replyer.Temperature = floatPtr(0.85)
	}
	if c.LLM.Memory.Temperature == nil {
		c.LLM.Memory.Temperature = floatPtr(0.2)
	}
	if c.Dream.IdleMinutes <= 0 {
		c.Dream.IdleMinutes = 5
	}
	if c.Dream.MinNewMessages <= 0 {
		c.Dream.MinNewMessages = 3
	}
	if strings.TrimSpace(c.Plugins.Dir) == "" {
		c.Plugins.Dir = "./plugins"
	}
	if c.Plugins.Builtin.Debounce.WaitMs < 0 {
		c.Plugins.Builtin.Debounce.WaitMs = 4500
	}
	if c.Plugins.Builtin.MemoryInject.RecentMessages <= 0 {
		c.Plugins.Builtin.MemoryInject.RecentMessages = 20
	}
	if c.Plugins.Builtin.HumanSplit.MinDelayMs <= 0 {
		c.Plugins.Builtin.HumanSplit.MinDelayMs = 400
	}
	if c.Plugins.Builtin.HumanSplit.MaxDelayMs < c.Plugins.Builtin.HumanSplit.MinDelayMs {
		c.Plugins.Builtin.HumanSplit.MaxDelayMs = 1500
	}
}

func resolveEndpoint(e LLMEndpointConfig) LLMEndpointConfig {
	out := e
	out.BaseURL = strings.TrimRight(strings.TrimSpace(ExpandEnv(e.BaseURL)), "/")
	out.APIKey = strings.TrimSpace(ExpandEnv(e.APIKey))
	out.Model = strings.TrimSpace(ExpandEnv(e.Model))
	if e.Temperature != nil {
		v := *e.Temperature
		out.Temperature = &v
	}
	return out
}

func resolveConfig(raw Config) Config {
	res := raw
	res.Agent.Name = ExpandEnv(raw.Agent.Name)
	res.Agent.DataDir = ExpandEnv(raw.Agent.DataDir)
	res.Dashboard.Addr = ExpandEnv(raw.Dashboard.Addr)
	res.Dashboard.Password = ExpandEnv(raw.Dashboard.Password)
	res.LLM.Default = resolveEndpoint(raw.LLM.Default)
	res.LLM.Planner = resolveEndpoint(raw.LLM.Planner)
	res.LLM.Replyer = resolveEndpoint(raw.LLM.Replyer)
	res.LLM.Memory = resolveEndpoint(raw.LLM.Memory)
	res.Channels.QQ.AppID = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.AppID))
	res.Channels.QQ.ClientSecret = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.ClientSecret))
	res.Channels.QQ.Mode = strings.ToLower(strings.TrimSpace(ExpandEnv(raw.Channels.QQ.Mode)))
	res.Channels.QQ.APIBaseURL = strings.TrimRight(strings.TrimSpace(ExpandEnv(raw.Channels.QQ.APIBaseURL)), "/")
	res.Channels.QQ.TokenURL = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.TokenURL))
	res.Channels.QQ.SendMode = strings.ToLower(strings.TrimSpace(ExpandEnv(raw.Channels.QQ.SendMode)))
	res.Channels.QQ.WebhookAddr = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.WebhookAddr))
	res.Channels.QQ.WebhookPath = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.WebhookPath))
	res.Channels.QQ.WebhookTLSCert = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.WebhookTLSCert))
	res.Channels.QQ.WebhookTLSKey = strings.TrimSpace(ExpandEnv(raw.Channels.QQ.WebhookTLSKey))
	if raw.Channels.QQ.PassiveFallback != nil {
		v := *raw.Channels.QQ.PassiveFallback
		res.Channels.QQ.PassiveFallback = &v
	}
	if raw.Channels.QQ.VerifySignature != nil {
		v := *raw.Channels.QQ.VerifySignature
		res.Channels.QQ.VerifySignature = &v
	}
	res.Plugins.Dir = ExpandEnv(raw.Plugins.Dir)
	return res
}

func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.resolved
}

func (m *Manager) ResolveLLM(role string) LLMEndpointConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	base := m.resolved.LLM.Default
	var over LLMEndpointConfig
	var defaultTemp float64
	switch strings.ToLower(role) {
	case "planner":
		over = m.resolved.LLM.Planner
		defaultTemp = 0.3
	case "replyer":
		over = m.resolved.LLM.Replyer
		defaultTemp = 0.85
	case "memory":
		over = m.resolved.LLM.Memory
		defaultTemp = 0.2
	default:
		defaultTemp = 0.7
	}

	merged := base
	if over.BaseURL != "" {
		merged.BaseURL = over.BaseURL
	}
	if over.APIKey != "" {
		merged.APIKey = over.APIKey
	}
	if over.Model != "" {
		merged.Model = over.Model
	}
	if over.TimeoutSec > 0 {
		merged.TimeoutSec = over.TimeoutSec
	}
	if over.Temperature != nil {
		v := *over.Temperature
		merged.Temperature = &v
	} else if merged.Temperature == nil {
		merged.Temperature = floatPtr(defaultTemp)
	}
	if merged.TimeoutSec <= 0 {
		merged.TimeoutSec = 45
	}
	return merged
}

func (m *Manager) LLMSettings() LLMSettingsView {
	m.mu.RLock()
	defer m.mu.RUnlock()

	key := m.resolved.LLM.Default.APIKey
	rawKey := m.raw.LLM.Default.APIKey
	hint := "未配置"
	if key != "" {
		if len(key) <= 8 {
			hint = "已配置 (***)"
		} else {
			hint = key[:4] + "..." + key[len(key)-4:]
		}
	} else if strings.Contains(rawKey, "${") {
		hint = fmt.Sprintf("未配置 (环境变量 %s 为空)", rawKey)
	}

	pt, rt, mt := 0.3, 0.85, 0.2
	if m.resolved.LLM.Planner.Temperature != nil {
		pt = *m.resolved.LLM.Planner.Temperature
	}
	if m.resolved.LLM.Replyer.Temperature != nil {
		rt = *m.resolved.LLM.Replyer.Temperature
	}
	if m.resolved.LLM.Memory.Temperature != nil {
		mt = *m.resolved.LLM.Memory.Temperature
	}

	return LLMSettingsView{
		BaseURL:          m.resolved.LLM.Default.BaseURL,
		Model:            m.resolved.LLM.Default.Model,
		APIKeyConfigured: key != "",
		APIKeyHint:       hint,
		TimeoutSec:       m.resolved.LLM.Default.TimeoutSec,
		PlannerModel:     m.resolved.LLM.Planner.Model,
		ReplyerModel:     m.resolved.LLM.Replyer.Model,
		MemoryModel:      m.resolved.LLM.Memory.Model,
		PlannerTemp:      pt,
		ReplyerTemp:      rt,
		MemoryTemp:       mt,
	}
}

func (m *Manager) UpdateLLM(u LLMUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(u.BaseURL) != "" {
		m.raw.LLM.Default.BaseURL = strings.TrimRight(strings.TrimSpace(u.BaseURL), "/")
	}
	if strings.TrimSpace(u.Model) != "" {
		m.raw.LLM.Default.Model = strings.TrimSpace(u.Model)
	}
	if strings.TrimSpace(u.APIKey) != "" {
		m.raw.LLM.Default.APIKey = strings.TrimSpace(u.APIKey)
	}
	if u.TimeoutSec > 0 {
		m.raw.LLM.Default.TimeoutSec = u.TimeoutSec
	}
	m.raw.LLM.Planner.Model = strings.TrimSpace(u.PlannerModel)
	m.raw.LLM.Replyer.Model = strings.TrimSpace(u.ReplyerModel)
	m.raw.LLM.Memory.Model = strings.TrimSpace(u.MemoryModel)

	if u.PlannerTemp != nil {
		v := *u.PlannerTemp
		m.raw.LLM.Planner.Temperature = &v
	}
	if u.ReplyerTemp != nil {
		v := *u.ReplyerTemp
		m.raw.LLM.Replyer.Temperature = &v
	}
	if u.MemoryTemp != nil {
		v := *u.MemoryTemp
		m.raw.LLM.Memory.Temperature = &v
	}

	m.resolved = resolveConfig(m.raw)
	if m.path == "" {
		return nil
	}
	return m.saveLocked()
}

func (m *Manager) UpdateDream(u DreamUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if u.IdleMinutes != nil && *u.IdleMinutes > 0 {
		m.raw.Dream.IdleMinutes = *u.IdleMinutes
	}
	if u.MinNewMessages != nil && *u.MinNewMessages > 0 {
		m.raw.Dream.MinNewMessages = *u.MinNewMessages
	}
	if u.DeepDreamCron != nil {
		m.raw.Dream.DeepDreamCron = strings.TrimSpace(*u.DeepDreamCron)
	}

	m.resolved = resolveConfig(m.raw)
	if m.path == "" {
		return nil
	}
	return m.saveLocked()
}

func (m *Manager) UpdateBuiltinPlugin(u BuiltinPluginUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch strings.ToLower(strings.TrimSpace(u.Name)) {
	case "debounce":
		if u.Enabled != nil {
			m.raw.Plugins.Builtin.Debounce.Enabled = *u.Enabled
		}
		if u.WaitMs != nil && *u.WaitMs >= 0 {
			m.raw.Plugins.Builtin.Debounce.WaitMs = *u.WaitMs
		}
	case "memory_inject":
		if u.Enabled != nil {
			m.raw.Plugins.Builtin.MemoryInject.Enabled = *u.Enabled
		}
		if u.RecentMessages != nil && *u.RecentMessages > 0 {
			m.raw.Plugins.Builtin.MemoryInject.RecentMessages = *u.RecentMessages
		}
	case "dream_memory":
		if u.Enabled != nil {
			m.raw.Plugins.Builtin.DreamMemory.Enabled = *u.Enabled
		}
	case "human_split":
		if u.Enabled != nil {
			m.raw.Plugins.Builtin.HumanSplit.Enabled = *u.Enabled
		}
		if u.MinDelayMs != nil && *u.MinDelayMs >= 0 {
			m.raw.Plugins.Builtin.HumanSplit.MinDelayMs = *u.MinDelayMs
		}
		if u.MaxDelayMs != nil && *u.MaxDelayMs >= 0 {
			m.raw.Plugins.Builtin.HumanSplit.MaxDelayMs = *u.MaxDelayMs
		}
		if m.raw.Plugins.Builtin.HumanSplit.MaxDelayMs < m.raw.Plugins.Builtin.HumanSplit.MinDelayMs {
			m.raw.Plugins.Builtin.HumanSplit.MaxDelayMs = m.raw.Plugins.Builtin.HumanSplit.MinDelayMs
		}
	default:
		return fmt.Errorf("unknown builtin plugin %q", u.Name)
	}

	m.resolved = resolveConfig(m.raw)
	if m.path == "" {
		return nil
	}
	return m.saveLocked()
}

func (m *Manager) ChannelsSettings() ChannelsSettingsView {
	m.mu.RLock()
	defer m.mu.RUnlock()

	qq := m.resolved.Channels.QQ
	rawSecret := m.raw.Channels.QQ.ClientSecret
	secret := qq.ClientSecret
	hint := "未配置"
	if secret != "" {
		if len(secret) <= 8 {
			hint = "已配置 (***)"
		} else {
			hint = secret[:4] + "..." + secret[len(secret)-4:]
		}
	} else if strings.Contains(rawSecret, "${") {
		hint = fmt.Sprintf("未配置 (环境变量 %s 为空)", rawSecret)
	}

	mode := qq.Mode
	if mode == "" {
		mode = "websocket"
	}
	sendMode := qq.SendMode
	if sendMode == "" {
		sendMode = "proactive"
	}
	passiveFallback := true
	if qq.PassiveFallback != nil {
		passiveFallback = *qq.PassiveFallback
	}
	verifySignature := true
	if qq.VerifySignature != nil {
		verifySignature = *qq.VerifySignature
	}
	webhookAddr := qq.WebhookAddr
	if webhookAddr == "" {
		webhookAddr = "0.0.0.0:8080"
	}
	webhookPath := qq.WebhookPath
	if webhookPath == "" {
		webhookPath = "/qq/webhook"
	}

	return ChannelsSettingsView{
		WebChat: m.resolved.Channels.WebChat,
		QQ: QQSettingsView{
			Enabled:                qq.Enabled,
			AppID:                  qq.AppID,
			ClientSecretConfigured: secret != "",
			ClientSecretHint:       hint,
			Mode:                   mode,
			Sandbox:                qq.Sandbox,
			APIBaseURL:             qq.APIBaseURL,
			TokenURL:               qq.TokenURL,
			SendMode:               sendMode,
			PassiveFallback:        passiveFallback,
			WebhookAddr:            webhookAddr,
			WebhookPath:            webhookPath,
			VerifySignature:        verifySignature,
		},
	}
}

func (m *Manager) UpdateChannelConfig(u ChannelConfigUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch strings.ToLower(strings.TrimSpace(u.Channel)) {
	case "webchat":
		if u.Enabled != nil {
			m.raw.Channels.WebChat.Enabled = *u.Enabled
		}
	case "qq":
		var mode string
		if u.Mode != nil {
			mode = strings.ToLower(strings.TrimSpace(*u.Mode))
			if mode != "websocket" && mode != "webhook" {
				return fmt.Errorf("invalid qq mode %q: must be websocket or webhook", *u.Mode)
			}
		}
		var sendMode string
		if u.SendMode != nil {
			sendMode = strings.ToLower(strings.TrimSpace(*u.SendMode))
			if sendMode != "proactive" && sendMode != "passive_first" {
				return fmt.Errorf("invalid qq send_mode %q: must be proactive or passive_first", *u.SendMode)
			}
		}

		if u.Enabled != nil {
			m.raw.Channels.QQ.Enabled = *u.Enabled
		}
		if u.AppID != nil {
			m.raw.Channels.QQ.AppID = strings.TrimSpace(*u.AppID)
		}
		if u.ClientSecret != nil && strings.TrimSpace(*u.ClientSecret) != "" {
			m.raw.Channels.QQ.ClientSecret = strings.TrimSpace(*u.ClientSecret)
		}
		if u.Mode != nil {
			m.raw.Channels.QQ.Mode = mode
		}
		if u.Sandbox != nil {
			m.raw.Channels.QQ.Sandbox = *u.Sandbox
		}
		if u.APIBaseURL != nil {
			m.raw.Channels.QQ.APIBaseURL = strings.TrimRight(strings.TrimSpace(*u.APIBaseURL), "/")
		}
		if u.TokenURL != nil {
			m.raw.Channels.QQ.TokenURL = strings.TrimSpace(*u.TokenURL)
		}
		if u.SendMode != nil {
			m.raw.Channels.QQ.SendMode = sendMode
		}
		if u.PassiveFallback != nil {
			v := *u.PassiveFallback
			m.raw.Channels.QQ.PassiveFallback = &v
		}
		if u.WebhookAddr != nil {
			m.raw.Channels.QQ.WebhookAddr = strings.TrimSpace(*u.WebhookAddr)
		}
		if u.WebhookPath != nil {
			m.raw.Channels.QQ.WebhookPath = strings.TrimSpace(*u.WebhookPath)
		}
		if u.VerifySignature != nil {
			v := *u.VerifySignature
			m.raw.Channels.QQ.VerifySignature = &v
		}
	default:
		return fmt.Errorf("unknown channel %q", u.Channel)
	}

	m.resolved = resolveConfig(m.raw)
	if m.path == "" {
		return nil
	}
	return m.saveLocked()
}

func (m *Manager) saveLocked() error {
	data, err := yaml.Marshal(&m.raw)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	dir := filepath.Dir(m.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir config dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpPath, m.path); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("rename temp config: %w", err)
	}
	return nil
}
