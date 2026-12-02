package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
)

//go:embed static/*
var staticFS embed.FS

const sessionCookieName = "momo_session"

// StreamEvent matches core.Event without importing internal/core.
type StreamEvent struct {
	Type      string    `json:"type"`
	Data      any       `json:"data"`
	Timestamp time.Time `json:"timestamp"`
}

// Backend bridges the Launcher Dashboard to core, comm, config, and plugins without coupling to concrete channels.
type Backend interface {
	Contacts() *comm.ContactManager
	Config() *config.Manager
	Channels() *comm.ChannelRegistry
	Plugins() *plugin.Manager
	RestartChannel(name string) error
	RecentTraces() any
	DreamLogs() any
	TriggerDream(ctx context.Context, convKey string, force bool) (any, error)
	SubscribeEvents() (<-chan StreamEvent, func())
	PublishEvent(evType string, info any)
}

type Server struct {
	backend Backend

	mu       sync.RWMutex
	httpSrv  *http.Server
	sessions map[string]time.Time
}

func NewServer(backend Backend) *Server {
	return &Server{
		backend:  backend,
		sessions: make(map[string]time.Time),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.Handle("/static/", s.handleStatic())
	mux.HandleFunc("/api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)

	mux.HandleFunc("/api/state", s.requireAuth(s.handleState))
	mux.HandleFunc("/api/channels", s.requireAuth(s.handleChannels))
	mux.HandleFunc("/api/channels/config", s.requireAuth(s.handleChannelConfig))
	mux.HandleFunc("/api/plugins", s.requireAuth(s.handlePlugins))
	mux.HandleFunc("/api/plugins/builtin", s.requireAuth(s.handleBuiltinPluginUpdate))
	mux.HandleFunc("/api/plugins/external/toggle", s.requireAuth(s.handleExternalPluginToggle))
	mux.HandleFunc("/api/plugins/external/restart", s.requireAuth(s.handleExternalPluginRestart))
	mux.HandleFunc("/api/plugins/external/config", s.requireAuth(s.handleExternalPluginConfig))
	mux.HandleFunc("/api/messages", s.requireAuth(s.handleMessages))
	mux.HandleFunc("/api/send", s.requireAuth(s.handleSend))
	mux.HandleFunc("/api/events", s.requireAuth(s.handleEvents))
	mux.HandleFunc("/api/cards", s.requireAuth(s.handleCards))
	mux.HandleFunc("/api/contacts/people", s.requireAuth(s.handleContactsPeople))
	mux.HandleFunc("/api/contacts/people/merge", s.requireAuth(s.handleContactsPeopleMerge))
	mux.HandleFunc("/api/contacts/groups", s.requireAuth(s.handleContactsGroups))
	mux.HandleFunc("/api/dream", s.requireAuth(s.handleDream))
	mux.HandleFunc("/api/config/llm", s.requireAuth(s.handleLLMConfig))
	mux.HandleFunc("/api/config/dream", s.requireAuth(s.handleDreamConfig))
	mux.HandleFunc("/api/identities", s.requireAuth(s.handleIdentities))
	return mux
}

func (s *Server) Start() error {
	addr := s.backend.Config().Get().Dashboard.Addr
	if addr == "" {
		addr = "0.0.0.0:10088"
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.mu.Lock()
	s.httpSrv = srv
	s.mu.Unlock()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("dashboard listen %s: %w", addr, err)
	}
	log.Printf("[dashboard] listening on http://%s", addr)

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[dashboard] server error: %v", err)
		}
	}()
	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpSrv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// Authentication helpers

func (s *Server) configuredPassword() string {
	return s.backend.Config().Get().Dashboard.Password
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	pw := s.configuredPassword()
	if pw == "" {
		return true
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return false
	}
	now := time.Now()
	s.mu.RLock()
	exp, ok := s.sessions[cookie.Value]
	s.mu.RUnlock()
	if !ok || now.After(exp) {
		if ok {
			s.mu.Lock()
			delete(s.sessions, cookie.Value)
			s.mu.Unlock()
		}
		return false
	}
	return true
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error": "unauthorized",
			})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	pw := s.configuredPassword()
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_required": pw != "",
		"authenticated": s.isAuthenticated(r),
		"agent_name":    s.backend.Config().Get().Agent.Name,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	pw := s.configuredPassword()
	if pw == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth_required": false})
		return
	}

	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Password), []byte(pw)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "密码错误"})
		return
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to create session"})
		return
	}
	token := hex.EncodeToString(tokenBytes)

	s.mu.Lock()
	s.sessions[token] = time.Now().Add(7 * 24 * time.Hour)
	s.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   7 * 24 * 3600,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		s.mu.Lock()
		delete(s.sessions, cookie.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Pages & Static Assets

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "index.html not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleStatic() http.Handler {
	fsHandler := http.FileServer(http.FS(staticFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		fsHandler.ServeHTTP(w, r)
	})
}

