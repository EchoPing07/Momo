package qq

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"momo/internal/comm"
	"momo/internal/config"
)

func newTestConfigManager(t *testing.T, qqYAML string) (*config.Manager, *comm.ContactManager) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dataDir := filepath.ToSlash(filepath.Join(dir, "data"))
	fullYAML := "agent:\n  name: 毛毛\n  data_dir: \"" + dataDir + "\"\nchannels:\n  qq:\n" + qqYAML + "\n"
	if err := os.WriteFile(cfgPath, []byte(fullYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	contacts, err := comm.NewContactManager(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("init contacts: %v", err)
	}
	return cfgMgr, contacts
}

// TestOfficialEd25519TestVectors verifies both official QQ Bot documentation test vectors.
func TestOfficialEd25519TestVectors(t *testing.T) {
	// Vector 1: Callback URL Validation (OpCode 13) from event-emit docs
	sig, err := SignCallbackValidation("DG5g3B4j9X2KOErG", "1725442341", "Arq0D5A61EgUu4OxUvOp")
	if err != nil {
		t.Fatalf("SignCallbackValidation error: %v", err)
	}
	wantValidationSig := "87befc99c42c651b3aac0278e71ada338433ae26fcb24307bdc5ad38c1adc2d01bcfcadc0842edac85e85205028a1132afe09280305f13aa6909ffc2d652c706"
	if sig != wantValidationSig {
		t.Fatalf("validation signature mismatch:\n got: %s\nwant: %s", sig, wantValidationSig)
	}

	// Vector 2: Official Key Derivation vector from sign docs
	secret := "naOC0ocQE3shWLAfffVLB1rhYPG7"
	pub, priv, err := DeriveEd25519Keys(secret)
	if err != nil {
		t.Fatalf("DeriveEd25519Keys error: %v", err)
	}
	wantPub := []byte{215, 195, 98, 254, 120, 174, 248, 31, 242, 50, 135, 180, 147, 98, 139, 93, 176, 42, 60, 79, 227, 11, 33, 94, 77, 25, 96, 155, 93, 118, 103, 58}
	if !bytes.Equal(pub, wantPub) {
		t.Fatalf("derived publicKey mismatch:\n got: %v\nwant: %v", []byte(pub), wantPub)
	}

	// VerifyWebhookSignature round-trip & tamper rejection
	ts := "1725442341"
	body := []byte(`{"op":0,"d":{},"t":"C2C_MESSAGE_CREATE"}`)
	sigHex := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
	if !VerifyWebhookSignature(secret, ts, sigHex, body) {
		t.Fatalf("expected valid webhook signature to verify")
	}
	if VerifyWebhookSignature(secret, ts, sigHex, append(append([]byte(nil), body...), ' ')) {
		t.Fatalf("expected tampered body to fail verification")
	}
	if VerifyWebhookSignature(secret, "1725442342", sigHex, body) {
		t.Fatalf("expected wrong timestamp to fail verification")
	}
}

func TestTokenManagerCachingAndErrorHandling(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			// Return expires_in as JSON string (per official docs example)
			_, _ = w.Write([]byte(`{"access_token":"tok_1","expires_in":"7200"}`))
			return
		}
		// Return business error with HTTP 200 (per official docs note)
		_, _ = w.Write([]byte(`{"code":100016,"message":"invalid secret"}`))
	}))
	defer srv.Close()

	tm := NewTokenManager("1020001", "sec_abc", srv.URL, srv.Client())
	tok1, err := tm.GetToken(context.Background())
	if err != nil || tok1 != "tok_1" {
		t.Fatalf("first GetToken: tok=%q err=%v", tok1, err)
	}
	tok2, err := tm.GetToken(context.Background())
	if err != nil || tok2 != "tok_1" {
		t.Fatalf("cached GetToken: tok=%q err=%v", tok2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 token HTTP call due to cache, got %d", calls.Load())
	}

	tm.Invalidate()
	if _, err := tm.GetToken(context.Background()); err == nil {
		t.Fatalf("expected error on HTTP 200 with code=100016")
	}
}

