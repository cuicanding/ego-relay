package relay

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

type Config struct {
	Listen            string `json:"listen"`
	DataDir           string `json:"data_dir"`
	PublicURL         string `json:"public_url"`
	JobTimeoutSeconds int    `json:"job_timeout_seconds"`
}

func DefaultConfig() Config {
	return Config{
		Listen:            "127.0.0.1:8801",
		DataDir:           "./data",
		PublicURL:         "",
		JobTimeoutSeconds: 900,
	}
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config: %w", err)
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8801"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.JobTimeoutSeconds <= 0 {
		cfg.JobTimeoutSeconds = 900
	}
	return cfg, nil
}

type AgentSpec struct {
	TokenHash string    `json:"token_hash"`
	CreatedAt time.Time `json:"created_at"`
}

type BrowserSpec struct {
	TokenHash string    `json:"token_hash"`
	CreatedAt time.Time `json:"created_at"`
}

type State struct {
	Version        int                    `json:"version"`
	AdminTokenHash string                 `json:"admin_token_hash"`
	Agents         map[string]AgentSpec   `json:"agents"`
	Browsers       map[string]BrowserSpec `json:"browsers"`
	Routes         map[string]string      `json:"routes"`
}

type BootstrapSecrets struct {
	AdminToken string            `json:"admin_token"`
	Agents     map[string]string `json:"agents"`
	Browsers   map[string]string `json:"browsers"`
	Notice     string            `json:"notice"`
}

type StateStore struct {
	mu    sync.RWMutex
	path  string
	state *State
}

type Snapshot struct {
	Agents   []string          `json:"agents"`
	Browsers []string          `json:"browsers"`
	Routes   map[string]string `json:"routes"`
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,47}$`)

func OpenState(dataDir string) (*StateStore, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "state.json")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		st, secrets, err := bootstrapState()
		if err != nil {
			return nil, err
		}
		s := &StateStore{path: path, state: st}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		secPath := filepath.Join(dataDir, "bootstrap-secrets.json")
		secBytes, err := json.MarshalIndent(secrets, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(secPath, append(secBytes, '\n'), 0o600); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parse state: %w", err)
	}
	if st.Agents == nil {
		st.Agents = map[string]AgentSpec{}
	}
	if st.Browsers == nil {
		st.Browsers = map[string]BrowserSpec{}
	}
	if st.Routes == nil {
		st.Routes = map[string]string{}
	}
	return &StateStore{path: path, state: &st}, nil
}

func bootstrapState() (*State, *BootstrapSecrets, error) {
	admTok, err := newToken("er_admin_")
	if err != nil {
		return nil, nil, err
	}
	agentToken, err := newToken("er_agent_")
	if err != nil {
		return nil, nil, err
	}
	browserToken, err := newToken("er_browser_")
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	st := &State{
		Version:        1,
		AdminTokenHash: tokenHash(admTok),
		Agents: map[string]AgentSpec{
			"agent-home": {TokenHash: tokenHash(agentToken), CreatedAt: now},
		},
		Browsers: map[string]BrowserSpec{
			"browser-win": {TokenHash: tokenHash(browserToken), CreatedAt: now},
		},
		Routes: map[string]string{"agent-home": "browser-win"},
	}
	secrets := &BootstrapSecrets{
		AdminToken: admTok,
		Agents:     map[string]string{"agent-home": agentToken},
		Browsers:   map[string]string{"browser-win": browserToken},
		Notice:     "Keep this file private. Tokens are stored only as hashes in state.json.",
	}
	return st, secrets, nil
}

func (s *StateStore) saveLocked() error {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func newToken(prefix string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func hashEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *StateStore) AdminTokenValid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return hashEqual(s.state.AdminTokenHash, tokenHash(token))
}

func (s *StateStore) AgentForToken(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	h := tokenHash(token)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, spec := range s.state.Agents {
		if hashEqual(spec.TokenHash, h) {
			return id, true
		}
	}
	return "", false
}

func (s *StateStore) BrowserForToken(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	h := tokenHash(token)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, spec := range s.state.Browsers {
		if hashEqual(spec.TokenHash, h) {
			return id, true
		}
	}
	return "", false
}

func (s *StateStore) Route(agentID string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	browserID, ok := s.state.Routes[agentID]
	return browserID, ok && browserID != ""
}

func (s *StateStore) SetRoute(agentID, browserID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.state.Agents[agentID]; !ok {
		return fmt.Errorf("unknown agent %q", agentID)
	}
	if browserID == "" {
		delete(s.state.Routes, agentID)
	} else {
		if _, ok := s.state.Browsers[browserID]; !ok {
			return fmt.Errorf("unknown browser %q", browserID)
		}
		s.state.Routes[agentID] = browserID
	}
	return s.saveLocked()
}

func (s *StateStore) CreateAgent(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("invalid agent id %q", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.state.Agents[id]; ok {
		return "", fmt.Errorf("agent %q already exists", id)
	}
	token, err := newToken("er_agent_")
	if err != nil {
		return "", err
	}
	s.state.Agents[id] = AgentSpec{TokenHash: tokenHash(token), CreatedAt: time.Now().UTC()}
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *StateStore) CreateBrowser(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("invalid browser id %q", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.state.Browsers[id]; ok {
		return "", fmt.Errorf("browser %q already exists", id)
	}
	token, err := newToken("er_browser_")
	if err != nil {
		return "", err
	}
	s.state.Browsers[id] = BrowserSpec{TokenHash: tokenHash(token), CreatedAt: time.Now().UTC()}
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *StateStore) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	agents := make([]string, 0, len(s.state.Agents))
	for id := range s.state.Agents {
		agents = append(agents, id)
	}
	browsers := make([]string, 0, len(s.state.Browsers))
	for id := range s.state.Browsers {
		browsers = append(browsers, id)
	}
	sort.Strings(agents)
	sort.Strings(browsers)
	routes := make(map[string]string, len(s.state.Routes))
	for k, v := range s.state.Routes {
		routes[k] = v
	}
	return Snapshot{Agents: agents, Browsers: browsers, Routes: routes}
}
