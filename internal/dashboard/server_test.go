package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"momo/internal/comm"
	"momo/internal/comm/qq"
	"momo/internal/comm/webchat"
	"momo/internal/config"
	"momo/internal/plugin"
	"momo/internal/plugin/builtin"
)

type stubBackend struct {
	contacts  *comm.ContactManager
	cfgMgr    *config.Manager
	registry  *comm.ChannelRegistry
	pluginMgr *plugin.Manager

	mu                sync.Mutex
	restartedChannels []string
	publishedEvents   []string
	inboundMsgs       []comm.Message
}

func (s *stubBackend) Contacts() *comm.ContactManager  { return s.contacts }
func (s *stubBackend) Config() *config.Manager         { return s.cfgMgr }
func (s *stubBackend) Channels() *comm.ChannelRegistry { return s.registry }
func (s *stubBackend) Plugins() *plugin.Manager        { return s.pluginMgr }
func (s *stubBackend) RecentTraces() any               { return []any{} }
func (s *stubBackend) DreamLogs() any                  { return []any{} }
func (s *stubBackend) TriggerDream(_ context.Context, _ string, _ bool) (any, error) {
	return map[string]any{"ok": true}, nil
}
func (s *stubBackend) SubscribeEvents() (<-chan StreamEvent, func()) {
	ch := make(chan StreamEvent)
	return ch, func() { close(ch) }
}
func (s *stubBackend) PublishEvent(evType string, _ any) {
	s.mu.Lock()
	s.publishedEvents = append(s.publishedEvents, evType)
	s.mu.Unlock()
}
func (s *stubBackend) RestartChannel(name string) error {
	s.mu.Lock()
	s.restartedChannels = append(s.restartedChannels, name)
	s.mu.Unlock()
	return s.registry.RestartChannel(context.Background(), name, func(_ context.Context, msg comm.Message) {
		s.mu.Lock()
		s.inboundMsgs = append(s.inboundMsgs, msg)
		s.mu.Unlock()
	})
}

func newTestDashboardServer(t *testing.T, password string) (*Server, *stubBackend, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dataDir := filepath.ToSlash(filepath.Join(dir, "data"))
	cfgYAML := "agent:\n  name: 毛毛\n  data_dir: \"" + dataDir + "\"\ndashboard:\n  enabled: true\n  addr: 127.0.0.1:0\n  password: \"" + password + "\"\nchannels:\n  webchat:\n    enabled: true\n  qq:\n    enabled: false\nplugins:\n  builtin:\n    debounce:\n      enabled: true\n      wait_ms: 4500\n"
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := comm.NewContactManager(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}

	be := &stubBackend{
		contacts: contacts,
		cfgMgr:   cfgMgr,
	}

	reg := comm.NewChannelRegistry()
	wc := webchat.NewChannel(
		true,
		nil,
		webchat.WithConfig(cfgMgr),
		webchat.WithContacts(contacts),
		webchat.WithEventPublisher(be.PublishEvent),
	)
	_ = wc.Start(context.Background(), func(_ context.Context, msg comm.Message) {
		be.mu.Lock()
		be.inboundMsgs = append(be.inboundMsgs, msg)
		be.mu.Unlock()
	})
	reg.Register(wc)
	reg.Register(qq.NewChannel(cfgMgr, qq.WithContacts(contacts)))

	pm := plugin.NewManager()
	pm.Register(builtin.NewDebouncePlugin(cfgMgr, nil))
	pm.Register(builtin.NewMemoryInjectPlugin(cfgMgr, contacts))
	pm.Register(builtin.NewHumanSplitPlugin(cfgMgr))

	be.registry = reg
	be.pluginMgr = pm
	return NewServer(be), be, cfgPath
}

func TestDashboardAuthProtectionAndLoginFlow(t *testing.T) {
	srv, _, _ := newTestDashboardServer(t, "secret-pass")
	h := srv.Handler()

	// 0. Static index renders with no-store
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET / failed: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// 1. /api/auth/status reports unauthenticated
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("auth/status code=%d", rec.Code)
	}
	var st map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["auth_required"] != true || st["authenticated"] != false {
		t.Fatalf("unexpected auth status: %+v", st)
	}

	// 2. Protected /api/* endpoints reject unauthenticated requests
	for _, path := range []string{"/api/state", "/api/channels", "/api/plugins", "/api/events", "/api/cards?kind=self", "/api/contacts/people"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unauthenticated %s, got %d", path, rec.Code)
		}
	}

	// 3. Wrong password returns 401
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewBufferString(`{"password":"wrong"}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong password, got %d", rec.Code)
	}

	// 4. Correct password sets HttpOnly session cookie
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewBufferString(`{"password":"secret-pass"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid login, got %d", rec.Code)
	}
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" || !sessionCookie.HttpOnly {
		t.Fatalf("expected HttpOnly session cookie")
	}

	// 5. Authenticated /api/state succeeds
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.AddCookie(sessionCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated /api/state, got %d", rec.Code)
	}

	// 6. Logout invalidates cookie
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, logoutReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", rec.Code)
	}

	reqAfter := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	reqAfter.AddCookie(sessionCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqAfter)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", rec.Code)
	}
}

