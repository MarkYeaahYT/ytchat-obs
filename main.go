package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"yt-saweria-overlay/internal/auth"
	"yt-saweria-overlay/internal/tts"
	"yt-saweria-overlay/internal/ws"
	"yt-saweria-overlay/internal/yapper"
	"yt-saweria-overlay/internal/youtube"
)

//go:embed web
var embeddedWeb embed.FS

var dotEnvPath = ".env"

// NetworkInfo describes how the server is exposed on localhost or the local LAN.
type NetworkInfo struct {
	Exposed bool     `json:"exposed"`
	Host    string   `json:"host"`
	Port    string   `json:"port"`
	LANURLs []string `json:"lanUrls"`
}

func main() {
	lanFlag := flag.Bool("lan", false, "Expose server on local LAN (0.0.0.0) so other computers on the same network can access it")
	flag.Parse()

	loadDotEnv(dotEnvPath)

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	exposeLAN := isExposeLANEnabled(*lanFlag)
	bindHost := "127.0.0.1"
	if exposeLAN {
		bindHost = "0.0.0.0"
	}
	netInfo := buildNetworkInfo(exposeLAN, bindHost, port)

	clientID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))
	geminiAPIKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	geminiModel := strings.TrimSpace(os.Getenv("GEMINI_MODEL"))
	redirectURL := fmt.Sprintf("http://localhost:%s/auth/callback", port)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub := ws.NewHub()
	go hub.Run(ctx)

	authMgr := auth.NewManager(clientID, clientSecret, redirectURL, "token.json")
	poller := youtube.NewPoller(authMgr, hub)
	yapperMgr := yapper.New(hub, geminiAPIKey, geminiModel)
	applyYapperEnvConfig(yapperMgr)

	authMgr.SetOnAuth(poller.Wake)
	poller.SetActivitySink(yapperMgr)

	go poller.Run(ctx)
	go yapperMgr.Run(ctx)

	mux := newRouterWithYapper(hub, authMgr, poller, yapperMgr, netInfo)

	srv := &http.Server{
		Addr:              bindHost + ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("OBS Overlay : http://localhost:%s/", port)
		log.Printf("Admin Panel : http://localhost:%s/admin", port)
		if netInfo.Exposed {
			log.Printf("LAN Mode    : ENABLED (listening on %s:%s)", bindHost, port)
			for _, u := range netInfo.LANURLs {
				log.Printf("LAN Access  : %s  |  Admin: %sadmin", u, u)
			}
		} else {
			log.Printf("LAN Mode    : DISABLED (localhost only; set EXPOSE_LAN=true or pass -lan to expose)")
		}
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

func isExposeLANEnabled(lanFlag bool) bool {
	if lanFlag {
		return true
	}
	val := strings.ToLower(strings.TrimSpace(os.Getenv("EXPOSE_LAN")))
	if val == "1" || val == "true" || val == "yes" || val == "on" {
		return true
	}
	return strings.TrimSpace(os.Getenv("HOST")) == "0.0.0.0"
}

func buildNetworkInfo(exposed bool, host, port string) NetworkInfo {
	info := NetworkInfo{
		Exposed: exposed,
		Host:    host,
		Port:    port,
		LANURLs: []string{},
	}
	if !exposed {
		return info
	}
	for _, ip := range getLocalLANIPs() {
		info.LANURLs = append(info.LANURLs, fmt.Sprintf("http://%s:%s/", ip, port))
	}
	return info
}

func getLocalLANIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var ips []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			s := ip4.String()
			if _, exists := seen[s]; !exists {
				seen[s] = struct{}{}
				ips = append(ips, s)
			}
		}
	}
	return ips
}

func isValidDisplayMode(mode string) bool {
	return mode == "a" || mode == "b" || mode == "c"
}

func newRouter(hub *ws.Hub, authMgr *auth.Manager, poller *youtube.Poller, netInfos ...NetworkInfo) http.Handler {
	return newRouterWithYapper(hub, authMgr, poller, nil, netInfos...)
}

