package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"momo/internal/comm"
	"momo/internal/config"
)

const (
	dedupTTL        = 5 * time.Minute
	passiveReplyTTL = 55 * time.Minute // Official passive msg_id window is 60 min; keep 5 min safety buffer
	refIdxTTL       = 24 * time.Hour
	maxRefIdxItems  = 2000
)

var (
	qqAttachmentTagRe = regexp.MustCompile(`(?i)<attachmentType=.*?>`)
	qqFaceTagRe       = regexp.MustCompile(`(?i)<faceType=.*?>`)
	qqMentionTokenRe  = regexp.MustCompile(`<@!?([0-9A-Za-z_-]+)>`)
)

type replyContext struct {
	msgID      string
	receivedAt time.Time
	nextSeq    int
}

type refIdxEntry struct {
	refIdx   string
	storedAt time.Time
}

// Option customizes a QQ Channel instance.
type Option func(*Channel)

func WithContacts(contacts *comm.ContactManager) Option {
	return func(c *Channel) { c.contacts = contacts }
}

func WithEventPublisher(fn func(evType string, data any)) Option {
	return func(c *Channel) { c.publishEvent = fn }
}

func WithHTTPClient(hc *http.Client) Option {
	return func(c *Channel) { c.httpClient = hc }
}

func WithWSDialer(d *websocket.Dialer) Option {
	return func(c *Channel) { c.wsDialer = d }
}

// Channel implements comm.Channel for QQ Official Bot API v2
// (C2C private chat + Group full-receive & proactive messaging; no Guild/Channel).
type Channel struct {
	cfgMgr       *config.Manager
	contacts     *comm.ContactManager
	publishEvent func(evType string, data any)
	httpClient   *http.Client
	wsDialer     *websocket.Dialer

	mu           sync.RWMutex
	api          *APIClient
	onMessage    comm.InboundHandler
	status       string
	lastErr      string
	botUser      *BotUser
	selfOpenIDs  map[string]struct{} // bot's own IDs & per-group member_openids learned from is_you
	runCtx       context.Context
	cancel       context.CancelFunc
	webhookSrv   *http.Server

	dedupMu  sync.Mutex
	seenMsgs map[string]time.Time

	replyMu      sync.Mutex
	replyCtxByID map[string]*replyContext

	refMu     sync.Mutex
	refIdxMap map[string]refIdxEntry

	wg sync.WaitGroup
}

func NewChannel(cfgMgr *config.Manager, opts ...Option) *Channel {
	c := &Channel{
		cfgMgr:       cfgMgr,
		status:       "stopped",
		selfOpenIDs:  make(map[string]struct{}),
		seenMsgs:     make(map[string]time.Time),
		replyCtxByID: make(map[string]*replyContext),
		refIdxMap:    make(map[string]refIdxEntry),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Channel) Name() string { return "qq" }

func (c *Channel) effectiveMode() string {
	mode := strings.ToLower(strings.TrimSpace(c.cfgMgr.Get().Channels.QQ.Mode))
	switch mode {
	case "webhook":
		return "webhook"
	default:
		return "websocket"
	}
}

func (c *Channel) effectiveSendMode() string {
	mode := strings.ToLower(strings.TrimSpace(c.cfgMgr.Get().Channels.QQ.SendMode))
	switch mode {
	case "passive_first":
		return "passive_first"
	default:
		return "proactive"
	}
}

func (c *Channel) effectivePassiveFallback() bool {
	fb := c.cfgMgr.Get().Channels.QQ.PassiveFallback
	if fb == nil {
		return true
	}
	return *fb
}

func (c *Channel) effectiveIntents() int {
	if intents := c.cfgMgr.Get().Channels.QQ.Intents; intents > 0 {
		return intents
	}
	return IntentGroupAndC2CEvent
}

func (c *Channel) effectiveAPIBaseURL() string {
	cfg := c.cfgMgr.Get().Channels.QQ
	if base := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/"); base != "" {
		return base
	}
	if cfg.Sandbox {
		return DefaultSandboxBaseURL
	}
	return DefaultAPIBaseURL
}

func (c *Channel) effectiveTokenURL() string {
	if u := strings.TrimSpace(c.cfgMgr.Get().Channels.QQ.TokenURL); u != "" {
		return u
	}
	return DefaultTokenURL
}

func (c *Channel) mediaCacheDir() string {
	if c.contacts != nil && strings.TrimSpace(c.contacts.DataDir()) != "" {
		return filepath.Join(c.contacts.DataDir(), "cache", "qq_media")
	}
	if dataDir := strings.TrimSpace(c.cfgMgr.Get().Agent.DataDir); dataDir != "" {
		return filepath.Join(dataDir, "cache", "qq_media")
	}
	return ""
}

