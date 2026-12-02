package qq

import (
	"context"
	"errors"
	"strings"

	"momo/internal/comm"
	"momo/internal/config"
)

// Channel represents the QQ Official Bot channel entry in the ChannelRegistry (Phase 4).
type Channel struct {
	cfgMgr *config.Manager
}

func NewChannel(cfgMgr *config.Manager) *Channel {
	return &Channel{cfgMgr: cfgMgr}
}

func (c *Channel) Name() string { return "qq" }

func (c *Channel) Info() comm.ChannelInfo {
	cfg := c.cfgMgr.Get().Channels.QQ
	status := "disabled"
	desc := "QQ 官方机器人渠道（Phase 4 接入），支持全量群聊、私聊、主动发信与跨端身份映射。"
	if cfg.Enabled {
		if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
			status = "unconfigured"
			desc = "已启用但缺少 QQ_APP_ID / QQ_CLIENT_SECRET 凭证，待 Phase 4 完善接入。"
		} else {
			status = "planned"
			desc = "已配置凭证，等待 Phase 4 QQ 官方网关适配器实现。"
		}
	}
	return comm.ChannelInfo{
		Name:        "qq",
		DisplayName: "QQ 官方机器人",
		Kind:        "official",
		Enabled:     cfg.Enabled,
		Status:      status,
		Description: desc,
		Capabilities: map[string]bool{
			"dm":        true,
			"group":     true,
			"images":    true,
			"proactive": true,
		},
	}
}

func (c *Channel) Start(_ context.Context, _ comm.InboundHandler) error {
	// Non-fatal placeholder until Phase 4 QQ Bot gateway is implemented.
	return nil
}

func (c *Channel) Send(_ context.Context, _ comm.SendRequest) error {
	return errors.New("qq channel adapter is not yet implemented (Phase 4)")
}

func (c *Channel) Stop(_ context.Context) error { return nil }
