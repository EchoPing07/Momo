package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }

func TestChannelsSettingsDefaultsAndSecretHints(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	mgr, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	view := mgr.ChannelsSettings()
	if !view.WebChat.Enabled {
		t.Fatalf("expected default webchat enabled=true")
	}
	if view.QQ.Enabled {
		t.Fatalf("expected default qq enabled=false")
	}
	if view.QQ.Mode != "websocket" {
		t.Fatalf("expected default qq mode websocket, got %q", view.QQ.Mode)
	}
	if view.QQ.SendMode != "proactive" {
		t.Fatalf("expected default qq send_mode proactive, got %q", view.QQ.SendMode)
	}
	if !view.QQ.PassiveFallback {
		t.Fatalf("expected default passive_fallback=true")
	}
	if !view.QQ.VerifySignature {
		t.Fatalf("expected default verify_signature=true")
	}
	if view.QQ.WebhookAddr != "0.0.0.0:8080" {
		t.Fatalf("expected default webhook_addr 0.0.0.0:8080, got %q", view.QQ.WebhookAddr)
	}
	if view.QQ.WebhookPath != "/qq/webhook" {
		t.Fatalf("expected default webhook_path /qq/webhook, got %q", view.QQ.WebhookPath)
	}
	if view.QQ.ClientSecretConfigured || view.QQ.ClientSecretHint != "未配置" {
		t.Fatalf("unexpected empty secret view: configured=%v hint=%q", view.QQ.ClientSecretConfigured, view.QQ.ClientSecretHint)
	}

	// Unset env var hint
	t.Setenv("MOMO_TEST_QQ_SECRET", "")
	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel:      "qq",
		ClientSecret: strPtr("${MOMO_TEST_QQ_SECRET}"),
	}); err != nil {
		t.Fatalf("UpdateChannelConfig env placeholder: %v", err)
	}
	view = mgr.ChannelsSettings()
	if view.QQ.ClientSecretConfigured {
		t.Fatalf("expected secret not configured when env var empty")
	}
	if !strings.Contains(view.QQ.ClientSecretHint, "${MOMO_TEST_QQ_SECRET}") {
		t.Fatalf("expected env var hint, got %q", view.QQ.ClientSecretHint)
	}

	// Short secret hint
	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel:      "qq",
		ClientSecret: strPtr("short123"),
	}); err != nil {
		t.Fatalf("UpdateChannelConfig short secret: %v", err)
	}
	view = mgr.ChannelsSettings()
	if !view.QQ.ClientSecretConfigured || view.QQ.ClientSecretHint != "已配置 (***)" {
		t.Fatalf("unexpected short secret view: configured=%v hint=%q", view.QQ.ClientSecretConfigured, view.QQ.ClientSecretHint)
	}

	// Long secret hint
	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel:      "qq",
		ClientSecret: strPtr("abcd12345678wxyz"),
	}); err != nil {
		t.Fatalf("UpdateChannelConfig long secret: %v", err)
	}
	view = mgr.ChannelsSettings()
	if !view.QQ.ClientSecretConfigured || view.QQ.ClientSecretHint != "abcd...wxyz" {
		t.Fatalf("unexpected long secret view: configured=%v hint=%q", view.QQ.ClientSecretConfigured, view.QQ.ClientSecretHint)
	}
}

func TestUpdateChannelConfigPersistenceAndSecretPreservation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	mgr, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel: "webchat",
		Enabled: boolPtr(false),
	}); err != nil {
		t.Fatalf("UpdateChannelConfig webchat: %v", err)
	}

	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel:         "qq",
		Enabled:         boolPtr(true),
		AppID:           strPtr("10203040"),
		ClientSecret:    strPtr("super-secret-token-9999"),
		Mode:            strPtr("webhook"),
		Sandbox:         boolPtr(true),
		APIBaseURL:      strPtr("https://sandbox.api.sgroup.qq.com/"),
		TokenURL:        strPtr("https://bots.qq.com/app/getAppAccessToken"),
		SendMode:        strPtr("passive_first"),
		PassiveFallback: boolPtr(false),
		WebhookAddr:     strPtr("127.0.0.1:9090"),
		WebhookPath:     strPtr("/custom/qq"),
		VerifySignature: boolPtr(false),
	}); err != nil {
		t.Fatalf("UpdateChannelConfig qq: %v", err)
	}

	// Update QQ with empty ClientSecret -> must preserve existing secret
	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel:      "qq",
		AppID:        strPtr("55667788"),
		ClientSecret: strPtr("   "),
	}); err != nil {
		t.Fatalf("UpdateChannelConfig preserve secret: %v", err)
	}

	// Reload from disk to verify atomic YAML persistence
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("reload Load: %v", err)
	}

	gotCfg := reloaded.Get()
	if gotCfg.Channels.WebChat.Enabled {
		t.Fatalf("expected persisted webchat enabled=false")
	}
	if !gotCfg.Channels.QQ.Enabled || gotCfg.Channels.QQ.AppID != "55667788" {
		t.Fatalf("unexpected persisted qq config: %+v", gotCfg.Channels.QQ)
	}
	if gotCfg.Channels.QQ.ClientSecret != "super-secret-token-9999" {
		t.Fatalf("expected preserved client_secret, got %q", gotCfg.Channels.QQ.ClientSecret)
	}
	if gotCfg.Channels.QQ.APIBaseURL != "https://sandbox.api.sgroup.qq.com" {
		t.Fatalf("expected trimmed trailing slash on api_base_url, got %q", gotCfg.Channels.QQ.APIBaseURL)
	}

	view := reloaded.ChannelsSettings()
	if view.QQ.Mode != "webhook" || view.QQ.SendMode != "passive_first" || !view.QQ.Sandbox {
		t.Fatalf("unexpected reloaded qq view: %+v", view.QQ)
	}
	if view.QQ.PassiveFallback || view.QQ.VerifySignature {
		t.Fatalf("expected passive_fallback=false and verify_signature=false, got %+v", view.QQ)
	}
	if view.QQ.WebhookAddr != "127.0.0.1:9090" || view.QQ.WebhookPath != "/custom/qq" {
		t.Fatalf("unexpected webhook fields: %+v", view.QQ)
	}
	if !view.QQ.ClientSecretConfigured || view.QQ.ClientSecretHint != "supe...9999" {
		t.Fatalf("unexpected secret hint after reload: %+v", view.QQ)
	}
}

func TestUpdateChannelConfigValidation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	mgr, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel: "qq",
		Enabled: boolPtr(true),
		Mode:    strPtr("polling"),
	}); err == nil {
		t.Fatalf("expected error for invalid qq mode")
	}
	if mgr.ChannelsSettings().QQ.Enabled {
		t.Fatalf("failed validation must not partially mutate state")
	}

	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel:  "qq",
		SendMode: strPtr("invalid_send"),
	}); err == nil {
		t.Fatalf("expected error for invalid qq send_mode")
	}

	if err := mgr.UpdateChannelConfig(ChannelConfigUpdate{
		Channel: "telegram",
	}); err == nil {
		t.Fatalf("expected error for unknown channel")
	}
}