func (c *Channel) Info() comm.ChannelInfo {
	cfg := c.cfgMgr.Get().Channels.QQ
	mode := c.effectiveMode()
	sendMode := c.effectiveSendMode()

	c.mu.RLock()
	st := c.status
	lastErr := c.lastErr
	bot := c.botUser
	c.mu.RUnlock()

	status := "disabled"
	modeLabel := "WebSocket 长连接"
	if mode == "webhook" {
		modeLabel = "Webhook 回调"
	}
	sendLabel := "默认主动发消息"
	if sendMode == "passive_first" {
		sendLabel = "优先被动回复"
	}

	desc := fmt.Sprintf("QQ 官方机器人渠道（仅私聊与群聊全量接收，不做频道 · %s · %s）。", modeLabel, sendLabel)
	if cfg.Enabled {
		if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
			status = "unconfigured"
			desc = "已启用但缺少 QQ_APP_ID / QQ_CLIENT_SECRET 凭证，请在 config.yaml 或环境变量中配置。"
		} else {
			status = st
			if bot != nil && bot.Username != "" {
				desc = fmt.Sprintf("QQ 官方机器人 [%s]（仅私聊与群聊全量接收 · %s · %s）。", bot.Username, modeLabel, sendLabel)
			}
			if status == "error" && lastErr != "" {
				desc = fmt.Sprintf("QQ 官方机器人连接异常：%s", lastErr)
			}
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
			"group_all": true,
			"images":    true,
			"proactive": true,
		},
		UI: comm.ChannelUISpec{
			ShowInChat:       true,
			AllowWebInput:    false,
			AllowImageUpload: false,
			AllowIdentityNew: false,
			ReadOnlyHint:     "QQ 渠道为只读旁观模式，不支持从网页发消息，请在 QQ 客户端内与机器人互动。",
		},
	}
}

func (c *Channel) Start(ctx context.Context, onMessage comm.InboundHandler) error {
	cfg := c.cfgMgr.Get().Channels.QQ
	if !cfg.Enabled {
		c.resetStatus("disabled", "")
		return nil
	}
	if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
		c.resetStatus("unconfigured", "missing app_id or client_secret")
		log.Printf("[qq] channel enabled but missing app_id/client_secret, staying unconfigured")
		return nil
	}

	runCtx, cancel := context.WithCancel(ctx)
	tokens := NewTokenManager(cfg.AppID, cfg.ClientSecret, c.effectiveTokenURL(), c.httpClient)
	api := NewAPIClient(c.effectiveAPIBaseURL(), tokens, c.httpClient)

	c.mu.Lock()
	c.api = api
	c.onMessage = onMessage
	c.runCtx = runCtx
	c.cancel = cancel
	c.lastErr = ""
	c.mu.Unlock()

	switch c.effectiveMode() {
	case "webhook":
		return c.startWebhookServer(runCtx)
	default:
		c.resetStatus("connecting", "")
		c.wg.Add(1)
		go c.runWebSocketLoop(runCtx)
		return nil
	}
}

func (c *Channel) Stop(ctx context.Context) error {
	c.mu.Lock()
	cancel := c.cancel
	srv := c.webhookSrv
	c.cancel = nil
	c.webhookSrv = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if srv != nil {
		_ = srv.Shutdown(ctx)
	}

	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}

	nextStatus := "stopped"
	if !c.cfgMgr.Get().Channels.QQ.Enabled {
		nextStatus = "disabled"
	}
	c.mu.Lock()
	c.api = nil
	c.botUser = nil
	c.runCtx = nil
	c.status = nextStatus
	c.lastErr = ""
	pub := c.publishEvent
	c.mu.Unlock()

	if pub != nil {
		pub("channel_status", c.Info())
	}
	return nil
}

// Send dispatches an OutgoingBubble to QQ C2C (private) or Group chat.
// By default (send_mode="proactive"), messages are sent proactively without msg_id.
func (c *Channel) Send(ctx context.Context, req comm.SendRequest) error {
	api := c.getAPI()
	if api == nil {
		cfg := c.cfgMgr.Get().Channels.QQ
		if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
			return errors.New("qq channel is not started or missing credentials")
		}
		tokens := NewTokenManager(cfg.AppID, cfg.ClientSecret, c.effectiveTokenURL(), c.httpClient)
		api = NewAPIClient(c.effectiveAPIBaseURL(), tokens, c.httpClient)
		c.mu.Lock()
		if c.api == nil {
			c.api = api
		} else {
			api = c.api
		}
		c.mu.Unlock()
	}

	isGroup, targetOpenID, err := c.resolveSendTarget(req)
	if err != nil {
		return err
	}

	text, mediaSegs, replyTargetID := extractOutboundParts(req.Bubble)
	if text == "" && len(mediaSegs) == 0 {
		return nil
	}

	var msgRef *MessageReference
	if replyTargetID != "" {
		if refIdx := c.lookupRefIdx(replyTargetID); refIdx != "" {
			msgRef = &MessageReference{MessageID: refIdx}
		} else if strings.HasPrefix(replyTargetID, "REFIDX_") {
			msgRef = &MessageReference{MessageID: replyTargetID}
		}
	}

	if text != "" {
		if err := c.sendPayload(ctx, api, isGroup, targetOpenID, SendMessageRequest{
			MsgType:          MsgTypeText,
			Content:          text,
			MessageReference: msgRef,
		}); err != nil {
			return err
		}
		msgRef = nil // Attach quote reference only to the first outbound part
	}

	for _, seg := range mediaSegs {
		fileInfo, err := api.UploadMediaSegment(ctx, isGroup, targetOpenID, seg)
		if err != nil {
			return fmt.Errorf("upload qq media (%s): %w", seg.Type, err)
		}
		if strings.TrimSpace(fileInfo) == "" {
			return fmt.Errorf("qq upload returned empty file_info for %s", seg.Type)
		}
		// Official QQ API v2 quirk: msg_type=7 requires non-empty content (e.g. single space " ").
		if err := c.sendPayload(ctx, api, isGroup, targetOpenID, SendMessageRequest{
			MsgType:          MsgTypeMedia,
			Content:          " ",
			Media:            &MediaPayload{FileInfo: fileInfo},
			MessageReference: msgRef,
		}); err != nil {
			return err
		}
		msgRef = nil
	}

	return nil
}