// Helpers

func (s *Server) listChannels() []comm.ChannelInfo {
	if reg := s.backend.Channels(); reg != nil {
		if list := reg.ListInfo(); list != nil {
			return list
		}
	}
	return []comm.ChannelInfo{}
}

func (s *Server) listPlugins() []plugin.PluginInfo {
	if pm := s.backend.Plugins(); pm != nil {
		if list := pm.ListInfo(); list != nil {
			return list
		}
	}
	return []plugin.PluginInfo{}
}

type convItem struct {
	ConvKey         string            `json:"conv_key"`
	Kind            string            `json:"kind"` // "dm" | "group"
	ID              string            `json:"id"`
	Title           string            `json:"title"`
	Subtitle        string            `json:"subtitle,omitempty"`
	Channels        []string          `json:"channels"`
	ChannelAccounts map[string]string `json:"channel_accounts,omitempty"`
}

func buildConvChannels(bindings []comm.AccountBinding, primaryFn func(string) string, logChannels []string) ([]string, map[string]string) {
	chSet := make(map[string]struct{})
	chAccounts := make(map[string]string)

	for _, b := range bindings {
		ch := comm.NormalizeChannelName(b.Channel)
		if ch == "" {
			continue
		}
		chSet[ch] = struct{}{}
		if _, exists := chAccounts[ch]; !exists {
			if acc := primaryFn(ch); acc != "" {
				chAccounts[ch] = acc
			}
		}
	}
	for _, ch := range logChannels {
		norm := comm.NormalizeChannelName(ch)
		if norm != "" {
			chSet[norm] = struct{}{}
		}
	}

	channels := make([]string, 0, len(chSet))
	for ch := range chSet {
		channels = append(channels, ch)
	}
	sort.Strings(channels)

	if len(chAccounts) == 0 {
		chAccounts = nil
	}
	return channels, chAccounts
}

// API Handlers

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	contacts := s.backend.Contacts()
	people, _ := contacts.ListPeople()
	if people == nil {
		people = []*comm.Person{}
	}
	groups, _ := contacts.ListGroups()
	if groups == nil {
		groups = []*comm.Group{}
	}
	cfg := s.backend.Config().Get()

	convs := make([]convItem, 0, len(people)+len(groups))
	for _, p := range people {
		convKey := "dm:" + p.ID
		chs, chAccs := buildConvChannels(p.AllBindings(), p.PrimaryAccount, contacts.ChannelsSeenInLog(convKey))
		convs = append(convs, convItem{
			ConvKey:         convKey,
			Kind:            "dm",
			ID:              p.ID,
			Title:           p.Name,
			Subtitle:        p.Relation,
			Channels:        chs,
			ChannelAccounts: chAccs,
		})
	}
	for _, g := range groups {
		convKey := "group:" + g.ID
		chs, chAccs := buildConvChannels(g.AllBindings(), g.PrimaryAccount, contacts.ChannelsSeenInLog(convKey))
		convs = append(convs, convItem{
			ConvKey:         convKey,
			Kind:            "group",
			ID:              g.ID,
			Title:           g.Name,
			Subtitle:        "群聊",
			Channels:        chs,
			ChannelAccounts: chAccs,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"agent_name":            cfg.Agent.Name,
		"data_dir":              cfg.Agent.DataDir,
		"dashboard_addr":        cfg.Dashboard.Addr,
		"auth_required":         cfg.Dashboard.Password != "",
		"channels":              s.listChannels(),
		"channel_settings":      s.backend.Config().ChannelsSettings(),
		"plugins":               s.listPlugins(),
		"builtin_plugin_config": cfg.Plugins.Builtin,
		"conversations":         convs,
		"people":                people,
		"groups":                groups,
		"traces":                s.backend.RecentTraces(),
		"dream_logs":            s.backend.DreamLogs(),
		"llm_settings":          s.backend.Config().LLMSettings(),
		"dream_settings":        cfg.Dream,
	})
}

