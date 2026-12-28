package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const YouTubeReadOnlyScope = "https://www.googleapis.com/auth/youtube.readonly"

// Status describes the current OAuth2 configuration and authentication state.
type Status struct {
	Configured      bool   `json:"configured"`
	Authenticated   bool   `json:"authenticated"`
	HasRefreshToken bool   `json:"hasRefreshToken"`
	Expiry          string `json:"expiry,omitempty"`
}

// Manager handles Google OAuth2 authentication and token.json persistence.
type Manager struct {
	mu        sync.RWMutex
	config    *oauth2.Config
	tokenFile string
	token     *oauth2.Token
	states    map[string]time.Time
	onAuth    func()
}

// NewManager creates an OAuth2 Manager and loads any persisted token from tokenFile.
func NewManager(clientID, clientSecret, redirectURL, tokenFile string) *Manager {
	cfg := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{YouTubeReadOnlyScope},
		Endpoint:     google.Endpoint,
	}

	m := &Manager{
		config:    cfg,
		tokenFile: tokenFile,
		states:    make(map[string]time.Time),
	}
	_ = m.loadToken()
	return m
}

// SetOnAuth registers a callback invoked whenever a new OAuth token is stored.
func (m *Manager) SetOnAuth(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onAuth = fn
}

// IsConfigured reports whether Google OAuth client credentials are present.
func (m *Manager) IsConfigured() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config.ClientID != "" && m.config.ClientSecret != ""
}

// SetCredentials updates Google OAuth client credentials at runtime.
func (m *Manager) SetCredentials(clientID, clientSecret string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.config.ClientID = clientID
	m.config.ClientSecret = clientSecret
}

// Status returns the current authentication status.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()

	st := Status{
		Configured: m.config.ClientID != "" && m.config.ClientSecret != "",
	}
	if m.token != nil && m.token.AccessToken != "" {
		st.Authenticated = true
		st.HasRefreshToken = m.token.RefreshToken != ""
		if !m.token.Expiry.IsZero() {
			st.Expiry = m.token.Expiry.UTC().Format(time.RFC3339)
		}
	}
	return st
}

// HandleLogin initiates the Google OAuth2 authorization code flow.
func (m *Manager) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !m.IsConfigured() {
		http.Error(w, "GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET are not configured in .env", http.StatusInternalServerError)
		return
	}

	state, err := randomState()
	if err != nil {
		http.Error(w, "failed to generate OAuth state", http.StatusInternalServerError)
		return
	}

	m.mu.Lock()
	now := time.Now()
	for k, exp := range m.states {
		if now.After(exp) {
			delete(m.states, k)
		}
	}
	m.states[state] = now.Add(10 * time.Minute)
	m.mu.Unlock()

	url := m.config.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// HandleCallback processes the OAuth2 redirect, exchanges the code, and saves token.json.
func (m *Manager) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		http.Redirect(w, r, "/admin?auth=error&reason="+errParam, http.StatusTemporaryRedirect)
		return
	}

	state := r.URL.Query().Get("state")
	if !m.consumeState(state) {
		http.Error(w, "invalid or expired OAuth state", http.StatusBadRequest)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return
	}

	tok, err := m.config.Exchange(r.Context(), code)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to exchange OAuth code: %v", err), http.StatusBadGateway)
		return
	}

	if err := m.saveToken(tok); err != nil {
		http.Error(w, fmt.Sprintf("failed to persist token: %v", err), http.StatusInternalServerError)
		return
	}

	m.mu.RLock()
	cb := m.onAuth
	m.mu.RUnlock()
	if cb != nil {
		cb()
	}

	http.Redirect(w, r, "/admin?auth=success", http.StatusTemporaryRedirect)
}

// HandleLogout clears the stored OAuth2 token from memory and disk.
func (m *Manager) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	m.mu.Lock()
	m.token = nil
	tokenFile := m.tokenFile
	m.mu.Unlock()

	if tokenFile != "" {
		_ = os.Remove(tokenFile)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

// Client returns an HTTP client configured with auto-refreshing OAuth2 credentials.
func (m *Manager) Client(ctx context.Context) (*http.Client, bool) {
	m.mu.RLock()
	tok := m.token
	m.mu.RUnlock()

	if tok == nil || tok.AccessToken == "" {
		return nil, false
	}

	base := m.config.TokenSource(ctx, tok)
	persisting := oauth2.ReuseTokenSource(tok, &persistingTokenSource{
		base:    base,
		manager: m,
		current: tok,
	})
	return oauth2.NewClient(ctx, persisting), true
}

type persistingTokenSource struct {
	mu      sync.Mutex
	base    oauth2.TokenSource
	manager *Manager
	current *oauth2.Token
}

func (p *persistingTokenSource) Token() (*oauth2.Token, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	tok, err := p.base.Token()
	if err != nil {
		return nil, err
	}
	if p.current == nil || tok.AccessToken != p.current.AccessToken {
		if tok.RefreshToken == "" && p.current != nil {
			tok.RefreshToken = p.current.RefreshToken
		}
		p.current = tok
		_ = p.manager.saveToken(tok)
	}
	return tok, nil
}

func (m *Manager) consumeState(state string) bool {
	if state == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.states[state]
	if !ok {
		return false
	}
	delete(m.states, state)
	return time.Now().Before(exp)
}

func (m *Manager) loadToken() error {
	if m.tokenFile == "" {
		return nil
	}
	data, err := os.ReadFile(m.tokenFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var tok oauth2.Token
	if err := json.Unmarshal(data, &tok); err != nil {
		return err
	}
	m.mu.Lock()
	m.token = &tok
	m.mu.Unlock()
	return nil
}

func (m *Manager) saveToken(tok *oauth2.Token) error {
	m.mu.Lock()
	m.token = tok
	tokenFile := m.tokenFile
	m.mu.Unlock()

	if tokenFile == "" {
		return nil
	}
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(tokenFile, data, 0600)
}

func randomState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