func (c *Channel) resolveSendTarget(req comm.SendRequest) (bool, string, error) {
	isGroup := strings.TrimSpace(req.TargetGroupID) != "" || strings.HasPrefix(strings.TrimSpace(req.ConvKey), "group:")
	targetOpenID := strings.TrimSpace(req.PlatformTargetID)

	if targetOpenID == "" && c.contacts != nil {
		if isGroup {
			gid := strings.TrimSpace(req.TargetGroupID)
			if gid == "" {
				gid = strings.TrimPrefix(strings.TrimSpace(req.ConvKey), "group:")
			}
			if gid != "" {
				if g, err := c.contacts.GetGroup(gid); err == nil {
					targetOpenID = strings.TrimSpace(g.PrimaryAccount("qq"))
				}
			}
		} else {
			pid := strings.TrimSpace(req.TargetPersonID)
			if pid == "" {
				pid = strings.TrimPrefix(strings.TrimSpace(req.ConvKey), "dm:")
			}
			if pid != "" {
				if p, err := c.contacts.GetPerson(pid); err == nil {
					targetOpenID = strings.TrimSpace(p.PrimaryAccount("qq"))
				}
			}
		}
	}

	if targetOpenID == "" {
		kind := "c2c user"
		if isGroup {
			kind = "group"
		}
		return isGroup, "", fmt.Errorf("qq %s openid not configured in contacts for conv %q", kind, req.ConvKey)
	}
	return isGroup, targetOpenID, nil
}

func (c *Channel) sendPayload(ctx context.Context, api *APIClient, isGroup bool, targetOpenID string, payload SendMessageRequest) error {
	scene := "c2c"
	if isGroup {
		scene = "group"
	}

	doSend := func(p SendMessageRequest, modeLabel string) error {
		var resp *SendMessageResponse
		var err error
		if isGroup {
			resp, err = api.SendGroupMessage(ctx, targetOpenID, p)
		} else {
			resp, err = api.SendC2CMessage(ctx, targetOpenID, p)
		}
		if err != nil {
			return err
		}
		if resp != nil {
			c.storeSendRefIdx(resp)
			log.Printf("[qq] sent %s message (target=%s mode=%s msg_type=%d id=%s)", scene, targetOpenID, modeLabel, p.MsgType, resp.ID)
		}
		return nil
	}

	targetKey := replyTargetKey(isGroup, targetOpenID)
	sendMode := c.effectiveSendMode()

	if sendMode == "passive_first" {
		if msgID, seq, ok := c.nextPassiveReply(targetKey); ok {
			p := payload
			p.MsgID = msgID
			p.MsgSeq = seq
			err := doSend(p, "passive")
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return err
			}
			log.Printf("[qq] passive reply failed (%v), falling back to proactive send for %s", err, targetKey)
		}
		payload.MsgID = ""
		payload.MsgSeq = 0
		return doSend(payload, "proactive")
	}

	// Default mode: "proactive" (主动发消息, no msg_id)
	payload.MsgID = ""
	payload.MsgSeq = 0
	err := doSend(payload, "proactive")
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || !c.effectivePassiveFallback() {
		return err
	}

	if msgID, seq, ok := c.nextPassiveReply(targetKey); ok {
		log.Printf("[qq] proactive send failed (%v), retrying with passive fallback msg_id for %s", err, targetKey)
		fallback := payload
		fallback.MsgID = msgID
		fallback.MsgSeq = seq
		if fbErr := doSend(fallback, "passive_fallback"); fbErr == nil {
			return nil
		}
	}
	return err
}

// Inbound event handling (C2C + Group only; Guild/Channel events are intentionally ignored)

func (c *Channel) handleDispatchEvent(ctx context.Context, payload Payload) {
	switch payload.T {
	case EventC2CMessageCreate:
		c.handleC2CMessage(ctx, payload)
	case EventGroupMessageCreate, EventGroupAtMessageCreate:
		c.handleGroupMessage(ctx, payload)
	case EventFriendAdd:
		c.handleFriendAdd(ctx, payload)
	case EventFriendDel:
		var ev FriendEvent
		if err := json.Unmarshal(payload.D, &ev); err == nil {
			log.Printf("[qq] friend removed bot: openid=%s", ev.OpenID)
		}
	case EventGroupAddRobot:
		c.handleGroupAddRobot(ctx, payload)
	case EventGroupDelRobot:
		var ev GroupRobotEvent
		if err := json.Unmarshal(payload.D, &ev); err == nil {
			log.Printf("[qq] bot removed from group: group_openid=%s dismiss=%v", ev.GroupOpenID, ev.Dismiss)
		}
	default:
		// Ignore Guild/Channel events (AT_MESSAGE_CREATE, MESSAGE_CREATE, DIRECT_MESSAGE_CREATE, etc.) and other non-C2C/Group events.
	}
}