func TestDashboardChannelsAndLivePluginTogglePersistence(t *testing.T) {
	srv, be, cfgPath := newTestDashboardServer(t, "")
	h := srv.Handler()

	// Verify /api/channels lists webchat (online) and qq (disabled) plus channel_settings
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/channels", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/channels code=%d", rec.Code)
	}
	var chResp struct {
		Channels        []comm.ChannelInfo          `json:"channels"`
		ChannelSettings config.ChannelsSettingsView `json:"channel_settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &chResp); err != nil {
		t.Fatal(err)
	}
	if len(chResp.Channels) != 2 || chResp.Channels[0].Name != "webchat" || chResp.Channels[0].Status != "online" || chResp.Channels[1].Name != "qq" {
		t.Fatalf("unexpected channels response: %+v", chResp.Channels)
	}
	if !chResp.ChannelSettings.WebChat.Enabled || chResp.ChannelSettings.QQ.Enabled {
		t.Fatalf("unexpected channel_settings: %+v", chResp.ChannelSettings)
	}

	// Update QQ channel config via POST /api/channels/config (keep disabled so restart stays clean)
	qqBody := `{"channel":"qq","enabled":false,"app_id":"10203040","client_secret":"my_qq_secret_999","mode":"webhook","send_mode":"passive_first","webhook_path":"/qq/hook"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/channels/config", bytes.NewBufferString(qqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/channels/config code=%d body=%s", rec.Code, rec.Body.String())
	}
	var cfgResp struct {
		OK              bool                        `json:"ok"`
		ChannelSettings config.ChannelsSettingsView `json:"channel_settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if !cfgResp.OK || cfgResp.ChannelSettings.QQ.AppID != "10203040" || !cfgResp.ChannelSettings.QQ.ClientSecretConfigured || cfgResp.ChannelSettings.QQ.Mode != "webhook" {
		t.Fatalf("unexpected /api/channels/config resp: %+v", cfgResp)
	}

	be.mu.Lock()
	restarted := append([]string(nil), be.restartedChannels...)
	be.mu.Unlock()
	if len(restarted) != 1 || restarted[0] != "qq" {
		t.Fatalf("expected RestartChannel(qq) to be called, got %+v", restarted)
	}

	// Toggle debounce off & change wait_ms via /api/plugins/builtin
	body := `{"name":"debounce","enabled":false,"wait_ms":6000}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/builtin", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/plugins/builtin code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Reload config.yaml from disk to verify atomic persistence of both QQ config & builtin plugin
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	dbCfg := reloaded.Get().Plugins.Builtin.Debounce
	if dbCfg.Enabled != false || dbCfg.WaitMs != 6000 {
		t.Fatalf("expected persisted debounce enabled=false wait_ms=6000, got %+v", dbCfg)
	}
	qqCfg := reloaded.Get().Channels.QQ
	if qqCfg.AppID != "10203040" || qqCfg.ClientSecret != "my_qq_secret_999" || qqCfg.Mode != "webhook" || qqCfg.SendMode != "passive_first" {
		t.Fatalf("expected persisted qq config, got %+v", qqCfg)
	}
}