func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channels":         s.listChannels(),
		"channel_settings": s.backend.Config().ChannelsSettings(),
	})
}

func (s *Server) handleChannelConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req config.ChannelConfigUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.Channel) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "channel is required"})
		return
	}
	if err := s.backend.Config().UpdateChannelConfig(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	restartErr := s.backend.RestartChannel(req.Channel)
	channels := s.listChannels()
	settings := s.backend.Config().ChannelsSettings()

	s.backend.PublishEvent("channel_status", map[string]any{
		"channel":  req.Channel,
		"channels": channels,
	})

	resp := map[string]any{
		"ok":               true,
		"channels":         channels,
		"channel_settings": settings,
	}
	if restartErr != nil {
		resp["warning"] = restartErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugins":        s.listPlugins(),
		"builtin_config": s.backend.Config().Get().Plugins.Builtin,
	})
}

func (s *Server) handleBuiltinPluginUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req config.BuiltinPluginUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.backend.Config().UpdateBuiltinPlugin(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.backend.PublishEvent("plugins_updated", map[string]any{"name": req.Name})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"plugins":        s.listPlugins(),
		"builtin_config": s.backend.Config().Get().Plugins.Builtin,
	})
}

func (s *Server) handleExternalPluginToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	pm := s.backend.Plugins()
	if pm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "plugin manager unavailable"})
		return
	}
	if err := pm.SetExternalEnabled(req.Name, req.Enabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.backend.PublishEvent("plugins_updated", map[string]any{"name": req.Name, "enabled": req.Enabled})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"plugins": s.listPlugins(),
	})
}

func (s *Server) handleExternalPluginRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	pm := s.backend.Plugins()
	if pm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "plugin manager unavailable"})
		return
	}
	if err := pm.RestartExternal(req.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.backend.PublishEvent("plugins_updated", map[string]any{"name": req.Name, "restarted": true})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"plugins": s.listPlugins(),
	})
}