func (c *Channel) handleC2CMessage(ctx context.Context, payload Payload) {
	var ev C2CMessageEvent
	if err := json.Unmarshal(payload.D, &ev); err != nil {
		log.Printf("[qq] decode C2C_MESSAGE_CREATE error: %v", err)
		return
	}
	// Only skip self-echo; do NOT drop messages from other bots (ev.Author.Bot == true).
	if c.isSelfAuthor(ev.Author) {
		return
	}
	dedupKey := firstNonEmpty(ev.ID, payload.ID)
	if !c.markEventSeen(dedupKey) {
		return
	}

	userOpenID := firstNonEmpty(ev.Author.UserOpenID, ev.Author.OpenID, ev.Author.ID)
	if userOpenID == "" {
		log.Printf("[qq] ignoring C2C_MESSAGE_CREATE with empty user_openid (id=%s)", ev.ID)
		return
	}

	c.recordReplyContext(replyTargetKey(false, userOpenID), ev.ID)
	if idx := ev.MessageScene.ExtValue("msg_idx"); idx != "" {
		c.storeRefIdx(ev.ID, idx)
	}

	displayName := firstNonEmpty(ev.Author.Nickname, ev.Author.Nick, ev.Author.Username)
	if displayName == "" {
		if api := c.getAPI(); api != nil {
			infoCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if ui, err := api.GetUserInfo(infoCtx, userOpenID); err == nil && strings.TrimSpace(ui.Username) != "" {
				displayName = strings.TrimSpace(ui.Username)
			}
			cancel()
		}
	}

	senderID := userOpenID
	senderName := displayName
	strangerCreated := false
	if c.contacts != nil {
		person, created, err := c.resolvePerson(userOpenID, ev.Author.UnionOpenID, displayName)
		if err != nil {
			log.Printf("[qq] resolve c2c person error: %v", err)
		} else if person != nil {
			senderID = person.ID
			senderName = person.Name
			strangerCreated = created
			if created && c.publishEvent != nil {
				c.publishEvent("contacts_updated", map[string]any{
					"stranger_created": true,
					"person":           person,
				})
			}
		}
	}
	if senderName == "" {
		senderName = senderID
	}

	segs := c.buildInboundSegments(ctx, ev.Content, ev.Attachments, nil, ev.ArkData, ev.MsgElements)
	if len(segs) == 0 {
		return
	}

	raw := map[string]any{
		"event_type":       payload.T,
		"qq_msg_id":        ev.ID,
		"user_openid":      userOpenID,
		"author_bot":       ev.Author.Bot,
		"stranger_created": strangerCreated,
	}
	if ev.Author.UnionOpenID != "" {
		raw["union_openid"] = ev.Author.UnionOpenID
	}
	if idx := ev.MessageScene.ExtValue("msg_idx"); idx != "" {
		raw["msg_idx"] = idx
	}
	if refIdx := ev.MessageScene.ExtValue("ref_msg_idx"); refIdx != "" {
		raw["ref_msg_idx"] = refIdx
	}

	msg := comm.Message{
		ID:          ev.ID,
		Channel:     c.Name(),
		ConvKey:     "dm:" + senderID,
		SenderID:    senderID,
		SenderName:  senderName,
		Segments:    segs,
		Timestamp:   parseQQTimestamp(ev.Timestamp),
		PlatformRaw: raw,
	}

	log.Printf("[qq] inbound %s id=%s conv=%s sender=%s bot=%v text=%q", payload.T, ev.ID, msg.ConvKey, senderName, ev.Author.Bot, msg.TextSummary())
	c.emitInbound(ctx, msg)
}