func newRouterWithYapper(hub *ws.Hub, authMgr *auth.Manager, poller *youtube.Poller, yapperMgr *yapper.Yapper, netInfos ...NetworkInfo) http.Handler {
	mux := http.NewServeMux()

	netInfo := NetworkInfo{Host: "127.0.0.1", Port: "8080", LANURLs: []string{}}
	if len(netInfos) > 0 {
		netInfo = netInfos[0]
	}

	var modeMu sync.RWMutex
	bootID := fmt.Sprintf("%d", time.Now().UnixNano())
	displayMode := "a"
	ttsVolume := 1.0
	recentVideos := newRecentVideoStore("recent_videos.json", 8)
	getMode := func() string {
		modeMu.RLock()
		defer modeMu.RUnlock()
		return displayMode
	}
	setMode := func(m string) {
		modeMu.Lock()
		displayMode = m
		modeMu.Unlock()
	}
	getVolume := func() float64 {
		modeMu.RLock()
		defer modeMu.RUnlock()
		return ttsVolume
	}
	setVolume := func(v float64) {
		modeMu.Lock()
		ttsVolume = v
		modeMu.Unlock()
	}

	// WebSocket endpoint for OBS overlay & admin
	mux.HandleFunc("GET /ws", hub.ServeWS)

	// Google OAuth 2.0 endpoints
	mux.HandleFunc("GET /auth/login", authMgr.HandleLogin)
	mux.HandleFunc("GET /auth/callback", authMgr.HandleCallback)
	mux.HandleFunc("POST /auth/logout", authMgr.HandleLogout)

	// Admin & control API endpoints
	mux.HandleFunc("GET /api/tts", func(w http.ResponseWriter, r *http.Request) {
		text := strings.TrimSpace(r.URL.Query().Get("text"))
		if text == "" {
			http.Error(w, "missing text", http.StatusBadRequest)
			return
		}
		wav, err := tts.SynthesizeWAV(r.Context(), text)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(wav)
	})

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		payload := map[string]any{
			"auth":      authMgr.Status(),
			"poller":    poller.State(),
			"wsClients": hub.ClientCount(),
			"bootId":              bootID,
			"mode":                getMode(),
			"ttsVolume":           getVolume(),
			"ttsBackendSupported": tts.IsSupported(),
			"recentVideoIds":      recentVideos.list(),
			"network":             netInfo,
			"envExists": envFileExists(dotEnvPath),
		}
		if yapperMgr != nil {
			payload["yapper"] = yapperMgr.Status()
		}
		writeJSON(w, http.StatusOK, payload)
	})

	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GoogleClientID     string `json:"googleClientId"`
			GoogleClientSecret string `json:"googleClientSecret"`
			GeminiAPIKey       string `json:"geminiApiKey"`
			GeminiModel        string `json:"geminiModel"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}

		updates := map[string]string{}
		if v := strings.TrimSpace(req.GoogleClientID); v != "" {
			updates["GOOGLE_CLIENT_ID"] = v
		}
		if v := strings.TrimSpace(req.GoogleClientSecret); v != "" {
			updates["GOOGLE_CLIENT_SECRET"] = v
		}
		if v := strings.TrimSpace(req.GeminiAPIKey); v != "" {
			updates["GEMINI_API_KEY"] = v
		}
		if v := strings.TrimSpace(req.GeminiModel); v != "" {
			updates["GEMINI_MODEL"] = v
		}
		if len(updates) == 0 {
			http.Error(w, "isi minimal satu field konfigurasi", http.StatusBadRequest)
			return
		}

		if err := upsertDotEnv(dotEnvPath, updates, netInfo.Port); err != nil {
			http.Error(w, fmt.Sprintf("gagal menyimpan .env: %v", err), http.StatusInternalServerError)
			return
		}

		for k, v := range updates {
			_ = os.Setenv(k, v)
		}

		effCID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
		effCSec := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))
		if effCID != "" || effCSec != "" {
			authMgr.SetCredentials(effCID, effCSec)
		}
		if yapperMgr != nil {
			yapperMgr.SetGeminiConfig(os.Getenv("GEMINI_API_KEY"), os.Getenv("GEMINI_MODEL"))
		}

		resp := map[string]any{
			"ok":        true,
			"envExists": envFileExists(dotEnvPath),
			"auth":      authMgr.Status(),
		}
		if yapperMgr != nil {
			resp["yapper"] = yapperMgr.Status()
		}
		writeJSON(w, http.StatusOK, resp)
	})

	if yapperMgr != nil {
		mux.HandleFunc("POST /api/yapper/config", func(w http.ResponseWriter, r *http.Request) {
			var cfg yapper.Config
			if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
				http.Error(w, "invalid JSON payload", http.StatusBadRequest)
				return
			}
			st := yapperMgr.UpdateConfig(cfg)
			yapperUpdates := map[string]string{
				"YAPPER_ENABLED":      strconv.FormatBool(st.Enabled),
				"YAPPER_IDLE_SECONDS": strconv.Itoa(st.IdleSeconds),
				"YAPPER_SOURCE":       st.Source,
				"YAPPER_CATEGORY":     st.Category,
			}
			if err := upsertDotEnv(dotEnvPath, yapperUpdates, netInfo.Port); err == nil {
				for k, v := range yapperUpdates {
					_ = os.Setenv(k, v)
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":     true,
				"yapper": st,
			})
		})

		mux.HandleFunc("POST /api/yapper/trigger", func(w http.ResponseWriter, r *http.Request) {
			ev, err := yapperMgr.TriggerNow(r.Context())
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":     true,
				"event":  ev,
				"yapper": yapperMgr.Status(),
			})
		})
	}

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
			Action  string   `json:"action"`
			Mode    string   `json:"mode"`
			Enabled *bool    `json:"enabled"`
			Volume  *float64 `json:"volume"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action == "" {
			http.Error(w, "invalid control payload", http.StatusBadRequest)
			return
		}

		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if req.Action == "set_mode" {
			if !isValidDisplayMode(mode) {
				http.Error(w, "invalid mode: must be a, b, or c", http.StatusBadRequest)
				return
			}
			setMode(mode)
		}
		if req.Action == "tts_volume" {
			if req.Volume == nil || *req.Volume < 0 || *req.Volume > 1 {
				http.Error(w, "invalid volume: must be between 0.0 and 1.0", http.StatusBadRequest)
				return
			}
			setVolume(*req.Volume)
		}

		ev := ws.Event{
			Type:    "control",
			Action:  req.Action,
			Mode:    mode,
			Enabled: req.Enabled,
			Volume:  req.Volume,
		}
		if err := hub.BroadcastEvent(ev); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"mode":      getMode(),
			"ttsVolume": getVolume(),
		})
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
		if extracted != "" {
			recentVideos.add(extracted)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"videoId":        extracted,
			"recentVideoIds": recentVideos.list(),
		})
	})

	mux.HandleFunc("DELETE /api/recent-videos", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		recentVideos.remove(id)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"recentVideoIds": recentVideos.list(),
		})
	})

	mux.HandleFunc("POST /api/chat-source", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Source string `json:"source"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}
		src := strings.ToLower(strings.TrimSpace(req.Source))
		if src != "api" && src != "scraper" {
			http.Error(w, "invalid source: must be api or scraper", http.StatusBadRequest)
			return
		}
		applied := poller.SetSource(src)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"source": applied,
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

type recentVideoStore struct {
	mu    sync.Mutex
	path  string
	max   int
	items []string
}

func newRecentVideoStore(path string, max int) *recentVideoStore {
	s := &recentVideoStore{
		path:  path,
		max:   max,
		items: []string{},
	}
	s.load()
	return s
}

func (s *recentVideoStore) load() {
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var loaded []string
	if err := json.Unmarshal(data, &loaded); err == nil {
		s.items = loaded
	}
}

func (s *recentVideoStore) save() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.path, data, 0600)
}

func (s *recentVideoStore) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.items))
	copy(out, s.items)
	return out
}

func (s *recentVideoStore) add(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	next := []string{id}
	for _, existing := range s.items {
		if existing != id {
			next = append(next, existing)
		}
		if len(next) >= s.max {
			break
		}
	}
	s.items = next
	s.save()
}

func (s *recentVideoStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id == "" {
		s.items = []string{}
		s.save()
		return
	}
	next := make([]string, 0, len(s.items))
	for _, existing := range s.items {
		if existing != id {
			next = append(next, existing)
		}
	}
	s.items = next
	s.save()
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

func applyYapperEnvConfig(y *yapper.Yapper) {
	if y == nil {
		return
	}
	st := y.Status()
	cfg := yapper.Config{
		Enabled:     st.Enabled,
		IdleSeconds: st.IdleSeconds,
		Source:      st.Source,
		Category:    st.Category,
	}
	changed := false
	if v := strings.TrimSpace(os.Getenv("YAPPER_ENABLED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.Enabled = b
			changed = true
		}
	}
	if v := strings.TrimSpace(os.Getenv("YAPPER_IDLE_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.IdleSeconds = n
			changed = true
		}
	}
	if v := strings.TrimSpace(os.Getenv("YAPPER_SOURCE")); v == "auto" || v == "local" {
		cfg.Source = v
		changed = true
	}
	if v := strings.TrimSpace(os.Getenv("YAPPER_CATEGORY")); v != "" {
		cfg.Category = v
		changed = true
	}
	if changed {
		y.UpdateConfig(cfg)
	}
}

func envFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func upsertDotEnv(path string, updates map[string]string, defaultPort string) error {
	var lines []string
	seen := make(map[string]bool)

	if data, err := os.ReadFile(path); err == nil {
		rawLines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for _, line := range rawLines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				lines = append(lines, line)
				continue
			}
			k, _, ok := strings.Cut(strings.TrimPrefix(trimmed, "export "), "=")
			if !ok {
				lines = append(lines, line)
				continue
			}
			key := strings.TrimSpace(k)
			if newVal, hasUpdate := updates[key]; hasUpdate {
				lines = append(lines, fmt.Sprintf("%s=%s", key, newVal))
				seen[key] = true
			} else {
				lines = append(lines, line)
				seen[key] = true
			}
		}
	} else if defaultPort != "" {
		lines = append(lines, fmt.Sprintf("PORT=%s", defaultPort))
		seen["PORT"] = true
	}

	orderedKeys := []string{"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "GEMINI_API_KEY", "GEMINI_MODEL"}
	for _, k := range orderedKeys {
		if val, ok := updates[k]; ok && !seen[k] {
			lines = append(lines, fmt.Sprintf("%s=%s", k, val))
			seen[k] = true
		}
	}
	for k, val := range updates {
		if !seen[k] {
			lines = append(lines, fmt.Sprintf("%s=%s", k, val))
		}
	}

	out := strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
	return os.WriteFile(path, []byte(out), 0600)
}
