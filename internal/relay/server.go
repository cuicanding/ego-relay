package relay

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

//go:embed static
var staticFS embed.FS

const sessionCookie = "ego_relay_session"

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: map[string]time.Time{}}
}

func (s *sessionStore) Create() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Printf("session random: %v", err)
	}
	id := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	s.sessions[id] = time.Now().Add(7 * 24 * time.Hour)
	s.mu.Unlock()
	return id
}

func (s *sessionStore) Valid(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[id]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.sessions, id)
		return false
	}
	return true
}

func (s *sessionStore) Delete(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

type Relay struct {
	cfg      Config
	state    *StateStore
	hub      *Hub
	sessions *sessionStore
	mux      *http.ServeMux
	upgrader websocket.Upgrader
}

func NewRelay(cfg Config) (*Relay, error) {
	state, err := OpenState(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	hub := NewHub(state, time.Duration(cfg.JobTimeoutSeconds)*time.Second)
	r := &Relay{
		cfg:      cfg,
		state:    state,
		hub:      hub,
		sessions: newSessionStore(),
		mux:      http.NewServeMux(),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  16 << 10,
			WriteBufferSize: 16 << 10,
		},
	}
	r.routes()
	return r, nil
}

func (r *Relay) Handle() http.Handler { return r.mux }

func (r *Relay) Shutdown() { r.hub.Shutdown() }

func (r *Relay) routes() {
	r.mux.HandleFunc("GET /healthz", r.handleHealth)
	r.mux.HandleFunc("GET /{$}", r.handleIndex)
	r.mux.HandleFunc("GET /assets/app.js", r.handleAsset("app.js", "text/javascript; charset=utf-8"))
	r.mux.HandleFunc("GET /assets/style.css", r.handleAsset("style.css", "text/css; charset=utf-8"))
	r.mux.HandleFunc("GET /favicon.svg", r.handleAsset("favicon.svg", "image/svg+xml"))

	r.mux.HandleFunc("POST /api/login", r.handleLogin)
	r.mux.HandleFunc("POST /api/logout", r.handleLogout)
	r.mux.HandleFunc("GET /api/session", r.handleSession)
	r.mux.HandleFunc("GET /api/admin/state", r.requireAdmin(r.handleAdminState))
	r.mux.HandleFunc("POST /api/admin/routes", r.requireAdmin(r.handleSetRoute))
	r.mux.HandleFunc("POST /api/admin/agents", r.requireAdmin(r.handleCreateAgent))
	r.mux.HandleFunc("POST /api/admin/browsers", r.requireAdmin(r.handleCreateBrowser))

	r.mux.HandleFunc("GET /ws/connector", r.handleWSConnector)
	r.mux.HandleFunc("GET /ws/agent", r.handleWSAgent)
	r.mux.HandleFunc("GET /ws/viewer", r.handleWSViewer)
}

func (r *Relay) handleHealth(w http.ResponseWriter, _ *http.Request) {
	r.hub.mu.Lock()
	browsers := len(r.hub.browsers)
	agents := len(r.hub.agents)
	r.hub.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"version":  "0.2.0",
		"browsers": browsers,
		"agents":   agents,
		"time":     time.Now().UTC(),
	})
}

func (r *Relay) handleIndex(w http.ResponseWriter, _ *http.Request) {
	r.serveStatic(w, "static/index.html", "text/html; charset=utf-8")
}

func (r *Relay) handleAsset(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		r.serveStatic(w, "static/"+name, contentType)
	}
}

func (r *Relay) serveStatic(w http.ResponseWriter, name, contentType string) {
	b, err := staticFS.ReadFile(name)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = w.Write(b)
}

func bearerToken(req *http.Request) string {
	h := strings.TrimSpace(req.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func (r *Relay) isAdmin(req *http.Request) bool {
	if tok := bearerToken(req); tok != "" && r.state.AdminTokenValid(tok) {
		return true
	}
	c, err := req.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	return r.sessions.Valid(c.Value)
}

func sameOrigin(req *http.Request) bool {
	origin := req.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, req.Host)
}

func (r *Relay) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !r.isAdmin(req) {
			writeError(w, http.StatusUnauthorized, "请先登录")
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead && !sameOrigin(req) {
			writeError(w, http.StatusForbidden, "跨站请求被拒绝")
			return
		}
		next(w, req)
	}
}

