package comm

import (
	"context"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"
)

type InboundHandler func(ctx context.Context, msg Message)

type SendRequest struct {
	ConvKey          string
	TargetChannel    string
	TargetPersonID   string
	TargetGroupID    string
	PlatformTargetID string
	SenderName       string
	Bubble           OutgoingBubble
}

type ChannelUISpec struct {
	ShowInChat       bool   `json:"show_in_chat"`
	AllowWebInput    bool   `json:"allow_web_input"`
	AllowImageUpload bool   `json:"allow_image_upload"`
	AllowIdentityNew bool   `json:"allow_identity_new"`
	ReadOnlyHint     string `json:"read_only_hint,omitempty"`
}

type ChannelInfo struct {
	Name         string          `json:"name"`
	DisplayName  string          `json:"display_name"`
	Kind         string          `json:"kind"` // "builtin" | "official" | "external"
	Enabled      bool            `json:"enabled"`
	Status       string          `json:"status"` // "online" | "disabled" | "planned" | "error"
	Description  string          `json:"description"`
	Capabilities map[string]bool `json:"capabilities,omitempty"`
	UI           ChannelUISpec   `json:"ui"`
}

type WebInputRequest struct {
	ConvKey       string
	SenderAccount string
	SenderName    string
	Text          string
	ImageDataURL  string
}

type WebInputResult struct {
	ConvKey         string  `json:"conv_key"`
	Person          *Person `json:"person,omitempty"`
	StrangerCreated bool    `json:"stranger_created,omitempty"`
}

type Channel interface {
	Name() string
	Info() ChannelInfo
	Start(ctx context.Context, onMessage InboundHandler) error
	Send(ctx context.Context, req SendRequest) error
	Stop(ctx context.Context) error
}

// WebInputChannel is an optional interface implemented by channels that accept direct messages from the Web Dashboard.
type WebInputChannel interface {
	Channel
	SubmitWebInput(ctx context.Context, req WebInputRequest) (*WebInputResult, error)
}

// ChannelRegistry manages all registered chat channels uniformly.
type ChannelRegistry struct {
	mu       sync.RWMutex
	channels map[string]Channel
	order    []string
}

func NewChannelRegistry() *ChannelRegistry {
	return &ChannelRegistry{
		channels: make(map[string]Channel),
	}
}

func (r *ChannelRegistry) Register(ch Channel) {
	if ch == nil {
		return
	}
	name := ch.Name()
	r.mu.Lock()
	if _, exists := r.channels[name]; !exists {
		r.order = append(r.order, name)
	}
	r.channels[name] = ch
	r.mu.Unlock()
}

func (r *ChannelRegistry) Get(name string) (Channel, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ch, ok := r.channels[name]
	if ok {
		return ch, true
	}
	// Backwards-compatible alias: "webui" -> "webchat"
	if name == "webui" {
		ch, ok = r.channels["webchat"]
		return ch, ok
	}
	return nil, false
}

// GetWebInput returns the channel as a WebInputChannel only if it exists, implements WebInputChannel,
// and declares UI.AllowWebInput == true.
func (r *ChannelRegistry) GetWebInput(name string) (WebInputChannel, bool) {
	ch, ok := r.Get(name)
	if !ok || ch == nil {
		return nil, false
	}
	wc, ok := ch.(WebInputChannel)
	if !ok {
		return nil, false
	}
	if !ch.Info().UI.AllowWebInput {
		return nil, false
	}
	return wc, true
}

// RestartChannel stops a registered channel with a short timeout and restarts it if it is still enabled.
func (r *ChannelRegistry) RestartChannel(ctx context.Context, name string, onMessage InboundHandler) error {
	ch, ok := r.Get(name)
	if !ok || ch == nil {
		return fmt.Errorf("channel %q not found", name)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ch.Stop(stopCtx); err != nil {
		log.Printf("[comm] stop channel %q during restart error: %v", ch.Name(), err)
	}

	info := ch.Info()
	if !info.Enabled {
		log.Printf("[comm] channel %q is disabled, keeping stopped", info.Name)
		return nil
	}

	if err := ch.Start(ctx, onMessage); err != nil {
		return fmt.Errorf("restart channel %s: %w", info.Name, err)
	}
	log.Printf("[comm] channel %q restarted (%s)", info.Name, info.DisplayName)
	return nil
}

func (r *ChannelRegistry) ListInfo() []ChannelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ChannelInfo, 0, len(r.channels))
	for _, name := range r.order {
		if ch, ok := r.channels[name]; ok {
			out = append(out, ch.Info())
		}
	}
	if len(out) == 0 && len(r.channels) > 0 {
		for _, ch := range r.channels {
			out = append(out, ch.Info())
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	}
	return out
}

func (r *ChannelRegistry) StartAll(ctx context.Context, onMessage InboundHandler) error {
	r.mu.RLock()
	list := make([]Channel, 0, len(r.order))
	for _, name := range r.order {
		list = append(list, r.channels[name])
	}
	r.mu.RUnlock()

	for _, ch := range list {
		info := ch.Info()
		if !info.Enabled {
			log.Printf("[comm] channel %q is disabled, skipping start", info.Name)
			continue
		}
		if err := ch.Start(ctx, onMessage); err != nil {
			return fmt.Errorf("start channel %s: %w", info.Name, err)
		}
		log.Printf("[comm] channel %q started (%s)", info.Name, info.DisplayName)
	}
	return nil
}

func (r *ChannelRegistry) StopAll(ctx context.Context) {
	r.mu.RLock()
	list := make([]Channel, 0, len(r.order))
	for _, name := range r.order {
		list = append(list, r.channels[name])
	}
	r.mu.RUnlock()

	for _, ch := range list {
		if err := ch.Stop(ctx); err != nil {
			log.Printf("[comm] stop channel %q error: %v", ch.Name(), err)
		}
	}
}
