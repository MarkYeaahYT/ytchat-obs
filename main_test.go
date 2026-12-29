package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"yt-saweria-overlay/internal/auth"
	"yt-saweria-overlay/internal/ws"
	"yt-saweria-overlay/internal/yapper"
	"yt-saweria-overlay/internal/youtube"
)

func TestControlSetModeAndStatus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub := ws.NewHub()
	go hub.Run(ctx)

	authMgr := auth.NewManager("cid", "csec", "http://localhost:8080/auth/callback", "")
	poller := youtube.NewPoller(authMgr, hub)
	srv := httptest.NewServer(newRouter(hub, authMgr, poller))
	defer srv.Close()

	// Default mode in /api/status should be "a".
	resp, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status error: %v", err)
	}
	defer resp.Body.Close()

	var status struct {
		Mode      string  `json:"mode"`
		TTSVolume float64 `json:"ttsVolume"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode status error: %v", err)
	}
	if status.Mode != "a" || status.TTSVolume != 1.0 {
		t.Fatalf("expected default mode 'a' and volume 1.0, got %+v", status)
	}

	// Connect WebSocket client to observe set_mode broadcast.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial error: %v", err)
	}
	defer conn.Close()

	// Switch to Mode B.
	ctrlResp, err := http.Post(srv.URL+"/api/control", "application/json", bytes.NewBufferString(`{"action":"set_mode","mode":"b"}`))
	if err != nil {
		t.Fatalf("POST /api/control error: %v", err)
	}
	ctrlResp.Body.Close()
	if ctrlResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for mode b, got %d", ctrlResp.StatusCode)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws ReadMessage error: %v", err)
	}
	var ev ws.Event
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatalf("unmarshal ws event error: %v", err)
	}
	if ev.Type != "control" || ev.Action != "set_mode" || ev.Mode != "b" {
		t.Fatalf("unexpected ws event: %+v", ev)
	}

	// Invalid mode should return 400 Bad Request and keep mode "b".
	badResp, err := http.Post(srv.URL+"/api/control", "application/json", bytes.NewBufferString(`{"action":"set_mode","mode":"z"}`))
	if err != nil {
		t.Fatalf("POST invalid mode error: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d", badResp.StatusCode)
	}

	resp2, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status error: %v", err)
	}
	defer resp2.Body.Close()
	var status2 struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&status2); err != nil {
		t.Fatalf("decode status2 error: %v", err)
	}
	if status2.Mode != "b" {
		t.Fatalf("expected persisted mode 'b', got %q", status2.Mode)
	}

	// Update TTS volume to 0.35.
	volResp, err := http.Post(srv.URL+"/api/control", "application/json", bytes.NewBufferString(`{"action":"tts_volume","volume":0.35}`))
	if err != nil {
		t.Fatalf("POST tts_volume error: %v", err)
	}
	volResp.Body.Close()
	if volResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for tts_volume, got %d", volResp.StatusCode)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, volPayload, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws ReadMessage volume error: %v", err)
	}
	var volEv ws.Event
	if err := json.Unmarshal(volPayload, &volEv); err != nil {
		t.Fatalf("unmarshal volume event error: %v", err)
	}
	if volEv.Action != "tts_volume" || volEv.Volume == nil || *volEv.Volume != 0.35 {
		t.Fatalf("unexpected volume ws event: %+v", volEv)
	}

	// Out-of-range volume should return 400 Bad Request.
	badVolResp, err := http.Post(srv.URL+"/api/control", "application/json", bytes.NewBufferString(`{"action":"tts_volume","volume":1.5}`))
	if err != nil {
		t.Fatalf("POST invalid volume error: %v", err)
	}
	badVolResp.Body.Close()
	if badVolResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid volume, got %d", badVolResp.StatusCode)
	}
}

func TestIsExposeLANEnabled(t *testing.T) {
	t.Setenv("EXPOSE_LAN", "")
	t.Setenv("HOST", "")
	if isExposeLANEnabled(false) {
		t.Fatal("expected LAN exposure disabled by default")
	}
	if !isExposeLANEnabled(true) {
		t.Fatal("expected LAN exposure enabled with -lan flag")
	}

	t.Setenv("EXPOSE_LAN", "true")
	if !isExposeLANEnabled(false) {
		t.Fatal("expected LAN exposure enabled when EXPOSE_LAN=true")
	}

	t.Setenv("EXPOSE_LAN", "")
	t.Setenv("HOST", "0.0.0.0")
	if !isExposeLANEnabled(false) {
		t.Fatal("expected LAN exposure enabled when HOST=0.0.0.0")
	}
}

func TestRecentVideoStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recent_videos.json")
	store := newRecentVideoStore(path, 3)

	store.add("vid-1")
	store.add("vid-2")
	store.add("vid-3")
	store.add("vid-2") // deduplicate and move to front
	store.add("vid-4") // exceed max=3 -> drops vid-1

	reloaded := newRecentVideoStore(path, 3)
	got := reloaded.list()
	want := []string{"vid-4", "vid-2", "vid-3"}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}

	reloaded.remove("vid-2")
	if got := reloaded.list(); len(got) != 2 || got[0] != "vid-4" || got[1] != "vid-3" {
		t.Fatalf("unexpected list after remove: %v", got)
	}

	reloaded.remove("")
	if got := reloaded.list(); len(got) != 0 {
		t.Fatalf("expected empty list after clear, got %v", got)
	}
}

func TestUpsertDotEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := dir + "/.env"

	if envFileExists(envPath) {
		t.Fatal("expected .env not to exist yet")
	}

	err := upsertDotEnv(envPath, map[string]string{
		"GOOGLE_CLIENT_ID":     "cid-123",
		"GOOGLE_CLIENT_SECRET": "csec-456",
		"GEMINI_API_KEY":       "gem-789",
	}, "8080")
	if err != nil {
		t.Fatalf("upsertDotEnv create error: %v", err)
	}
	if !envFileExists(envPath) {
		t.Fatal("expected .env to exist after upsertDotEnv")
	}

	// Update only GEMINI_MODEL and verify existing keys remain intact.
	err = upsertDotEnv(envPath, map[string]string{
		"GEMINI_MODEL": "gemini-3.5-flash-lite",
	}, "8080")
	if err != nil {
		t.Fatalf("upsertDotEnv update error: %v", err)
	}

	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GEMINI_MODEL", "")
	loadDotEnv(envPath)

	if got := os.Getenv("GOOGLE_CLIENT_ID"); got != "cid-123" {
		t.Fatalf("expected GOOGLE_CLIENT_ID=cid-123, got %q", got)
	}
	if got := os.Getenv("GEMINI_API_KEY"); got != "gem-789" {
		t.Fatalf("expected GEMINI_API_KEY=gem-789, got %q", got)
	}
	if got := os.Getenv("GEMINI_MODEL"); got != "gemini-3.5-flash-lite" {
		t.Fatalf("expected GEMINI_MODEL=gemini-3.5-flash-lite, got %q", got)
	}
}

func TestYapperAPITriggerAndConfig(t *testing.T) {
	prevEnv := dotEnvPath
	dotEnvPath = t.TempDir() + "/.env"
	defer func() { dotEnvPath = prevEnv }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub := ws.NewHub()
	go hub.Run(ctx)

	authMgr := auth.NewManager("", "", "http://localhost:8080/auth/callback", "")
	poller := youtube.NewPoller(authMgr, hub)
	yapperMgr := yapper.New(hub, "", "")

	srv := httptest.NewServer(newRouterWithYapper(hub, authMgr, poller, yapperMgr))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("failed to dial ws: %v", err)
	}
	defer conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	cfgResp, err := http.Post(srv.URL+"/api/yapper/config", "application/json", bytes.NewBufferString(`{"enabled":true,"idleSeconds":30,"source":"local","category":"gaming"}`))
	if err != nil {
		t.Fatalf("POST /api/yapper/config error: %v", err)
	}
	cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for yapper config, got %d", cfgResp.StatusCode)
	}

	trigResp, err := http.Post(srv.URL+"/api/yapper/trigger", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/yapper/trigger error: %v", err)
	}
	trigResp.Body.Close()
	if trigResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for yapper trigger, got %d", trigResp.StatusCode)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws ReadMessage error: %v", err)
	}
	var ev ws.Event
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if ev.Author != yapper.AuthorName || ev.Type != "chat" || ev.Message == "" {
		t.Fatalf("unexpected yapper ws event: %+v", ev)
	}
}
