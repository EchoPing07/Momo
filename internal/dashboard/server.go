package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"momo/internal/comm"
	"momo/internal/comm/webchat"
	"momo/internal/config"
)

//go:embed static/index.html
var indexHTML []byte

const sessionCookieName = "momo_session"

// StreamEvent matches core.Event without importing internal/core.
type StreamEvent struct {
	Type      string    `json:"type"`
	Data      any       `json:"data"`
	Timestamp time.Time `json:"timestamp"`
}

// Backend bridges the Launcher Dashboard to core, comm, plugins, and WebChat channel.
type Backend interface {
	Contacts() *comm.ContactManager
	Config() *config.Manager
	Channels() *comm.ChannelRegistry
	WebChat() *webchat.Channel
	ListPlugins() any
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
	mux.HandleFunc("/api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)

	mux.HandleFunc("/api/state", s.requireAuth(s.handleState))
	mux.HandleFunc("/api/channels", s.requireAuth(s.handleChannels))
	mux.HandleFunc("/api/plugins", s.requireAuth(s.handlePlugins))
	mux.HandleFunc("/api/plugins/builtin", s.requireAuth(s.handleBuiltinPluginUpdate))
	mux.HandleFunc("/api/messages", s.requireAuth(s.handleMessages))
	mux.HandleFunc("/api/send", s.requireAuth(s.handleSend))
	mux.HandleFunc("/api/events", s.requireAuth(s.handleEvents))
	mux.HandleFunc("/api/cards", s.requireAuth(s.handleCards))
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

// Pages & API Handlers

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(indexHTML)
}

type convItem struct {
	ConvKey        string `json:"conv_key"`
	Kind           string `json:"kind"` // "dm" | "group"
	ID             string `json:"id"`
	Title          string `json:"title"`
	Subtitle       string `json:"subtitle,omitempty"`
	WebChatAccount string `json:"webchat_account,omitempty"`
	PlatformGroup  string `json:"platform_group,omitempty"`
}

func pickWebAccount(accounts map[string]string, fallback string) string {
	if acc := accounts["webchat"]; acc != "" {
		return acc
	}
	if acc := accounts["webui"]; acc != "" {
		return acc
	}
	return fallback
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	contacts := s.backend.Contacts()
	people, _ := contacts.ListPeople()
	groups, _ := contacts.ListGroups()
	cfg := s.backend.Config().Get()

	var convs []convItem
	for _, p := range people {
		convs = append(convs, convItem{
			ConvKey:        "dm:" + p.ID,
			Kind:           "dm",
			ID:             p.ID,
			Title:          p.Name,
			Subtitle:       p.Relation,
			WebChatAccount: pickWebAccount(p.Accounts, "user_"+p.ID),
		})
	}
	for _, g := range groups {
		convs = append(convs, convItem{
			ConvKey:       "group:" + g.ID,
			Kind:          "group",
			ID:            g.ID,
			Title:         g.Name,
			Subtitle:      "群聊",
			PlatformGroup: pickWebAccount(g.Accounts, "group_"+g.ID),
		})
	}

	var channels []comm.ChannelInfo
	if reg := s.backend.Channels(); reg != nil {
		channels = reg.ListInfo()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"agent_name":            cfg.Agent.Name,
		"data_dir":              cfg.Agent.DataDir,
		"dashboard_addr":        cfg.Dashboard.Addr,
		"auth_required":         cfg.Dashboard.Password != "",
		"channels":              channels,
		"plugins":               s.backend.ListPlugins(),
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
	var list []comm.ChannelInfo
	if reg := s.backend.Channels(); reg != nil {
		list = reg.ListInfo()
	}
	if list == nil {
		list = []comm.ChannelInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": list})
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugins":        s.backend.ListPlugins(),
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
		"plugins":        s.backend.ListPlugins(),
		"builtin_config": s.backend.Config().Get().Plugins.Builtin,
	})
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
	msgs, err := s.backend.Contacts().ReadRecentLogs(convKey, 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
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
	wc := s.backend.WebChat()
	if wc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "webchat 渠道未启用"})
		return
	}

	var req struct {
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
	if strings.TrimSpace(req.Text) == "" && strings.TrimSpace(req.ImageDataURL) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "empty message"})
		return
	}
	if strings.TrimSpace(req.SenderAccount) == "" {
		req.SenderAccount = "user_zhangsan"
	}

	contacts := s.backend.Contacts()
	person, strangerCreated, err := contacts.ResolvePerson("webchat", req.SenderAccount, req.SenderName)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	var groupID string
	convKey := strings.TrimSpace(req.ConvKey)
	if strings.HasPrefix(convKey, "group:") {
		gid := strings.TrimPrefix(convKey, "group:")
		if g, _, gErr := contacts.ResolveGroup("webchat", gid, gid); gErr == nil {
			groupID = g.ID
			convKey = "group:" + g.ID
		} else {
			groupID = gid
		}
	} else {
		convKey = "dm:" + person.ID
	}

	var segs []comm.Segment
	if strings.TrimSpace(req.Text) != "" {
		segs = append(segs, comm.Segment{Type: comm.SegText, Text: strings.TrimSpace(req.Text)})
	}
	if strings.TrimSpace(req.ImageDataURL) != "" {
		segs = append(segs, comm.Segment{Type: comm.SegImage, URL: strings.TrimSpace(req.ImageDataURL)})
	}

	msg := comm.Message{
		Channel:    wc.Name(),
		ConvKey:    convKey,
		SenderID:   person.ID,
		SenderName: person.Name,
		GroupID:    groupID,
		Segments:   segs,
		Timestamp:  time.Now(),
		PlatformRaw: map[string]any{
			"sender_account":   req.SenderAccount,
			"stranger_created": strangerCreated,
		},
	}

	if strangerCreated {
		s.backend.PublishEvent("contacts_updated", map[string]any{
			"stranger_created": true,
			"person":           person,
		})
	}

	if err := wc.SubmitInbound(context.Background(), msg); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"conv_key":         convKey,
		"person":           person,
		"stranger_created": strangerCreated,
	})
}

func (s *Server) handleIdentities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Account string `json:"account"`
		Name    string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(req.Account) == "" {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		req.Account = "guest_" + hex.EncodeToString(b)
	}
	person, created, err := s.backend.Contacts().ResolvePerson("webchat", req.Account, req.Name)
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
