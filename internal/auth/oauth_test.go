package auth

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestManagerTokenPersistenceAndLogout(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token.json")
	mgr := NewManager("client-id", "client-secret", "http://localhost:8080/auth/callback", tokenPath)

	if !mgr.IsConfigured() {
		t.Fatal("expected manager to be configured")
	}
	if mgr.Status().Authenticated {
		t.Fatal("expected unauthenticated initially")
	}

	tok := &oauth2.Token{
		AccessToken:  "access-123",
		RefreshToken: "refresh-456",
		Expiry:       time.Now().Add(time.Hour),
	}
	if err := mgr.saveToken(tok); err != nil {
		t.Fatalf("saveToken failed: %v", err)
	}

	// Reload from disk with a new Manager instance.
	mgr2 := NewManager("client-id", "client-secret", "http://localhost:8080/auth/callback", tokenPath)
	st := mgr2.Status()
	if !st.Authenticated || !st.HasRefreshToken {
		t.Fatalf("expected persisted token to load, got %+v", st)
	}

	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	rec := httptest.NewRecorder()
	mgr2.HandleLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", rec.Code)
	}
	if mgr2.Status().Authenticated {
		t.Fatal("expected unauthenticated after logout")
	}
}

func TestHandleLoginRedirect(t *testing.T) {
	mgr := NewManager("client-id", "client-secret", "http://localhost:8080/auth/callback", "")
	req := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
	rec := httptest.NewRecorder()
	mgr.HandleLogin(rec, req)

	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("expected 307 redirect, got %d", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "accounts.google.com") || !strings.Contains(loc, "youtube.readonly") {
		t.Fatalf("unexpected OAuth redirect location: %s", loc)
	}
}