func signWebhookRequest(t *testing.T, secret, ts string, body []byte) string {
	t.Helper()
	_, priv, err := DeriveEd25519Keys(secret)
	if err != nil {
		t.Fatal(err)
	}
	var msg bytes.Buffer
	msg.WriteString(ts)
	msg.Write(body)
	return hex.EncodeToString(ed25519.Sign(priv, msg.Bytes()))
}

func TestWebhookValidationInboundDedupAndIgnoreGuild(t *testing.T) {
	secret := "DG5g3B4j9X2KOErG"

	// Mock QQ OpenAPI server for token + group info lookup
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"test_token","expires_in":7200}`))
		case "/v2/groups/GRP_OPENID_1/info":
			_, _ = w.Write([]byte(`{"group_openid":"GRP_OPENID_1","group_name":"摸鱼技术群"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	cfgMgr, contacts := newTestConfigManager(t, `
    enabled: true
    app_id: "11111111"
    client_secret: "`+secret+`"
    mode: "webhook"
    api_base_url: "`+apiSrv.URL+`"
    token_url: "`+apiSrv.URL+`/app/getAppAccessToken"
`)
	ch := NewChannel(cfgMgr, WithContacts(contacts), WithHTTPClient(apiSrv.Client()))

	var mu sync.Mutex
	var received []comm.Message
	msgCh := make(chan comm.Message, 10)
	ch.api = NewAPIClient(apiSrv.URL, NewTokenManager("11111111", secret, apiSrv.URL+"/app/getAppAccessToken", apiSrv.Client()), apiSrv.Client())
	ch.onMessage = func(_ context.Context, msg comm.Message) {
		mu.Lock()
		received = append(received, msg)
		mu.Unlock()
		msgCh <- msg
	}

	h := ch.WebhookHandler()

	// 1. OpCode 13 Callback URL Validation
	valBody := `{"op":13,"d":{"plain_token":"Arq0D5A61EgUu4OxUvOp","event_ts":"1725442341"}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/qq/webhook", strings.NewReader(valBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("op=13 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var valResp ValidationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &valResp); err != nil {
		t.Fatal(err)
	}
	if valResp.PlainToken != "Arq0D5A61EgUu4OxUvOp" || valResp.Signature == "" {
		t.Fatalf("unexpected validation response: %+v", valResp)
	}

	// 2. Invalid signature on OpCode 0 must return 401
	c2cPayload := []byte(`{"id":"ev_1","op":0,"t":"C2C_MESSAGE_CREATE","d":{"id":"MSG_C2C_1","content":"你好毛毛","timestamp":"2026-11-14T12:00:00+08:00","author":{"id":"USER_OPENID_1","user_openid":"USER_OPENID_1","username":"小红","bot":false},"attachments":[{"content_type":"image/png","url":"https://img.example.com/1.png","filename":"1.png"},{"content_type":"voice","voice_wav_url":"https://v.example.com/a.wav","asr_refer_text":"今晚吃啥"}],"message_scene":{"source":"default","ext":["msg_idx=REFIDX_1"]}}}`)
	rec = httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/qq/webhook", bytes.NewReader(c2cPayload))
	badReq.Header.Set("X-Signature-Timestamp", "1725442341")
	badReq.Header.Set("X-Signature-Ed25519", "deadbeef")
	h.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad sig, got %d", rec.Code)
	}

	// 3. Valid signed C2C_MESSAGE_CREATE
	postSigned := func(raw []byte) *httptest.ResponseRecorder {
		ts := "1725442345"
		sig := signWebhookRequest(t, secret, ts, raw)
		req := httptest.NewRequest(http.MethodPost, "/qq/webhook", bytes.NewReader(raw))
		req.Header.Set("X-Signature-Timestamp", ts)
		req.Header.Set("X-Signature-Ed25519", sig)
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		return r
	}

	rec = postSigned(c2cPayload)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"op":12`) {
		t.Fatalf("c2c webhook unexpected response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	select {
	case m := <-msgCh:
		if m.Channel != "qq" || !strings.HasPrefix(m.ConvKey, "dm:") || m.SenderName != "小红" {
			t.Fatalf("unexpected c2c message: %+v", m)
		}
		if len(m.Segments) != 3 || m.Segments[0].Type != comm.SegText || m.Segments[1].Type != comm.SegImage || !strings.Contains(m.Segments[2].Text, "今晚吃啥") {
			t.Fatalf("unexpected c2c segments: %+v", m.Segments)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for C2C message")
	}

	// 4. Duplicate C2C_MESSAGE_CREATE with same msg_id must be dropped
	_ = postSigned(c2cPayload)

	// 5. Full Group Receive (GROUP_MESSAGE_CREATE without @bot) with quoted msg_element
	groupPayload := []byte(`{"id":"ev_2","op":0,"t":"GROUP_MESSAGE_CREATE","d":{"id":"MSG_GRP_1","content":"大家周末去爬山吗","timestamp":"2026-11-14T12:05:00+08:00","group_openid":"GRP_OPENID_1","author":{"id":"MEM_OPENID_1","member_openid":"MEM_OPENID_1","username":"阿强","member_nickname":"强哥","bot":false},"msg_elements":[{"message_type":103,"content":"上回说要去郊游","msg_idx":"REFIDX_OLD"}]}}`)
	rec = postSigned(groupPayload)
	if rec.Code != http.StatusOK {
		t.Fatalf("group webhook status=%d", rec.Code)
	}
	select {
	case m := <-msgCh:
		if m.Channel != "qq" || !strings.HasPrefix(m.ConvKey, "group:") || m.SenderName != "强哥" {
			t.Fatalf("unexpected group message: %+v", m)
		}
		if len(m.Segments) != 2 || m.Segments[0].Type != comm.SegReply || m.Segments[1].Text != "大家周末去爬山吗" {
			t.Fatalf("unexpected group segments: %+v", m.Segments)
		}
		g, err := contacts.GetGroup(m.GroupID)
		if err != nil || g.Name != "摸鱼技术群" || g.Accounts["qq"] != "GRP_OPENID_1" {
			t.Fatalf("expected group card resolved with real group_name, got %+v err=%v", g, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for GROUP_MESSAGE_CREATE")
	}

	// 6. Overlapping GROUP_AT_MESSAGE_CREATE with same msg_id must be deduped
	groupAtDup := []byte(`{"id":"ev_2b","op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG_GRP_1","content":"大家周末去爬山吗","group_openid":"GRP_OPENID_1","author":{"member_openid":"MEM_OPENID_1","bot":false}}}`)
	_ = postSigned(groupAtDup)

	// 7. Guild/Channel events (AT_MESSAGE_CREATE, MESSAGE_CREATE, DIRECT_MESSAGE_CREATE) must be ignored
	guildPayload := []byte(`{"id":"ev_3","op":0,"t":"AT_MESSAGE_CREATE","d":{"id":"GUILD_MSG_1","content":"频道消息","channel_id":"100","guild_id":"200","author":{"id":"u1","username":"x","bot":false}}}`)
	_ = postSigned(guildPayload)

	// 8. Messages from OTHER bots (author.bot == true, different ID) MUST be received!
	otherBotPayload := []byte(`{"id":"ev_4","op":0,"t":"GROUP_MESSAGE_CREATE","d":{"id":"MSG_OTHER_BOT_1","content":"<@F95D49B8E28F015AF88E5E703B61711B> 嗨毛毛，我是麦麦","timestamp":"2026-11-14T12:06:00+08:00","group_openid":"GRP_OPENID_1","author":{"member_openid":"OTHER_BOT_OPENID","username":"麦麦","bot":true},"mentions":[{"member_openid":"F95D49B8E28F015AF88E5E703B61711B","username":"毛毛","is_you":true,"scope":"single"}]}}`)
	_ = postSigned(otherBotPayload)
	select {
	case m := <-msgCh:
		if m.SenderName != "麦麦" || m.TextSummary() != "@毛毛 嗨毛毛，我是麦麦" {
			t.Fatalf("expected other bot message with rewritten mention (no raw <@openid>), got sender=%q text=%q segs=%+v", m.SenderName, m.TextSummary(), m.Segments)
		}
		if strings.Contains(m.TextSummary(), "F95D49B8E28F015AF88E5E703B61711B") {
			t.Fatalf("raw openid leaked into text summary: %q", m.TextSummary())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for other bot's message")
	}

	// 9. Self-echo (matching learned is_you member_openid) MUST be ignored!
	selfEchoPayload := []byte(`{"id":"ev_5","op":0,"t":"GROUP_MESSAGE_CREATE","d":{"id":"MSG_SELF_1","content":"我自己的回声","group_openid":"GRP_OPENID_1","author":{"member_openid":"F95D49B8E28F015AF88E5E703B61711B","username":"毛毛","bot":true}}}`)
	_ = postSigned(selfEchoPayload)

	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	count := len(received)
	mu.Unlock()
	if count != 3 {
		t.Fatalf("expected exactly 3 inbound messages (1 C2C + 1 Group + 1 Other Bot), got %d", count)
	}
}

func TestWebSocketGatewayLifecycleAndIntents(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}

	var gotIdentify IdentifyData
	identifyDone := make(chan struct{}, 1)
	heartbeatGot := make(chan struct{}, 1)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"ws_access_tok","expires_in":7200}`))
		case "/gateway":
			wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws"
			_, _ = w.Write([]byte(`{"url":"` + wsURL + `"}`))
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()

			// Send OpCode 10 Hello with short heartbeat for test
			_ = conn.WriteJSON(map[string]any{
				"op": 10,
				"d":  map[string]any{"heartbeat_interval": 80},
			})

			// Expect OpCode 2 Identify
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var idPayload IdentifyPayload
			if err := json.Unmarshal(raw, &idPayload); err == nil && idPayload.Op == OpIdentify {
				gotIdentify = idPayload.D
				select {
				case identifyDone <- struct{}{}:
				default:
				}
			}

			// Send READY
			_ = conn.WriteJSON(map[string]any{
				"op": 0,
				"s":  1,
				"t":  "READY",
				"d": map[string]any{
					"version":    1,
					"session_id": "sess_xyz",
					"user":       map[string]any{"id": "bot_1", "username": "毛毛QQ机器人", "bot": true},
				},
			})

			// Push a full group message (GROUP_MESSAGE_CREATE)
			_ = conn.WriteJSON(map[string]any{
				"op": 0,
				"s":  2,
				"t":  "GROUP_MESSAGE_CREATE",
				"d": map[string]any{
					"id":           "WS_GRP_MSG_1",
					"content":      "全量群消息测试",
					"timestamp":    "2026-11-14T12:10:00+08:00",
					"group_openid": "WS_GRP_1",
					"author": map[string]any{
						"member_openid":   "WS_MEM_1",
						"member_nickname": "测试群友",
						"bot":             false,
					},
				},
			})

			// Wait for heartbeat & respond ACK until closed
			for {
				_, msg, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var p Payload
				if json.Unmarshal(msg, &p) == nil && p.Op == OpHeartbeat {
					_ = conn.WriteJSON(map[string]any{"op": 11})
					select {
					case heartbeatGot <- struct{}{}:
					default:
					}
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfgMgr, contacts := newTestConfigManager(t, `
    enabled: true
    app_id: "1020001"
    client_secret: "secret_ws"
    mode: "websocket"
    api_base_url: "`+srv.URL+`"
    token_url: "`+srv.URL+`/app/getAppAccessToken"
`)
	ch := NewChannel(cfgMgr, WithContacts(contacts), WithHTTPClient(srv.Client()))

	msgCh := make(chan comm.Message, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ch.Start(ctx, func(_ context.Context, m comm.Message) {
		msgCh <- m
	}); err != nil {
		t.Fatalf("Start error: %v", err)
	}
	defer ch.Stop(context.Background())

	select {
	case <-identifyDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Identify")
	}

	if gotIdentify.Token != "QQBot ws_access_tok" {
		t.Fatalf("unexpected identify token: %q", gotIdentify.Token)
	}
	if gotIdentify.Intents != IntentGroupAndC2CEvent {
		t.Fatalf("expected intents=%d (GROUP_AND_C2C_EVENT only, no guild), got %d", IntentGroupAndC2CEvent, gotIdentify.Intents)
	}

	select {
	case m := <-msgCh:
		if m.Channel != "qq" || m.SenderName != "测试群友" || m.TextSummary() != "全量群消息测试" {
			t.Fatalf("unexpected ws inbound message: %+v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WS GROUP_MESSAGE_CREATE")
	}

	select {
	case <-heartbeatGot:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for heartbeat")
	}

	info := ch.Info()
	if info.Status != "online" || !strings.Contains(info.Description, "毛毛QQ机器人") {
		t.Fatalf("unexpected channel info after READY: %+v", info)
	}
}

func TestProactiveSendAndMediaAndPassiveFallback(t *testing.T) {
	type capturedReq struct {
		Path string
		Body map[string]any
		Auth string
	}
	var mu sync.Mutex
	var calls []capturedReq
	var failFirstProactive atomic.Bool

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/getAppAccessToken" {
			_, _ = w.Write([]byte(`{"access_token":"send_tok","expires_in":7200}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/cos-part-1" {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("presigned PUT must not send Authorization header")
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, capturedReq{Path: r.URL.Path, Body: body, Auth: r.Header.Get("Authorization")})
		mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/upload_prepare"):
			_, _ = w.Write([]byte(`{"upload_id":"up_1","block_size":1048576,"parts":[{"index":1,"presigned_url":"` + srvURL + `/cos-part-1"}]}`))
		case strings.HasSuffix(r.URL.Path, "/upload_part_finish"):
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"file_uuid":"u1","file_info":"FILE_INFO_TOKEN_123","ttl":300}`))
		case strings.HasSuffix(r.URL.Path, "/messages"):
			// If simulating proactive failure on first attempt (no msg_id)
			if failFirstProactive.Load() && body["msg_id"] == nil {
				failFirstProactive.Store(false)
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"err_code":40034101,"message":"proactive message rejected by user"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"OUT_MSG_1","timestamp":1794628860}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfgMgr, contacts := newTestConfigManager(t, `
    enabled: true
    app_id: "1020001"
    client_secret: "secret_send"
    mode: "webhook"
    send_mode: "proactive"
    api_base_url: "`+srv.URL+`"
    token_url: "`+srv.URL+`/app/getAppAccessToken"
`)
	// Bind QQ openid on zhangsan and dorm_404 so contact fallback resolution is also tested
	p, err := contacts.GetPerson("zhangsan")
	if err != nil {
		t.Fatal(err)
	}
	_ = contacts.SaveRawPerson("zhangsan", strings.Replace(p.RawContent, "  webui: \"user_zhangsan\"", "  webui: \"user_zhangsan\"\n  qq: \"QQ_USER_ZHANGSAN\"", 1))
	g, err := contacts.GetGroup("dorm_404")
	if err != nil {
		t.Fatal(err)
	}
	_ = contacts.SaveRawGroup("dorm_404", strings.Replace(g.RawContent, "  webui: \"group_dorm_404\"", "  webui: \"group_dorm_404\"\n  qq: \"QQ_GROUP_DORM404\"", 1))

	ch := NewChannel(cfgMgr, WithContacts(contacts), WithHTTPClient(srv.Client()))

	// 1. Default proactive C2C text send (PlatformTargetID omitted -> auto-resolved from contacts!)
	if err := ch.Send(context.Background(), comm.SendRequest{
		ConvKey:       "dm:zhangsan",
		TargetChannel: "qq",
		Bubble:        comm.OutgoingBubble{Text: "晚上打球吗？"},
	}); err != nil {
		t.Fatalf("proactive c2c send error: %v", err)
	}

	// 2. Default proactive Group text + local image/sticker file upload -> msg_type=7
	tmpImg := filepath.Join(t.TempDir(), "panda.png")
	imgBytes := []byte("fake-png-bytes")
	if err := os.WriteFile(tmpImg, imgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ch.Send(context.Background(), comm.SendRequest{
		ConvKey:       "group:dorm_404",
		TargetChannel: "qq",
		Bubble: comm.OutgoingBubble{
			Text:        "看看这张图",
			StickerPath: tmpImg,
		},
	}); err != nil {
		t.Fatalf("proactive group text+sticker send error: %v", err)
	}

	// 3. Proactive failure with cached recent msg_id -> automatic passive fallback with msg_seq=1
	ch.recordReplyContext(replyTargetKey(false, "QQ_USER_ZHANGSAN"), "INBOUND_MSG_99")
	failFirstProactive.Store(true)
	if err := ch.Send(context.Background(), comm.SendRequest{
		ConvKey:          "dm:zhangsan",
		TargetChannel:    "qq",
		PlatformTargetID: "QQ_USER_ZHANGSAN",
		Bubble:           comm.OutgoingBubble{Text: "降级被动回复测试"},
	}); err != nil {
		t.Fatalf("passive fallback send error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	// Expected API calls:
	// [0] POST /v2/users/QQ_USER_ZHANGSAN/messages (proactive text, no msg_id)
	// [1] POST /v2/groups/QQ_GROUP_DORM404/messages (proactive text, no msg_id)
	// [2] POST /v2/groups/QQ_GROUP_DORM404/upload_prepare
	// [3] POST /v2/groups/QQ_GROUP_DORM404/upload_part_finish (1-based part_index=1)
	// [4] POST /v2/groups/QQ_GROUP_DORM404/files (chunked merge upload_id=up_1, srv_send_msg=false)
	// [5] POST /v2/groups/QQ_GROUP_DORM404/messages (msg_type=7, content=" ", media.file_info, no msg_id)
	// [6] POST /v2/users/QQ_USER_ZHANGSAN/messages (proactive attempt -> 403)
	// [7] POST /v2/users/QQ_USER_ZHANGSAN/messages (passive fallback: msg_id=INBOUND_MSG_99, msg_seq=1)
	if len(calls) != 8 {
		t.Fatalf("expected 8 API calls, got %d: %+v", len(calls), calls)
	}

	if calls[0].Path != "/v2/users/QQ_USER_ZHANGSAN/messages" || calls[0].Auth != "QQBot send_tok" {
		t.Fatalf("call[0] unexpected: %+v", calls[0])
	}
	if _, hasMsgID := calls[0].Body["msg_id"]; hasMsgID {
		t.Fatalf("proactive send must NOT include msg_id: %+v", calls[0].Body)
	}
	if calls[0].Body["msg_type"] != float64(0) || calls[0].Body["content"] != "晚上打球吗？" {
		t.Fatalf("call[0] body unexpected: %+v", calls[0].Body)
	}

	if calls[1].Path != "/v2/groups/QQ_GROUP_DORM404/messages" || calls[1].Body["msg_id"] != nil {
		t.Fatalf("call[1] group proactive text unexpected: %+v", calls[1])
	}

	if calls[2].Path != "/v2/groups/QQ_GROUP_DORM404/upload_prepare" || calls[3].Path != "/v2/groups/QQ_GROUP_DORM404/upload_part_finish" {
		t.Fatalf("chunked upload calls unexpected: %+v %+v", calls[2], calls[3])
	}
	if calls[4].Path != "/v2/groups/QQ_GROUP_DORM404/files" || calls[4].Body["upload_id"] != "up_1" || calls[4].Body["srv_send_msg"] != false {
		t.Fatalf("call[4] chunked merge body unexpected: %+v", calls[4].Body)
	}

	if calls[5].Path != "/v2/groups/QQ_GROUP_DORM404/messages" || calls[5].Body["msg_type"] != float64(7) || calls[5].Body["content"] != " " {
		t.Fatalf("call[5] media message body unexpected: %+v", calls[5].Body)
	}
	mediaObj, _ := calls[5].Body["media"].(map[string]any)
	if mediaObj["file_info"] != "FILE_INFO_TOKEN_123" {
		t.Fatalf("call[5] media.file_info unexpected: %+v", calls[5].Body)
	}

	if calls[7].Body["msg_id"] != "INBOUND_MSG_99" || calls[7].Body["msg_seq"] != float64(1) {
		t.Fatalf("call[7] passive fallback unexpected: %+v", calls[7].Body)
	}
	_ = base64.StdEncoding // keep import used if needed
}

func TestQQUISpecReadOnlyAndMergedAccountResolution(t *testing.T) {
	cfgMgr, contacts := newTestConfigManager(t, `
    enabled: false
`)
	var statusEvents []comm.ChannelInfo
	var evMu sync.Mutex
	ch := NewChannel(cfgMgr, WithContacts(contacts), WithEventPublisher(func(evType string, data any) {
		if evType == "channel_status" {
			if info, ok := data.(comm.ChannelInfo); ok {
				evMu.Lock()
				statusEvents = append(statusEvents, info)
				evMu.Unlock()
			}
		}
	}))

	// 1. QQ UI spec must declare read-only chat mode and NOT implement WebInputChannel
	info := ch.Info()
	if !info.UI.ShowInChat || info.UI.AllowWebInput || info.UI.AllowImageUpload || info.UI.AllowIdentityNew {
		t.Fatalf("unexpected QQ UI spec: %+v", info.UI)
	}
	if strings.TrimSpace(info.UI.ReadOnlyHint) == "" {
		t.Fatalf("expected non-empty ReadOnlyHint on QQ UI spec")
	}
	var asChannel comm.Channel = ch
	if _, ok := asChannel.(comm.WebInputChannel); ok {
		t.Fatalf("QQ channel must NOT implement comm.WebInputChannel")
	}

	// 2. Merged QQ extra accounts resolve cleanly via MatchAccount / PrimaryAccount
	_, err := contacts.CreatePerson("merged_qq", "合体好友", "朋友", nil, []comm.AccountBinding{
		{Channel: "qq", Account: "QQ_PRIMARY_1"},
		{Channel: "qq", Account: "QQ_EXTRA_2"},
	}, "")
	if err != nil {
		t.Fatalf("CreatePerson: %v", err)
	}
	p, created, err := ch.resolvePerson("QQ_EXTRA_2", "", "ignored")
	if err != nil || created || p.ID != "merged_qq" {
		t.Fatalf("expected merged extra QQ account to resolve to merged_qq, got p=%+v created=%v err=%v", p, created, err)
	}
	isGroup, targetID, err := ch.resolveSendTarget(comm.SendRequest{ConvKey: "dm:merged_qq"})
	if err != nil || isGroup || targetID != "QQ_PRIMARY_1" {
		t.Fatalf("expected resolveSendTarget to pick primary QQ account, got isGroup=%v target=%q err=%v", isGroup, targetID, err)
	}

	// 3. Stop followed by Start publishes channel_status cleanly
	if err := ch.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := ch.Start(context.Background(), nil); err != nil {
		t.Fatalf("Start disabled: %v", err)
	}
	evMu.Lock()
	evCount := len(statusEvents)
	evMu.Unlock()
	if evCount < 2 {
		t.Fatalf("expected channel_status events on Stop & Start, got %d", evCount)
	}
}