func (s *Server) handleExternalPluginConfig(w http.ResponseWriter, r *http.Request) {
	pm := s.backend.Plugins()
	if pm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "plugin manager unavailable"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing plugin name"})
			return
		}
		manifest, err := pm.GetExternalManifest(name)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"manifest": manifest})

	case http.MethodPut:
		var req struct {
			Name       string         `json:"name"`
			Config     map[string]any `json:"config"`
			TimeoutSec *int           `json:"timeout_sec"`
			RawYAML    string         `json:"raw_yaml"`
			Restart    bool           `json:"restart"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing plugin name"})
			return
		}
		if err := pm.UpdateExternalConfig(req.Name, req.Config, req.TimeoutSec, req.RawYAML, req.Restart); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		manifest, _ := pm.GetExternalManifest(req.Name)
		s.backend.PublishEvent("plugins_updated", map[string]any{"name": req.Name})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"plugins":  s.listPlugins(),
			"manifest": manifest,
		})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	convKey := strings.TrimSpace(r.URL.Query().Get("conv_key"))
	if convKey == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing conv_key"})
		return
	}
	msgs, err := s.backend.Contacts().ReadRecentLogs(convKey, 200)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if channelFilter := strings.TrimSpace(r.URL.Query().Get("channel")); channelFilter != "" {
		targetCh := comm.NormalizeChannelName(channelFilter)
		filtered := make([]comm.Message, 0, len(msgs))
		for _, m := range msgs {
			if comm.NormalizeChannelName(m.Channel) == targetCh {
				filtered = append(filtered, m)
			}
		}
		msgs = filtered
	}
	if msgs == nil {
		msgs = []comm.Message{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Channel       string `json:"channel"`
		ConvKey       string `json:"conv_key"`
		SenderAccount string `json:"sender_account"`
		SenderName    string `json:"sender_name"`
		Text          string `json:"text"`
		ImageDataURL  string `json:"image_data_url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error()})
		return
	}

	channel := strings.TrimSpace(req.Channel)
	if channel == "" {
		channel = "webchat"
	}

	reg := s.backend.Channels()
	if reg == nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "该渠道未声明网页发消息能力，仅支持只读旁观"})
		return
	}
	wc, ok := reg.GetWebInput(channel)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "该渠道未声明网页发消息能力，仅支持只读旁观"})
		return
	}

	if strings.TrimSpace(req.Text) == "" && strings.TrimSpace(req.ImageDataURL) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "empty message"})
		return
	}

	res, err := wc.SubmitWebInput(r.Context(), comm.WebInputRequest{
		ConvKey:       req.ConvKey,
		SenderAccount: req.SenderAccount,
		SenderName:    req.SenderName,
		Text:          req.Text,
		ImageDataURL:  req.ImageDataURL,
	})
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"conv_key":         res.ConvKey,
		"person":           res.Person,
		"stranger_created": res.StrangerCreated,
	})
}

func (s *Server) handleIdentities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Channel string `json:"channel"`
		Account string `json:"account"`
		Name    string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	channel := strings.TrimSpace(req.Channel)
	if channel == "" {
		channel = "webchat"
	}

	reg := s.backend.Channels()
	if reg == nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "该渠道不支持从网页创建测试身份"})
		return
	}
	ch, ok := reg.Get(channel)
	if !ok || ch == nil || !ch.Info().UI.AllowIdentityNew {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "该渠道不支持从网页创建测试身份"})
		return
	}

	if strings.TrimSpace(req.Account) == "" {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		req.Account = "guest_" + hex.EncodeToString(b)
	}
	person, created, err := s.backend.Contacts().ResolvePerson(ch.Name(), req.Account, req.Name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if created {
		s.backend.PublishEvent("contacts_updated", map[string]any{
			"stranger_created": true,
			"person":           person,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"person":   person,
		"created":  created,
		"conv_key": "dm:" + person.ID,
		"account":  req.Account,
		"channel":  ch.Name(),
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.backend.SubscribeEvents()
	defer unsub()

	fmt.Fprintf(w, "event: connected\ndata: {\"ok\":true}\n\n")
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, string(b))
			flusher.Flush()
		}
	}
}