func (c *Channel) handleGroupMessage(ctx context.Context, payload Payload) {
	var ev GroupMessageEvent
	if err := json.Unmarshal(payload.D, &ev); err != nil {
		log.Printf("[qq] decode %s error: %v", payload.T, err)
		return
	}

	// Learn our bot's per-group member_openid whenever mentions marks is_you=true.
	for _, m := range ev.Mentions {
		if m.IsYou {
			c.recordSelfOpenID(m.MemberOpenID)
			c.recordSelfOpenID(m.ID)
		}
	}

	// Only skip self-echo; allow messages from ALL other bots (ev.Author.Bot == true)!
	if c.isSelfAuthor(ev.Author) {
		return
	}

	dedupKey := firstNonEmpty(ev.ID, payload.ID)
	if !c.markEventSeen(dedupKey) {
		return
	}

	groupOpenID := firstNonEmpty(ev.GroupOpenID, ev.GroupID)
	memberOpenID := firstNonEmpty(ev.Author.MemberOpenID, ev.Author.OpenID, ev.Author.ID, ev.Author.UserOpenID)
	if groupOpenID == "" || memberOpenID == "" {
		log.Printf("[qq] ignoring %s with missing group_openid/member_openid (id=%s)", payload.T, ev.ID)
		return
	}

	c.recordReplyContext(replyTargetKey(true, groupOpenID), ev.ID)
	if idx := ev.MessageScene.ExtValue("msg_idx"); idx != "" {
		c.storeRefIdx(ev.ID, idx)
	}

	memberName := firstNonEmpty(ev.Author.MemberNickname, ev.Author.Nickname, ev.Author.Nick, ev.Author.Username)
	senderID := memberOpenID
	senderName := memberName
	groupID := groupOpenID
	strangerCreated := false
	groupCreated := false

	if c.contacts != nil {
		if person, created, err := c.resolvePerson(memberOpenID, ev.Author.UnionOpenID, memberName); err == nil && person != nil {
			senderID = person.ID
			senderName = person.Name
			strangerCreated = created
		} else if err != nil {
			log.Printf("[qq] resolve group member error: %v", err)
		}

		groupNameHint := strings.TrimSpace(ev.GroupName)
		if groupNameHint == "" && !c.hasGroupByOpenID(groupOpenID) {
			if api := c.getAPI(); api != nil {
				infoCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				if gi, err := api.GetGroupInfo(infoCtx, groupOpenID); err == nil && strings.TrimSpace(gi.GroupName) != "" {
					groupNameHint = strings.TrimSpace(gi.GroupName)
				}
				cancel()
			}
		}
		if g, created, err := c.contacts.ResolveGroup("qq", groupOpenID, groupNameHint); err == nil && g != nil {
			groupID = g.ID
			groupCreated = created
		} else if err != nil {
			log.Printf("[qq] resolve group error: %v", err)
		}

		if (strangerCreated || groupCreated) && c.publishEvent != nil {
			c.publishEvent("contacts_updated", map[string]any{
				"stranger_created": strangerCreated,
				"group_created":    groupCreated,
			})
		}
	}
	if senderName == "" {
		senderName = senderID
	}

	segs := c.buildInboundSegments(ctx, ev.Content, ev.Attachments, ev.Mentions, ev.ArkData, ev.MsgElements)
	if len(segs) == 0 {
		return
	}

	mentionedBot := payload.T == EventGroupAtMessageCreate
	for _, m := range ev.Mentions {
		if m.IsYou || c.isSelfID(firstNonEmpty(m.MemberOpenID, m.ID)) {
			mentionedBot = true
			break
		}
	}

	raw := map[string]any{
		"event_type":       payload.T,
		"qq_msg_id":        ev.ID,
		"group_openid":     groupOpenID,
		"member_openid":    memberOpenID,
		"author_bot":       ev.Author.Bot,
		"mentioned_bot":    mentionedBot,
		"stranger_created": strangerCreated,
		"group_created":    groupCreated,
	}
	if ev.Author.MemberRole != "" {
		raw["member_role"] = ev.Author.MemberRole
	}
	if ev.Author.UnionOpenID != "" {
		raw["union_openid"] = ev.Author.UnionOpenID
	}
	if idx := ev.MessageScene.ExtValue("msg_idx"); idx != "" {
		raw["msg_idx"] = idx
	}
	if refIdx := ev.MessageScene.ExtValue("ref_msg_idx"); refIdx != "" {
		raw["ref_msg_idx"] = refIdx
	}

	msg := comm.Message{
		ID:          ev.ID,
		Channel:     c.Name(),
		ConvKey:     "group:" + groupID,
		SenderID:    senderID,
		SenderName:  senderName,
		GroupID:     groupID,
		Segments:    segs,
		Timestamp:   parseQQTimestamp(ev.Timestamp),
		PlatformRaw: raw,
	}

	log.Printf("[qq] inbound %s id=%s conv=%s sender=%s bot=%v mentioned=%v text=%q", payload.T, ev.ID, msg.ConvKey, senderName, ev.Author.Bot, mentionedBot, msg.TextSummary())
	c.emitInbound(ctx, msg)
}

func (c *Channel) handleFriendAdd(ctx context.Context, payload Payload) {
	var ev FriendEvent
	if err := json.Unmarshal(payload.D, &ev); err != nil || ev.OpenID == "" {
		return
	}
	log.Printf("[qq] friend added bot: openid=%s scene=%d", ev.OpenID, ev.Scene)
	if c.contacts == nil {
		return
	}
	nameHint := ""
	if api := c.getAPI(); api != nil {
		infoCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if ui, err := api.GetUserInfo(infoCtx, ev.OpenID); err == nil {
			nameHint = strings.TrimSpace(ui.Username)
		}
		cancel()
	}
	if person, created, err := c.contacts.ResolvePerson("qq", ev.OpenID, nameHint); err == nil && created && c.publishEvent != nil {
		c.publishEvent("contacts_updated", map[string]any{"stranger_created": true, "person": person})
	}
}

func (c *Channel) handleGroupAddRobot(ctx context.Context, payload Payload) {
	var ev GroupRobotEvent
	if err := json.Unmarshal(payload.D, &ev); err != nil || ev.GroupOpenID == "" {
		return
	}
	log.Printf("[qq] bot added to group: group_openid=%s op_member=%s", ev.GroupOpenID, ev.OpMemberOpenID)
	if c.contacts == nil {
		return
	}
	nameHint := ""
	if api := c.getAPI(); api != nil {
		infoCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if gi, err := api.GetGroupInfo(infoCtx, ev.GroupOpenID); err == nil {
			nameHint = strings.TrimSpace(gi.GroupName)
		}
		cancel()
	}
	if _, created, err := c.contacts.ResolveGroup("qq", ev.GroupOpenID, nameHint); err == nil && created && c.publishEvent != nil {
		c.publishEvent("contacts_updated", map[string]any{"group_created": true})
	}
}

// Helper methods

func (c *Channel) recordSelfOpenID(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	c.mu.Lock()
	c.selfOpenIDs[id] = struct{}{}
	c.mu.Unlock()
}

func (c *Channel) isSelfID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.botUser != nil && c.botUser.ID != "" && c.botUser.ID == id {
		return true
	}
	_, ok := c.selfOpenIDs[id]
	return ok
}

func (c *Channel) isSelfAuthor(a Author) bool {
	return c.isSelfID(a.ID) || c.isSelfID(a.MemberOpenID) || c.isSelfID(a.UserOpenID) || c.isSelfID(a.OpenID)
}

func (c *Channel) botDisplayName() string {
	c.mu.RLock()
	bot := c.botUser
	c.mu.RUnlock()
	if bot != nil && strings.TrimSpace(bot.Username) != "" {
		return strings.TrimSpace(bot.Username)
	}
	return strings.TrimSpace(c.cfgMgr.Get().Agent.Name)
}

