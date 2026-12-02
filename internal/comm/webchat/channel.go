package webchat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"momo/internal/comm"
	"momo/internal/config"
)

var _ comm.WebInputChannel = (*Channel)(nil)

// Option customizes a WebChat Channel instance.
type Option func(*Channel)

// WithConfig binds a live config.Manager so WebChat reads live enabled state on restarts.
func WithConfig(cfgMgr *config.Manager) Option {
	return func(c *Channel) { c.cfgMgr = cfgMgr }
}

// WithContacts binds a ContactManager for resolving WebChat senders and groups in SubmitWebInput.
func WithContacts(contacts *comm.ContactManager) Option {
	return func(c *Channel) { c.contacts = contacts }
}

// WithEventPublisher binds an event publisher for channel_status and contacts_updated notifications.
func WithEventPublisher(fn func(evType string, data any)) Option {
	return func(c *Channel) { c.publishEvent = fn }
}

// Channel is a standalone built-in chat channel bridging Web Dashboard chats into momo's comm layer.
type Channel struct {
	mu           sync.RWMutex
	enabled      bool
	running      bool
	cfgMgr       *config.Manager
	contacts     *comm.ContactManager
	publishEvent func(evType string, data any)
	onMessage    comm.InboundHandler
	onSend       func(req comm.SendRequest)
}

func NewChannel(enabled bool, onSend func(req comm.SendRequest), opts ...Option) *Channel {
	c := &Channel{
		enabled: enabled,
		onSend:  onSend,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Channel) Name() string { return "webchat" }

func (c *Channel) isEnabled() bool {
	c.mu.RLock()
	cfgMgr := c.cfgMgr
	enabled := c.enabled
	c.mu.RUnlock()
	if cfgMgr != nil {
		return cfgMgr.Get().Channels.WebChat.Enabled
	}
	return enabled
}

func (c *Channel) Info() comm.ChannelInfo {
	enabled := c.isEnabled()
	c.mu.RLock()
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
		UI: comm.ChannelUISpec{
			ShowInChat:       true,
			AllowWebInput:    true,
			AllowImageUpload: true,
			AllowIdentityNew: true,
		},
	}
}

func (c *Channel) Start(_ context.Context, onMessage comm.InboundHandler) error {
	enabled := c.isEnabled()
	c.mu.Lock()
	c.onMessage = onMessage
	c.running = enabled
	pub := c.publishEvent
	c.mu.Unlock()

	if pub != nil {
		pub("channel_status", c.Info())
	}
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
	pub := c.publishEvent
	c.mu.Unlock()

	if pub != nil {
		pub("channel_status", c.Info())
	}
	return nil
}

// SubmitInbound injects a normalized WebChat message into the core inbound handler.
func (c *Channel) SubmitInbound(ctx context.Context, msg comm.Message) error {
	enabled := c.isEnabled()
	c.mu.RLock()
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

// SubmitWebInput implements comm.WebInputChannel, resolving sender/group contacts and dispatching into the inbound pipeline.
func (c *Channel) SubmitWebInput(_ context.Context, req comm.WebInputRequest) (*comm.WebInputResult, error) {
	enabled := c.isEnabled()
	c.mu.RLock()
	running := c.running
	handler := c.onMessage
	contacts := c.contacts
	pub := c.publishEvent
	c.mu.RUnlock()

	if !enabled {
		return nil, errors.New("webchat channel is disabled")
	}
	if !running || handler == nil {
		return nil, errors.New("webchat channel is not running")
	}
	if contacts == nil {
		return nil, errors.New("webchat channel contacts manager is not configured")
	}

	text := strings.TrimSpace(req.Text)
	imgURL := strings.TrimSpace(req.ImageDataURL)
	if text == "" && imgURL == "" {
		return nil, errors.New("message text or image is required")
	}

	senderAccount := strings.TrimSpace(req.SenderAccount)
	if senderAccount == "" {
		senderAccount = "user_zhangsan"
	}
	senderName := strings.TrimSpace(req.SenderName)

	person, strangerCreated, err := contacts.ResolvePerson(c.Name(), senderAccount, senderName)
	if err != nil {
		return nil, fmt.Errorf("resolve sender: %w", err)
	}

	reqConvKey := strings.TrimSpace(req.ConvKey)
	var convKey, groupID string
	groupCreated := false
	if strings.HasPrefix(reqConvKey, "group:") {
		gid := strings.TrimSpace(strings.TrimPrefix(reqConvKey, "group:"))
		if gid == "" {
			return nil, errors.New("invalid empty group conv_key")
		}
		g, created, gErr := contacts.ResolveGroup(c.Name(), gid, gid)
		if gErr != nil {
			return nil, fmt.Errorf("resolve group: %w", gErr)
		}
		groupID = g.ID
		convKey = "group:" + g.ID
		groupCreated = created
	} else {
		convKey = "dm:" + person.ID
	}

	var segs []comm.Segment
	if text != "" {
		segs = append(segs, comm.Segment{Type: comm.SegText, Text: text})
	}
	if imgURL != "" {
		segs = append(segs, comm.Segment{Type: comm.SegImage, URL: imgURL})
	}

	now := time.Now()
	msg := comm.Message{
		ID:         fmt.Sprintf("web_%d", now.UnixNano()),
		Channel:    c.Name(),
		ConvKey:    convKey,
		SenderID:   person.ID,
		SenderName: person.Name,
		GroupID:    groupID,
		Segments:   segs,
		Timestamp:  now,
		PlatformRaw: map[string]any{
			"sender_account":   senderAccount,
			"stranger_created": strangerCreated,
		},
	}

	if (strangerCreated || groupCreated) && pub != nil {
		pub("contacts_updated", map[string]any{
			"stranger_created": strangerCreated,
			"group_created":    groupCreated,
			"person":           person,
		})
	}

	if err := c.SubmitInbound(context.Background(), msg); err != nil {
		return nil, err
	}

	return &comm.WebInputResult{
		ConvKey:         convKey,
		Person:          person,
		StrangerCreated: strangerCreated,
	}, nil
}
