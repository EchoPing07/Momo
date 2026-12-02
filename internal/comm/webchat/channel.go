package webchat

import (
	"context"
	"errors"
	"sync"

	"momo/internal/comm"
)

// Channel is a standalone built-in chat channel bridging Web Dashboard chats into momo's comm layer.
type Channel struct {
	mu        sync.RWMutex
	enabled   bool
	running   bool
	onMessage comm.InboundHandler
	onSend    func(req comm.SendRequest)
}

func NewChannel(enabled bool, onSend func(req comm.SendRequest)) *Channel {
	return &Channel{
		enabled: enabled,
		onSend:  onSend,
	}
}

func (c *Channel) Name() string { return "webchat" }

func (c *Channel) Info() comm.ChannelInfo {
	c.mu.RLock()
	enabled := c.enabled
	running := c.running
	c.mu.RUnlock()

	status := "disabled"
	if enabled {
		if running {
			status = "online"
		} else {
			status = "stopped"
		}
	}
	return comm.ChannelInfo{
		Name:        "webchat",
		DisplayName: "WebChat 网页对话",
		Kind:        "builtin",
		Enabled:     enabled,
		Status:      status,
		Description: "挂载于控制台的内置网页模拟渠道，支持单聊、多角色模拟群聊、图片直传与跨渠道身份测试。",
		Capabilities: map[string]bool{
			"dm":        true,
			"group":     true,
			"images":    true,
			"proactive": true,
		},
	}
}

func (c *Channel) Start(_ context.Context, onMessage comm.InboundHandler) error {
	c.mu.Lock()
	c.onMessage = onMessage
	c.running = true
	c.mu.Unlock()
	return nil
}

func (c *Channel) Send(_ context.Context, req comm.SendRequest) error {
	c.mu.RLock()
	cb := c.onSend
	c.mu.RUnlock()
	if cb != nil {
		cb(req)
	}
	return nil
}

func (c *Channel) Stop(_ context.Context) error {
	c.mu.Lock()
	c.running = false
	c.mu.Unlock()
	return nil
}

// SubmitInbound injects a normalized WebChat message into the core inbound handler.
func (c *Channel) SubmitInbound(ctx context.Context, msg comm.Message) error {
	c.mu.RLock()
	enabled := c.enabled
	running := c.running
	handler := c.onMessage
	c.mu.RUnlock()

	if !enabled || !running || handler == nil {
		return errors.New("webchat channel is not active")
	}
	if msg.Channel == "" {
		msg.Channel = c.Name()
	}
	go handler(ctx, msg)
	return nil
}