func (c *Channel) resolvePerson(openID, unionOpenID, nameHint string) (*comm.Person, bool, error) {
	if unionOpenID != "" && unionOpenID != openID {
		if people, err := c.contacts.ListPeople(); err == nil {
			for _, p := range people {
				if p.MatchAccount("qq", unionOpenID) || p.MatchAccount("qq_union", unionOpenID) {
					return p, false, nil
				}
			}
		}
	}
	return c.contacts.ResolvePerson("qq", openID, nameHint)
}

func (c *Channel) hasGroupByOpenID(groupOpenID string) bool {
	if c.contacts == nil {
		return false
	}
	groups, err := c.contacts.ListGroups()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if g.MatchAccount("qq", groupOpenID) {
			return true
		}
	}
	return false
}

func (c *Channel) emitInbound(ctx context.Context, msg comm.Message) {
	c.mu.RLock()
	handler := c.onMessage
	c.mu.RUnlock()
	if handler != nil {
		handler(ctx, msg)
	}
}

func (c *Channel) getAPI() *APIClient {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.api
}

func (c *Channel) dispatchContext() context.Context {
	c.mu.RLock()
	ctx := c.runCtx
	c.mu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (c *Channel) setStatus(status, errMsg string) {
	c.mu.Lock()
	changed := c.status != status || c.lastErr != errMsg
	c.status = status
	c.lastErr = errMsg
	pub := c.publishEvent
	c.mu.Unlock()
	if changed && pub != nil {
		pub("channel_status", c.Info())
	}
}

func (c *Channel) resetStatus(status, errMsg string) {
	c.mu.Lock()
	c.status = status
	c.lastErr = errMsg
	pub := c.publishEvent
	c.mu.Unlock()
	if pub != nil {
		pub("channel_status", c.Info())
	}
}

func (c *Channel) setBotUser(u BotUser) {
	c.mu.Lock()
	cp := u
	c.botUser = &cp
	if strings.TrimSpace(u.ID) != "" {
		c.selfOpenIDs[strings.TrimSpace(u.ID)] = struct{}{}
	}
	c.mu.Unlock()
}

func (c *Channel) markEventSeen(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return true
	}
	now := time.Now()
	c.dedupMu.Lock()
	defer c.dedupMu.Unlock()

	if exp, exists := c.seenMsgs[key]; exists && now.Before(exp) {
		return false
	}
	if len(c.seenMsgs) > 1000 {
		for k, exp := range c.seenMsgs {
			if now.After(exp) {
				delete(c.seenMsgs, k)
			}
		}
	}
	c.seenMsgs[key] = now.Add(dedupTTL)
	return true
}

func replyTargetKey(isGroup bool, openID string) string {
	if isGroup {
		return "group:" + openID
	}
	return "c2c:" + openID
}

func (c *Channel) recordReplyContext(targetKey, msgID string) {
	if targetKey == "" || strings.TrimSpace(msgID) == "" {
		return
	}
	c.replyMu.Lock()
	c.replyCtxByID[targetKey] = &replyContext{
		msgID:      msgID,
		receivedAt: time.Now(),
		nextSeq:    1,
	}
	c.replyMu.Unlock()
}

func (c *Channel) nextPassiveReply(targetKey string) (string, int, bool) {
	c.replyMu.Lock()
	defer c.replyMu.Unlock()

	rc, ok := c.replyCtxByID[targetKey]
	if !ok || rc.msgID == "" {
		return "", 0, false
	}
	if time.Since(rc.receivedAt) > passiveReplyTTL {
		delete(c.replyCtxByID, targetKey)
		return "", 0, false
	}
	seq := rc.nextSeq
	rc.nextSeq++
	return rc.msgID, seq, true
}

func (c *Channel) storeRefIdx(msgID, refIdx string) {
	msgID = strings.TrimSpace(msgID)
	refIdx = strings.TrimSpace(refIdx)
	if msgID == "" || refIdx == "" {
		return
	}
	now := time.Now()
	c.refMu.Lock()
	defer c.refMu.Unlock()

	if len(c.refIdxMap) >= maxRefIdxItems {
		for k, v := range c.refIdxMap {
			if now.Sub(v.storedAt) >= refIdxTTL {
				delete(c.refIdxMap, k)
			}
		}
	}
	c.refIdxMap[msgID] = refIdxEntry{refIdx: refIdx, storedAt: now}
}

func (c *Channel) storeSendRefIdx(resp *SendMessageResponse) {
	if resp == nil || resp.ID == "" || resp.ExtInfo == nil {
		return
	}
	if refIdx, ok := resp.ExtInfo["ref_idx"].(string); ok && strings.TrimSpace(refIdx) != "" {
		c.storeRefIdx(resp.ID, refIdx)
	}
}

func (c *Channel) lookupRefIdx(msgID string) string {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return ""
	}
	c.refMu.Lock()
	defer c.refMu.Unlock()

	entry, ok := c.refIdxMap[msgID]
	if !ok {
		return ""
	}
	if time.Since(entry.storedAt) >= refIdxTTL {
		delete(c.refIdxMap, msgID)
		return ""
	}
	return entry.refIdx
}

// Inbound message decoding (modeled after QQ API v2 & MaiBot-QQ-Adapter codec)