func (s *Server) handleCards(w http.ResponseWriter, r *http.Request) {
	contacts := s.backend.Contacts()
	switch r.Method {
	case http.MethodGet:
		kind := strings.TrimSpace(r.URL.Query().Get("kind"))
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		switch kind {
		case "self":
			prof, err := contacts.GetSelf()
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"kind": "self", "id": "self", "path": prof.FilePath, "content": prof.Content,
			})
		case "person":
			p, err := contacts.GetPerson(id)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"kind": "person", "id": p.ID, "path": p.FilePath, "content": p.RawContent,
			})
		case "group":
			g, err := contacts.GetGroup(id)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"kind": "group", "id": g.ID, "path": g.FilePath, "content": g.RawContent,
			})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid kind"})
		}

	case http.MethodPut:
		var req struct {
			Kind    string `json:"kind"`
			ID      string `json:"id"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		var err error
		switch req.Kind {
		case "self":
			err = contacts.SaveRawSelf(req.Content)
		case "person":
			err = contacts.SaveRawPerson(req.ID, req.Content)
		case "group":
			err = contacts.SaveRawGroup(req.ID, req.Content)
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid kind"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": req.Kind, "id": req.ID})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func readDeleteID(w http.ResponseWriter, r *http.Request) string {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id != "" {
		return id
	}
	if r.Body != nil {
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err == nil || errors.Is(err, io.EOF) {
			id = strings.TrimSpace(req.ID)
		}
	}
	return id
}

func (s *Server) handleContactsPeople(w http.ResponseWriter, r *http.Request) {
	contacts := s.backend.Contacts()
	switch r.Method {
	case http.MethodPost:
		var req struct {
			ID         string                `json:"id"`
			Name       string                `json:"name"`
			Relation   string                `json:"relation"`
			Aliases    []string              `json:"aliases"`
			Bindings   []comm.AccountBinding `json:"bindings"`
			OwnerNotes string                `json:"owner_notes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		p, err := contacts.CreatePerson(req.ID, req.Name, req.Relation, req.Aliases, req.Bindings, req.OwnerNotes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": "person", "id": p.ID, "action": "create"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "person": p})

	case http.MethodPut:
		var req struct {
			ID string `json:"id"`
			comm.PersonProfileUpdate
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = strings.TrimSpace(r.URL.Query().Get("id"))
		}
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing person id"})
			return
		}
		p, err := contacts.UpdatePersonProfile(id, req.PersonProfileUpdate)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": "person", "id": p.ID, "action": "update"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "person": p})

	case http.MethodDelete:
		id := readDeleteID(w, r)
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing person id"})
			return
		}
		if err := contacts.DeletePerson(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": "person", "id": id, "action": "delete"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleContactsPeopleMerge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		TargetID string `json:"target_id"`
		SourceID string `json:"source_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	p, err := s.backend.Contacts().MergePeople(req.TargetID, req.SourceID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.backend.PublishEvent("contacts_updated", map[string]any{
		"kind":      "person",
		"action":    "merge",
		"target_id": req.TargetID,
		"source_id": req.SourceID,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "person": p})
}

func (s *Server) handleContactsGroups(w http.ResponseWriter, r *http.Request) {
	contacts := s.backend.Contacts()
	switch r.Method {
	case http.MethodPost:
		var req struct {
			ID         string                `json:"id"`
			Name       string                `json:"name"`
			Bindings   []comm.AccountBinding `json:"bindings"`
			OwnerNotes string                `json:"owner_notes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		g, err := contacts.CreateGroup(req.ID, req.Name, req.Bindings, req.OwnerNotes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": "group", "id": g.ID, "action": "create"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group": g})

	case http.MethodPut:
		var req struct {
			ID string `json:"id"`
			comm.GroupProfileUpdate
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = strings.TrimSpace(r.URL.Query().Get("id"))
		}
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing group id"})
			return
		}
		g, err := contacts.UpdateGroupProfile(id, req.GroupProfileUpdate)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": "group", "id": g.ID, "action": "update"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group": g})

	case http.MethodDelete:
		id := readDeleteID(w, r)
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing group id"})
			return
		}
		if err := contacts.DeleteGroup(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		s.backend.PublishEvent("contacts_updated", map[string]any{"kind": "group", "id": id, "action": "delete"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleDream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ConvKey string `json:"conv_key"`
		Force   bool   `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(req.ConvKey) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing conv_key"})
		return
	}
	report, err := s.backend.TriggerDream(r.Context(), req.ConvKey, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "report": report})
}

func (s *Server) handleLLMConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.backend.Config().LLMSettings())
	case http.MethodPost:
		var req config.LLMUpdate
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		if err := s.backend.Config().UpdateLLM(req); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"llm_settings": s.backend.Config().LLMSettings(),
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleDreamConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.backend.Config().Get().Dream)
	case http.MethodPost:
		var req config.DreamUpdate
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		if err := s.backend.Config().UpdateDream(req); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"dream_settings": s.backend.Config().Get().Dream,
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