func TestDashboardSendCapabilityEnforcementAndStateNoFabricatedWebChat(t *testing.T) {
	srv, be, _ := newTestDashboardServer(t, "")
	h := srv.Handler()

	// Create a QQ-only person & QQ-only group
	qqPerson, err := be.contacts.CreatePerson("qq_only_bob", "QQ好友小博", "网友", nil, []comm.AccountBinding{
		{Channel: "qq", Account: "QQ_OPENID_BOB"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	qqGroup, err := be.contacts.CreateGroup("qq_only_grp", "QQ测试群", []comm.AccountBinding{
		{Channel: "qq", Account: "QQ_GRP_OPENID_1"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. POST /api/send for webchat succeeds (AllowWebInput: true)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/send", bytes.NewBufferString(`{"channel":"webchat","conv_key":"dm:zhangsan","sender_account":"user_zhangsan","text":"你好毛毛"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for webchat /api/send, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. POST /api/send for qq returns 403 Forbidden (QQ does NOT declare AllowWebInput)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/send", bytes.NewBufferString(`{"channel":"qq","conv_key":"dm:qq_only_bob","text":"企图伪造QQ发消息"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for qq /api/send, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. POST /api/identities succeeds for webchat and returns 403 for qq
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/identities", bytes.NewBufferString(`{"channel":"webchat","account":"tester_1","name":"测试员"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for webchat /api/identities, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/identities", bytes.NewBufferString(`{"channel":"qq","account":"qq_fake","name":"假QQ"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for qq /api/identities, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. GET /api/state must NOT fabricate webchat accounts for QQ-only person/group
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state code=%d", rec.Code)
	}
	var stateResp struct {
		Conversations []convItem `json:"conversations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stateResp); err != nil {
		t.Fatal(err)
	}

	foundBob, foundGrp := false, false
	for _, c := range stateResp.Conversations {
		if c.ID == qqPerson.ID {
			foundBob = true
			if len(c.Channels) != 1 || c.Channels[0] != "qq" {
				t.Fatalf("expected qq_only_bob channels=[qq], got %+v", c.Channels)
			}
			if _, hasWC := c.ChannelAccounts["webchat"]; hasWC {
				t.Fatalf("must NOT fabricate webchat account for QQ-only person: %+v", c.ChannelAccounts)
			}
			if c.ChannelAccounts["qq"] != "QQ_OPENID_BOB" {
				t.Fatalf("expected real qq account, got %+v", c.ChannelAccounts)
			}
		}
		if c.ID == qqGroup.ID {
			foundGrp = true
			if len(c.Channels) != 1 || c.Channels[0] != "qq" {
				t.Fatalf("expected qq_only_grp channels=[qq], got %+v", c.Channels)
			}
			if _, hasWC := c.ChannelAccounts["webchat"]; hasWC {
				t.Fatalf("must NOT fabricate webchat account for QQ-only group: %+v", c.ChannelAccounts)
			}
		}
	}
	if !foundBob || !foundGrp {
		t.Fatalf("expected qq_only_bob and qq_only_grp in conversations, got %+v", stateResp.Conversations)
	}

	// 5. GET /api/messages?conv_key=...&channel=... filters by normalized channel
	_, _ = be.contacts.AppendLog("dm:zhangsan", comm.Message{ID: "m_qq", Channel: "qq", ConvKey: "dm:zhangsan", SenderID: "zhangsan", Segments: []comm.Segment{{Type: comm.SegText, Text: "from qq"}}, Timestamp: time.Now()})
	_, _ = be.contacts.AppendLog("dm:zhangsan", comm.Message{ID: "m_wc", Channel: "webui", ConvKey: "dm:zhangsan", SenderID: "zhangsan", Segments: []comm.Segment{{Type: comm.SegText, Text: "from web"}}, Timestamp: time.Now()})

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/messages?conv_key=dm:zhangsan&channel=webchat", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/messages code=%d", rec.Code)
	}
	var msgResp struct {
		Messages []comm.Message `json:"messages"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &msgResp)
	if len(msgResp.Messages) != 1 || msgResp.Messages[0].ID != "m_wc" {
		t.Fatalf("expected only webchat/webui message m_wc, got %+v", msgResp.Messages)
	}
}

func TestDashboardContactsCRUDAndMerge(t *testing.T) {
	srv, _, _ := newTestDashboardServer(t, "")
	h := srv.Handler()

	// Create person A
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/contacts/people", bytes.NewBufferString(`{
		"id":"alice",
		"name":"爱丽丝",
		"relation":"同事",
		"aliases":["小爱"],
		"bindings":[{"channel":"webchat","account":"wc_alice"}],
		"owner_notes":"喜欢喝美式"
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/contacts/people code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Create person B (to merge into A)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/contacts/people", bytes.NewBufferString(`{
		"id":"alice_qq",
		"name":"爱丽丝QQ",
		"bindings":[{"channel":"qq","account":"qq_alice_888"}]
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/contacts/people (B) code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Update person A
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/contacts/people", bytes.NewBufferString(`{
		"id":"alice",
		"relation":"好朋友",
		"channel_memories":{"webchat:dm":"- 聊过设计稿"}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/contacts/people code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Merge B into A
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/contacts/people/merge", bytes.NewBufferString(`{
		"target_id":"alice",
		"source_id":"alice_qq"
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/contacts/people/merge code=%d body=%s", rec.Code, rec.Body.String())
	}
	var mergeResp struct {
		OK     bool        `json:"ok"`
		Person comm.Person `json:"person"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mergeResp); err != nil {
		t.Fatal(err)
	}
	if !mergeResp.OK || mergeResp.Person.Relation != "好朋友" || mergeResp.Person.PrimaryAccount("qq") != "qq_alice_888" || mergeResp.Person.PrimaryAccount("webchat") != "wc_alice" {
		t.Fatalf("unexpected merged person: %+v", mergeResp.Person)
	}

	// Delete person A
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/contacts/people?id=alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/contacts/people code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Groups CRUD
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/contacts/groups", bytes.NewBufferString(`{
		"id":"dev_group",
		"name":"开发群",
		"bindings":[{"channel":"qq","account":"qq_dev_1"}],
		"owner_notes":"别发广告"
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/contacts/groups code=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/contacts/groups", bytes.NewBufferString(`{
		"id":"dev_group",
		"name":"核心开发群"
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/contacts/groups code=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/contacts/groups", bytes.NewBufferString(`{"id":"dev_group"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/contacts/groups code=%d body=%s", rec.Code, rec.Body.String())
	}
}

// TestHelperDashExternalPlugin acts as a lightweight stdio JSON-RPC external plugin for dashboard API tests.
func TestHelperDashExternalPlugin(t *testing.T) {
	if os.Getenv("MOMO_DASH_EXT_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var env map[string]any
		if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
			continue
		}
		if env["id"] != nil {
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      env["id"],
				"result":  map[string]any{"ok": true},
			})
			_, _ = os.Stdout.Write(append(b, '\n'))
		}
	}
	os.Exit(0)
}

func TestDashboardExternalPluginLifecycleAndConfig(t *testing.T) {
	t.Setenv("MOMO_DASH_EXT_HELPER", "1")
	srv, be, _ := newTestDashboardServer(t, "")
	defer be.pluginMgr.CloseAll()

	plugDir := filepath.Join(t.TempDir(), "plugins", "demo_ext")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(plugDir, "plugin.yaml")
	exePath := filepath.ToSlash(os.Args[0])
	manifestYAML := "name: demo_ext\nversion: 0.1.0\ndescription: demo external plugin\nenabled: false\ntimeout_sec: 10\ncommand:\n  - \"" + exePath + "\"\n  - \"-test.run=^TestHelperDashExternalPlugin$\"\nhooks:\n  - before_think\nconfig:\n  greeting: hi\n"
	if err := os.WriteFile(manifestPath, []byte(manifestYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	ep, err := plugin.LoadExternalPlugin(manifestPath, nil)
	if err != nil {
		t.Fatalf("LoadExternalPlugin: %v", err)
	}
	be.pluginMgr.Register(ep)

	h := srv.Handler()

	// 1. GET /api/plugins/external/config?name=demo_ext
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/external/config?name=demo_ext", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET external config code=%d body=%s", rec.Code, rec.Body.String())
	}
	var cfgGet struct {
		Manifest plugin.ExternalManifestView `json:"manifest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgGet); err != nil {
		t.Fatal(err)
	}
	if cfgGet.Manifest.Name != "demo_ext" || cfgGet.Manifest.TimeoutSec != 10 || cfgGet.Manifest.Enabled {
		t.Fatalf("unexpected manifest view: %+v", cfgGet.Manifest)
	}

	// 2. PUT /api/plugins/external/config updates config & timeout_sec
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/external/config", bytes.NewBufferString(`{
		"name":"demo_ext",
		"timeout_sec":25,
		"config":{"greeting":"hello world","retries":3},
		"restart":false
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT external config code=%d body=%s", rec.Code, rec.Body.String())
	}
	var cfgPut struct {
		OK       bool                        `json:"ok"`
		Manifest plugin.ExternalManifestView `json:"manifest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgPut); err != nil {
		t.Fatal(err)
	}
	if !cfgPut.OK || cfgPut.Manifest.TimeoutSec != 25 || cfgPut.Manifest.Config["greeting"] != "hello world" {
		t.Fatalf("unexpected PUT manifest: %+v", cfgPut.Manifest)
	}

	// 3. POST /api/plugins/external/toggle enables & starts plugin
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/external/toggle", bytes.NewBufferString(`{"name":"demo_ext","enabled":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST external toggle(true) code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !ep.Enabled() || ep.Status() != "running" {
		t.Fatalf("expected demo_ext running, got enabled=%v status=%q", ep.Enabled(), ep.Status())
	}

	// 4. POST /api/plugins/external/restart restarts plugin cleanly
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/external/restart", bytes.NewBufferString(`{"name":"demo_ext"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST external restart code=%d body=%s", rec.Code, rec.Body.String())
	}
	if ep.Status() != "running" {
		t.Fatalf("expected demo_ext running after restart, got %q", ep.Status())
	}

	// 5. Toggle back off cleanly stops subprocess
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/external/toggle", bytes.NewBufferString(`{"name":"demo_ext","enabled":false}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST external toggle(false) code=%d body=%s", rec.Code, rec.Body.String())
	}
	if ep.Enabled() || ep.Status() != "disabled" {
		t.Fatalf("expected demo_ext disabled, got enabled=%v status=%q", ep.Enabled(), ep.Status())
	}
}