func (r *Relay) handleLogin(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(w, req, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !r.state.AdminTokenValid(body.Token) {
		time.Sleep(200 * time.Millisecond)
		writeError(w, http.StatusUnauthorized, "管理口令无效")
		return
	}
	id := r.sessions.Create()
	secure := req.TLS != nil || strings.EqualFold(req.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    id,
		Path:     "/",
		MaxAge:   7 * 24 * 3600,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

func (r *Relay) handleLogout(w http.ResponseWriter, req *http.Request) {
	if c, err := req.Cookie(sessionCookie); err == nil {
		r.sessions.Delete(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}

func (r *Relay) handleSession(w http.ResponseWriter, req *http.Request) {
	if !r.isAdmin(req) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"authenticated": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

type agentView struct {
	ID          string `json:"id"`
	Online      bool   `json:"online"`
	Connections int    `json:"connections"`
	ActiveJobs  int    `json:"active_jobs"`
	LastSeen    string `json:"last_seen,omitempty"`
	Route       string `json:"route,omitempty"`
}

type browserView struct {
	ID               string   `json:"id"`
	Online           bool     `json:"online"`
	Hostname         string   `json:"hostname,omitempty"`
	OS               string   `json:"os,omitempty"`
	Arch             string   `json:"arch,omitempty"`
	ConnectorVersion string   `json:"connector_version,omitempty"`
	EgoVersion       string   `json:"ego_version,omitempty"`
	FileRoot         string   `json:"file_root,omitempty"`
	Capabilities     []string `json:"capabilities,omitempty"`
	ConnectedAt      string   `json:"connected_at,omitempty"`
	LastSeen         string   `json:"last_seen,omitempty"`
	ActiveJob        string   `json:"active_job,omitempty"`
}

type stateView struct {
	PublicURL string            `json:"public_url"`
	Version   string            `json:"version"`
	Agents    []agentView       `json:"agents"`
	Browsers  []browserView     `json:"browsers"`
	Routes    map[string]string `json:"routes"`
	Running   []JobRecord       `json:"running"`
	Recent    []JobRecord       `json:"recent"`
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (r *Relay) stateView(req *http.Request) stateView {
	snap := r.state.Snapshot()
	rt := r.hub.Snapshot()
	publicURL := strings.TrimRight(r.cfg.PublicURL, "/")
	if publicURL == "" {
		scheme := "http"
		if req.TLS != nil || strings.EqualFold(req.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		publicURL = scheme + "://" + req.Host
	}
	out := stateView{
		PublicURL: publicURL,
		Version:   "0.2.0",
		Agents:    make([]agentView, 0, len(snap.Agents)),
		Browsers:  make([]browserView, 0, len(snap.Browsers)),
		Routes:    snap.Routes,
		Running:   rt.Running,
		Recent:    rt.Recent,
	}
	if out.Running == nil {
		out.Running = []JobRecord{}
	}
	if out.Recent == nil {
		out.Recent = []JobRecord{}
	}
	for _, id := range snap.Agents {
		av := agentView{ID: id, Route: snap.Routes[id]}
		if ar, ok := rt.Agents[id]; ok {
			av.Online = ar.Online
			av.Connections = ar.Connections
			av.ActiveJobs = ar.ActiveJobs
			av.LastSeen = fmtTime(ar.LastSeen)
		}
		out.Agents = append(out.Agents, av)
	}
	for _, id := range snap.Browsers {
		bv := browserView{ID: id}
		if br, ok := rt.Browsers[id]; ok {
			bv.Online = br.Online
			bv.Hostname = br.Hostname
			bv.OS = br.OS
			bv.Arch = br.Arch
			bv.ConnectorVersion = br.ConnectorVersion
			bv.EgoVersion = br.EgoVersion
			bv.FileRoot = br.FileRoot
			bv.Capabilities = br.Capabilities
			bv.ConnectedAt = fmtTime(br.ConnectedAt)
			bv.LastSeen = fmtTime(br.LastSeen)
			bv.ActiveJob = br.ActiveJob
		}
		out.Browsers = append(out.Browsers, bv)
	}
	return out
}

func (r *Relay) handleAdminState(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, http.StatusOK, r.stateView(req))
}

func (r *Relay) handleSetRoute(w http.ResponseWriter, req *http.Request) {
	var body struct {
		AgentID   string `json:"agent_id"`
		BrowserID string `json:"browser_id"`
	}
	if err := decodeJSON(w, req, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := r.state.SetRoute(body.AgentID, body.BrowserID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, r.stateView(req))
}

func (r *Relay) handleCreateAgent(w http.ResponseWriter, req *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(w, req, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	token, err := r.state.CreateAgent(body.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": body.ID, "token": token})
}

func (r *Relay) handleCreateBrowser(w http.ResponseWriter, req *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(w, req, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	token, err := r.state.CreateBrowser(body.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": body.ID, "token": token})
}

func (r *Relay) handleWSConnector(w http.ResponseWriter, req *http.Request) {
	tok := bearerToken(req)
	browserID, ok := r.state.BrowserForToken(tok)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ws, err := r.upgrader.Upgrade(w, req, nil)
	if err != nil {
		log.Printf("connector upgrade: %v", err)
		return
	}
	r.hub.ServeConnector(ws, browserID)
}

func (r *Relay) handleWSAgent(w http.ResponseWriter, req *http.Request) {
	tok := bearerToken(req)
	agentID, ok := r.state.AgentForToken(tok)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ws, err := r.upgrader.Upgrade(w, req, nil)
	if err != nil {
		log.Printf("agent upgrade: %v", err)
		return
	}
	r.hub.ServeAgent(ws, agentID)
}

func (r *Relay) handleWSViewer(w http.ResponseWriter, req *http.Request) {
	if !r.isAdmin(req) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !sameOrigin(req) {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	browserID := strings.TrimSpace(req.URL.Query().Get("browser"))
	if browserID == "" {
		http.Error(w, "browser is required", http.StatusBadRequest)
		return
	}
	space := strings.TrimSpace(req.URL.Query().Get("space"))
	ws, err := r.upgrader.Upgrade(w, req, nil)
	if err != nil {
		log.Printf("viewer upgrade: %v", err)
		return
	}
	r.hub.ServeViewer(ws, browserID, space)
}

func decodeJSON(w http.ResponseWriter, req *http.Request, v any) error {
	req.Body = http.MaxBytesReader(w, req.Body, 1<<20)
	dec := json.NewDecoder(req.Body)
	if err := dec.Decode(v); err != nil {
		if err == io.EOF {
			return fmt.Errorf("request body is empty")
		}
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (r *Relay) ListenAndServe(ctx context.Context) error {
	srv := &http.Server{
		Addr:              r.cfg.Listen,
		Handler:           r.mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		log.Printf("ego-relay listening on %s (public %s)", r.cfg.Listen, r.cfg.PublicURL)
		errc <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.Shutdown()
		_ = srv.Shutdown(shutdownCtx)
		return nil
	case err := <-errc:
		return err
	}
}