func extractRawContent(content string, elements []MsgElement) string {
	if trimmed := strings.TrimSpace(content); trimmed != "" {
		return trimmed
	}
	var parts []string
	for _, el := range elements {
		if el.MessageType == 103 {
			// Skip quoted message elements here; handled separately as SegReply.
			continue
		}
		if s := strings.TrimSpace(el.Content); s != "" {
			parts = append(parts, s)
		}
		if len(el.Text) > 0 {
			var strVal string
			if err := json.Unmarshal(el.Text, &strVal); err == nil && strings.TrimSpace(strVal) != "" {
				parts = append(parts, strings.TrimSpace(strVal))
			} else {
				var obj struct {
					Content string `json:"content"`
				}
				if err := json.Unmarshal(el.Text, &obj); err == nil && strings.TrimSpace(obj.Content) != "" {
					parts = append(parts, strings.TrimSpace(obj.Content))
				}
			}
		}
		if el.TextElement != nil && strings.TrimSpace(el.TextElement.Content) != "" {
			parts = append(parts, strings.TrimSpace(el.TextElement.Content))
		}
	}
	return strings.TrimSpace(strings.Join(parts, ""))
}

func normalizeQQContent(raw string) string {
	s := qqAttachmentTagRe.ReplaceAllString(raw, "")
	s = qqFaceTagRe.ReplaceAllString(s, "[表情]")
	return strings.TrimSpace(s)
}

func (c *Channel) buildInboundSegments(
	ctx context.Context,
	rawContent string,
	attachments []Attachment,
	mentions []GroupMentionUser,
	ark *ARKData,
	elements []MsgElement,
) []comm.Segment {
	var segs []comm.Segment

	// 1. Quoted / referenced messages in msg_elements (message_type == 103)
	for _, el := range elements {
		if el.MessageType == 103 {
			quoted := strings.TrimSpace(el.Content)
			if quoted == "" && el.ArkData != nil {
				quoted = strings.TrimSpace(el.ArkData.Prompt)
			}
			if quoted != "" {
				meta := map[string]any{}
				if el.MsgIdx != "" {
					meta["msg_idx"] = el.MsgIdx
				}
				if el.Author != nil {
					if name := firstNonEmpty(el.Author.MemberNickname, el.Author.Nickname, el.Author.Username); name != "" {
						meta["author"] = name
					}
				}
				segs = append(segs, comm.Segment{
					Type: comm.SegReply,
					Text: quoted,
					Meta: meta,
				})
			}
		}
	}

	// 2. Pre-process attachments to know whether this message carries an emoji/sticker
	hasInlineFaceTag := qqFaceTagRe.MatchString(rawContent)
	contentHint := strings.TrimSpace(rawContent)
	hasEmojiAttachment := false
	for _, att := range attachments {
		attType := strings.ToLower(strings.TrimSpace(att.Type))
		if att.IsEmoji || attType == "emoji" || attType == "face" || attType == "sticker" ||
			(len(attachments) == 1 && (hasInlineFaceTag || contentHint == "[表情]" || contentHint == "[动画表情]")) {
			hasEmojiAttachment = true
			break
		}
	}

	// 3. Build mention lookup table (id/openid -> GroupMentionUser)
	mentionByID := make(map[string]GroupMentionUser, len(mentions))
	for _, m := range mentions {
		for _, id := range []string{m.MemberOpenID, m.ID, m.OpenID, m.UserOpenID} {
			if id = strings.TrimSpace(id); id != "" {
				mentionByID[id] = m
			}
		}
	}

	// 4. Extract & rewrite text content, replacing <@OPENID> inline with clean SegMention
	content := normalizeQQContent(extractRawContent(rawContent, elements))
	if hasEmojiAttachment && (content == "[表情]" || content == "[动画表情]") {
		content = ""
	}
	if content == "" && ark != nil && strings.TrimSpace(ark.Prompt) != "" {
		content = strings.TrimSpace(ark.Prompt)
	}

	seenMentionIDs := make(map[string]struct{})
	if content != "" {
		matches := qqMentionTokenRe.FindAllStringSubmatchIndex(content, -1)
		cursor := 0
		for _, loc := range matches {
			before := strings.TrimSpace(content[cursor:loc[0]])
			if before != "" {
				segs = append(segs, comm.Segment{Type: comm.SegText, Text: before})
			}
			mentionID := content[loc[2]:loc[3]]
			cursor = loc[1]
			seenMentionIDs[mentionID] = struct{}{}

			if m, ok := mentionByID[mentionID]; ok {
				label := firstNonEmpty(m.MemberNickname, m.Nickname, m.Nick, m.Username)
				if m.Scope == "all" {
					label = "全体成员"
				} else if m.IsYou && label == "" {
					label = c.botDisplayName()
				}
				if label != "" {
					segs = append(segs, comm.Segment{
						Type: comm.SegMention,
						Text: label,
						Meta: map[string]any{
							"member_openid": firstNonEmpty(m.MemberOpenID, mentionID),
							"is_you":        m.IsYou,
							"scope":         m.Scope,
						},
					})
				}
			} else if c.isSelfID(mentionID) {
				if name := c.botDisplayName(); name != "" {
					segs = append(segs, comm.Segment{
						Type: comm.SegMention,
						Text: name,
						Meta: map[string]any{"member_openid": mentionID, "is_you": true},
					})
				}
			}
		}
		if tail := strings.TrimSpace(content[cursor:]); tail != "" {
			segs = append(segs, comm.Segment{Type: comm.SegText, Text: tail})
		}
	}

	// Add any mentions that were NOT already present as <@OPENID> tokens (e.g. GROUP_AT_MESSAGE_CREATE or @all)
	for _, m := range mentions {
		id := firstNonEmpty(m.MemberOpenID, m.ID, m.OpenID, m.UserOpenID)
		if id != "" {
			if _, already := seenMentionIDs[id]; already {
				continue
			}
			seenMentionIDs[id] = struct{}{}
		}
		label := firstNonEmpty(m.MemberNickname, m.Nickname, m.Nick, m.Username)
		if m.Scope == "all" {
			label = "全体成员"
		} else if m.IsYou && label == "" {
			label = c.botDisplayName()
		}
		if label == "" {
			continue
		}
		segs = append(segs, comm.Segment{
			Type: comm.SegMention,
			Text: label,
			Meta: map[string]any{
				"member_openid": id,
				"is_you":        m.IsYou,
				"scope":         m.Scope,
			},
		})
	}

	// 5. Rich media attachments (download & cache images locally when possible)
	api := c.getAPI()
	cacheDir := c.mediaCacheDir()
	for i, att := range attachments {
		if i >= 10 {
			break
		}
		ct := strings.ToLower(strings.TrimSpace(att.ContentType))
		attType := strings.ToLower(strings.TrimSpace(att.Type))
		attURL := normalizeAttachmentURL(att.URL)
		meta := map[string]any{}
		if att.Filename != "" {
			meta["filename"] = att.Filename
		}
		if att.ContentType != "" {
			meta["content_type"] = att.ContentType
		}
		if att.Width > 0 {
			meta["width"] = att.Width
		}
		if att.Height > 0 {
			meta["height"] = att.Height
		}
		if att.Size > 0 {
			meta["size"] = att.Size
		}

		isEmojiAtt := att.IsEmoji || attType == "emoji" || attType == "face" || attType == "sticker" ||
			(len(attachments) == 1 && (hasInlineFaceTag || contentHint == "[表情]" || contentHint == "[动画表情]"))

		switch {
		case strings.HasPrefix(ct, "image/") || attType == "image" || attType == "emoji" || attType == "face" || attType == "sticker":
			if attURL != "" {
				segType := comm.SegImage
				if isEmojiAtt {
					segType = comm.SegSticker
				}
				localPath := ""
				if api != nil && cacheDir != "" {
					dlCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					if p, err := api.DownloadInboundImage(dlCtx, attURL, cacheDir); err == nil {
						localPath = p
					}
					cancel()
				}
				segs = append(segs, comm.Segment{
					Type: segType,
					URL:  attURL,
					Path: localPath,
					Meta: meta,
				})
			}
		case strings.HasPrefix(ct, "video/") || attType == "video":
			segs = append(segs, comm.Segment{
				Type: comm.SegVideo,
				URL:  attURL,
				Meta: meta,
			})
		case ct == "voice" || strings.HasPrefix(ct, "audio/") || attType == "voice":
			voiceURL := normalizeAttachmentURL(firstNonEmpty(att.VoiceWavURL, att.URL))
			if voiceURL != "" {
				meta["voice_url"] = voiceURL
			}
			txt := "[语音]"
			if asr := strings.TrimSpace(att.ASRReferText); asr != "" {
				txt = fmt.Sprintf("[语音: %s]", asr)
				meta["asr_refer_text"] = asr
			}
			segs = append(segs, comm.Segment{
				Type: comm.SegText,
				Text: txt,
				URL:  voiceURL,
				Meta: meta,
			})
		default:
			label := "[文件]"
			if att.Filename != "" {
				label = fmt.Sprintf("[文件: %s]", att.Filename)
			}
			segs = append(segs, comm.Segment{
				Type: comm.SegText,
				Text: label,
				URL:  attURL,
				Meta: meta,
			})
		}
	}

	return segs
}

