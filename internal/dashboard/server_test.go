package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
	webchat   *webchat.Channel
	pluginMgr *plugin.Manager
}

func (s *stubBackend) Contacts() *comm.ContactManager  { return s.contacts }
func (s *stubBackend) Config() *config.Manager         { return s.cfgMgr }
func (s *stubBackend) Channels() *comm.ChannelRegistry { return s.registry }
func (s *stubBackend) WebChat() *webchat.Channel       { return s.webchat }
func (s *stubBackend) ListPlugins() any                { return s.pluginMgr.ListInfo() }
func (s *stubBackend) RecentTraces() any               { return []any{} }
func (s *stubBackend) DreamLogs() any                  { return []any{} }
func (s *stubBackend) TriggerDream(_ context.Context, _ string, _ bool) (any, error) {
	return map[string]any{"ok": true}, nil
}
func (s *stubBackend) SubscribeEvents() (<-chan StreamEvent, func()) {
	ch := make(chan StreamEvent)
	return ch, func() { close(ch) }
}
func (s *stubBackend) PublishEvent(_ string, _ any) {}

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
	reg := comm.NewChannelRegistry()
	wc := webchat.NewChannel(true, nil)
	_ = wc.Start(context.Background(), func(context.Context, comm.Message) {})
	reg.Register(wc)
	reg.Register(qq.NewChannel(cfgMgr))

	pm := plugin.NewManager()
	pm.Register(builtin.NewDebouncePlugin(cfgMgr, nil))
	pm.Register(builtin.NewHumanSplitPlugin(cfgMgr))

	be := &stubBackend{
		contacts:  contacts,
		cfgMgr:    cfgMgr,
		registry:  reg,
		webchat:   wc,
		pluginMgr: pm,
	}
	return NewServer(be), be, cfgPath
}

func TestDashboardAuthProtectionAndLoginFlow(t *testing.T) {
	srv, _, _ := newTestDashboardServer(t, "secret-pass")
	h := srv.Handler()

	// 1. /api/auth/status reports unauthenticated
	rec := httptest.NewRecorder()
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
	for _, path := range []string{"/api/state", "/api/channels", "/api/plugins", "/api/events", "/api/cards?kind=self"} {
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
	srv, _, cfgPath := newTestDashboardServer(t, "")
	h := srv.Handler()

	// Verify /api/channels lists webchat (online) and qq (disabled)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/channels", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/channels code=%d", rec.Code)
	}
	var chResp struct {
		Channels []comm.ChannelInfo `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &chResp); err != nil {
		t.Fatal(err)
	}
	if len(chResp.Channels) != 2 || chResp.Channels[0].Name != "webchat" || chResp.Channels[0].Status != "online" || chResp.Channels[1].Name != "qq" {
		t.Fatalf("unexpected channels response: %+v", chResp.Channels)
	}

	// Toggle debounce off & change wait_ms via /api/plugins/builtin
	body := `{"name":"debounce","enabled":false,"wait_ms":6000}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/builtin", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/plugins/builtin code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Reload config.yaml from disk to verify atomic persistence
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	dbCfg := reloaded.Get().Plugins.Builtin.Debounce
	if dbCfg.Enabled != false || dbCfg.WaitMs != 6000 {
		t.Fatalf("expected persisted debounce enabled=false wait_ms=6000, got %+v", dbCfg)
	}
}
