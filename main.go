package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"yt-saweria-overlay/internal/auth"
	"yt-saweria-overlay/internal/ws"
	"yt-saweria-overlay/internal/youtube"
)

//go:embed web
var embeddedWeb embed.FS

func main() {
	loadDotEnv(".env")

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	clientID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))
	redirectURL := fmt.Sprintf("http://localhost:%s/auth/callback", port)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub := ws.NewHub()
	go hub.Run(ctx)

	authMgr := auth.NewManager(clientID, clientSecret, redirectURL, "token.json")
	poller := youtube.NewPoller(authMgr, hub)
	authMgr.SetOnAuth(poller.Wake)

	go poller.Run(ctx)

	mux := newRouter(hub, authMgr, poller)

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("OBS Overlay : http://localhost:%s/", port)
		log.Printf("Admin Panel : http://localhost:%s/admin", port)
		if !authMgr.IsConfigured() {
			log.Printf("WARNING: GOOGLE_CLIENT_ID / GOOGLE_CLIENT_SECRET not set. Copy .env.example to .env and fill credentials.")
		}
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down gracefully...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("server shutdown error: %v", err)
	}
}

func newRouter(hub *ws.Hub, authMgr *auth.Manager, poller *youtube.Poller) http.Handler {
	mux := http.NewServeMux()

	// WebSocket endpoint for OBS overlay & admin
	mux.HandleFunc("GET /ws", hub.ServeWS)

	// Google OAuth 2.0 endpoints
	mux.HandleFunc("GET /auth/login", authMgr.HandleLogin)
	mux.HandleFunc("GET /auth/callback", authMgr.HandleCallback)
	mux.HandleFunc("POST /auth/logout", authMgr.HandleLogout)

	// Admin & control API endpoints
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"auth":      authMgr.Status(),
			"poller":    poller.State(),
			"wsClients": hub.ClientCount(),
		})
	})

	mux.HandleFunc("POST /api/test-alert", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Type    string `json:"type"`
			Author  string `json:"author"`
			Message string `json:"message"`
			Amount  string `json:"amount"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		if req.Type == "" {
			req.Type = "superchat"
		}
		if req.Author == "" {
			req.Author = "Budi_Santoso"
		}
		if req.Message == "" {
			req.Message = "Semangat terus bang live streamingnya! Ini pesan tes overlay Saweria."
		}
		if req.Type == "superchat" && req.Amount == "" {
			req.Amount = "Rp50.000"
		}

		ev := ws.Event{
			Type:      req.Type,
			ID:        fmt.Sprintf("test-%d", time.Now().UnixNano()),
			Author:    req.Author,
			Message:   req.Message,
			Amount:    req.Amount,
			TierColor: "#ffb300",
			IsMember:  req.Type == "membership",
		}
		if err := hub.BroadcastEvent(ev); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev})
	})

	mux.HandleFunc("POST /api/control", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action  string `json:"action"`
			Enabled *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action == "" {
			http.Error(w, "invalid control payload", http.StatusBadRequest)
			return
		}
		ev := ws.Event{
			Type:    "control",
			Action:  req.Action,
			Enabled: req.Enabled,
		}
		if err := hub.BroadcastEvent(ev); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/video-id", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			VideoID string `json:"videoId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}
		extracted := poller.SetManualVideoID(req.VideoID)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"videoId": extracted,
		})
	})

	// Admin UI
	adminFS := resolveWebFS("web/admin")
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, adminFS, "index.html")
	})
	mux.Handle("GET /admin/", http.StripPrefix("/admin/", http.FileServerFS(adminFS)))

	// OBS Overlay UI
	overlayFS := resolveWebFS("web/overlay")
	mux.Handle("GET /", http.FileServerFS(overlayFS))

	return mux
}

func resolveWebFS(dir string) fs.FS {
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return os.DirFS(dir)
	}
	sub, err := fs.Sub(embeddedWeb, dir)
	if err != nil {
		log.Fatalf("failed to load embedded %s: %v", dir, err)
	}
	return sub
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"'`)
		if key != "" && os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
}