func extractOutboundParts(b comm.OutgoingBubble) (string, []comm.Segment, string) {
	var textParts []string
	var mediaSegs []comm.Segment
	var replyTargetID string

	for _, seg := range b.NormalizedSegments() {
		switch seg.Type {
		case comm.SegReply:
			if replyTargetID == "" {
				if seg.Meta != nil {
					if mid, ok := seg.Meta["message_id"].(string); ok && strings.TrimSpace(mid) != "" {
						replyTargetID = strings.TrimSpace(mid)
					}
				}
				if replyTargetID == "" && strings.TrimSpace(seg.Text) != "" {
					replyTargetID = strings.TrimSpace(seg.Text)
				}
			}
		case comm.SegText:
			if t := strings.TrimSpace(seg.Text); t != "" {
				textParts = append(textParts, t)
			}
		case comm.SegMention:
			t := strings.TrimSpace(seg.Text)
			if strings.EqualFold(t, "all") || t == "全体成员" {
				textParts = append(textParts, "<qqbot-at-everyone />")
			} else if t != "" {
				textParts = append(textParts, "@"+t)
			}
		case comm.SegImage, comm.SegSticker, comm.SegVideo:
			if strings.TrimSpace(seg.Path) != "" || strings.TrimSpace(seg.URL) != "" {
				mediaSegs = append(mediaSegs, seg)
			}
		}
	}
	return strings.TrimSpace(strings.Join(textParts, " ")), mediaSegs, replyTargetID
}

func normalizeAttachmentURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	return raw
}

func parseQQTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Now()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	return time.Now()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
