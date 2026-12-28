package yapper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"yt-saweria-overlay/internal/ws"
)

const (
	AuthorName         = "Bang_Yapper"
	defaultIdleSeconds = 180
	minIdleSeconds     = 15
	defaultGeminiModel = "gemini-3.5-flash-lite"
	defaultGeminiBase  = "https://generativelanguage.googleapis.com/v1beta"
	maxChatContext     = 15
)

// Config holds mutable Bang_Yapper settings.
type Config struct {
	Enabled     bool   `json:"enabled"`
	IdleSeconds int    `json:"idleSeconds"`
	Source      string `json:"source"`   // "auto" (AI + local fallback) | "local"
	Category    string `json:"category"` // "all" | "santai" | "gaming" | "tech"
}

// Status represents a snapshot of Bang_Yapper's configuration and runtime state.
type Status struct {
	Enabled          bool   `json:"enabled"`
	IdleSeconds      int    `json:"idleSeconds"`
	Source           string `json:"source"`
	Category         string `json:"category"`
	GeminiConfigured bool   `json:"geminiConfigured"`
	GeminiModel      string `json:"geminiModel"`
	StreamLive       bool   `json:"streamLive"`
	ContextCount     int    `json:"contextCount"`
	YapsSent         int64  `json:"yapsSent"`
	LastSource       string `json:"lastSource,omitempty"`
	LastError        string `json:"lastError,omitempty"`
	NextYapInSeconds int    `json:"nextYapInSeconds"`
}

type chatEntry struct {
	Author  string
	Message string
}

// Yapper periodically generates conversation-starter chat events when stream chat is idle.
type Yapper struct {
	hub           *ws.Hub
	httpClient    *http.Client
	geminiAPIKey  string
	geminiModel   string
	geminiBaseURL string

	mu           sync.Mutex
	enabled      bool
	idleSeconds  int
	source       string
	category     string
	streamLive   bool
	streamTitle  string
	chatBuffer   []chatEntry
	lastActivity time.Time
	yapsSent     int64
	lastSource   string
	lastError    string
	bag          *topicBag
}

// New creates a new Bang_Yapper engine.
func New(hub *ws.Hub, geminiAPIKey, geminiModel string) *Yapper {
	model := strings.TrimSpace(geminiModel)
	if model == "" {
		model = defaultGeminiModel
	}
	return &Yapper{
		hub:           hub,
		httpClient:    &http.Client{Timeout: 12 * time.Second},
		geminiAPIKey:  strings.TrimSpace(geminiAPIKey),
		geminiModel:   model,
		geminiBaseURL: defaultGeminiBase,
		enabled:       false,
		idleSeconds:   defaultIdleSeconds,
		source:        "auto",
		category:      "all",
		lastActivity:  time.Now(),
		bag:           newTopicBag(),
	}
}

// SetGeminiConfig updates Gemini API key and model at runtime.
func (y *Yapper) SetGeminiConfig(apiKey, model string) {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.geminiAPIKey = strings.TrimSpace(apiKey)
	if m := strings.TrimSpace(model); m != "" {
		y.geminiModel = m
	} else if y.geminiModel == "" {
		y.geminiModel = defaultGeminiModel
	}
}

// UpdateConfig applies new configuration settings and resets the idle timer when enabled.
func (y *Yapper) UpdateConfig(cfg Config) Status {
	y.mu.Lock()
	y.enabled = cfg.Enabled
	if cfg.IdleSeconds > 0 {
		if cfg.IdleSeconds < minIdleSeconds {
			y.idleSeconds = minIdleSeconds
		} else {
			y.idleSeconds = cfg.IdleSeconds
		}
	}
	if cfg.Source == "local" || cfg.Source == "auto" {
		y.source = cfg.Source
	}
	y.category = normalizeCategory(cfg.Category)
	if cfg.Enabled {
		y.lastActivity = time.Now()
	}
	y.mu.Unlock()
	return y.Status()
}

// RecordChat stores a viewer chat message in the context ring buffer and resets the idle timer.
func (y *Yapper) RecordChat(author, message string) {
	author = strings.TrimSpace(author)
	message = strings.TrimSpace(message)
	if author == "" || message == "" || author == AuthorName {
		return
	}

	y.mu.Lock()
	defer y.mu.Unlock()

	y.chatBuffer = append(y.chatBuffer, chatEntry{Author: author, Message: message})
	if len(y.chatBuffer) > maxChatContext {
		y.chatBuffer = y.chatBuffer[len(y.chatBuffer)-maxChatContext:]
	}
	y.lastActivity = time.Now()
}

// SetStreamContext updates the current livestream status and title.
func (y *Yapper) SetStreamContext(live bool, title string) {
	y.mu.Lock()
	defer y.mu.Unlock()

	if live && !y.streamLive {
		y.lastActivity = time.Now()
	}
	y.streamLive = live
	y.streamTitle = strings.TrimSpace(title)
}

// Status returns a snapshot of Bang_Yapper's state.
func (y *Yapper) Status() Status {
	y.mu.Lock()
	defer y.mu.Unlock()

	nextIn := -1
	if y.enabled && y.streamLive {
		elapsed := time.Since(y.lastActivity)
		rem := time.Duration(y.idleSeconds)*time.Second - elapsed
		if rem < 0 {
			rem = 0
		}
		nextIn = int(rem.Seconds())
	}

	return Status{
		Enabled:          y.enabled,
		IdleSeconds:      y.idleSeconds,
		Source:           y.source,
		Category:         y.category,
		GeminiConfigured: y.geminiAPIKey != "",
		GeminiModel:      y.geminiModel,
		StreamLive:       y.streamLive,
		ContextCount:     len(y.chatBuffer),
		YapsSent:         y.yapsSent,
		LastSource:       y.lastSource,
		LastError:        y.lastError,
		NextYapInSeconds: nextIn,
	}
}

// Run monitors chat idleness and emits Bang_Yapper topics until ctx is cancelled.
func (y *Yapper) Run(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if y.shouldTrigger() {
				if _, err := y.TriggerNow(ctx); err != nil {
					log.Printf("yapper: trigger failed: %v", err)
				}
			}
		}
	}
}

func (y *Yapper) shouldTrigger() bool {
	y.mu.Lock()
	defer y.mu.Unlock()

	if !y.enabled || !y.streamLive {
		return false
	}
	return time.Since(y.lastActivity) >= time.Duration(y.idleSeconds)*time.Second
}

// TriggerNow generates a topic immediately and broadcasts it to the OBS overlay.
func (y *Yapper) TriggerNow(ctx context.Context) (ws.Event, error) {
	y.mu.Lock()
	source := y.source
	category := y.category
	title := y.streamTitle
	apiKey := y.geminiAPIKey
	history := make([]chatEntry, len(y.chatBuffer))
	copy(history, y.chatBuffer)
	// Reset activity immediately so concurrent ticks don't double-fire.
	y.lastActivity = time.Now()
	y.mu.Unlock()

	var (
		msg        string
		usedSource = "local"
		lastErr    string
	)

	if source == "auto" && apiKey != "" {
		aiMsg, err := y.generateWithGemini(ctx, title, category, history)
		if err == nil && aiMsg != "" {
			msg = aiMsg
			usedSource = "gemini"
		} else if err != nil {
			lastErr = err.Error()
			log.Printf("yapper: gemini fallback to local: %v", err)
		}
	}

	if msg == "" {
		y.mu.Lock()
		msg = y.bag.next(category)
		y.mu.Unlock()
		usedSource = "local"
	}

	ev := ws.Event{
		Type:    "chat",
		ID:      fmt.Sprintf("yapper-%d", time.Now().UnixNano()),
		Author:  AuthorName,
		Message: msg,
	}

	if err := y.hub.BroadcastEvent(ev); err != nil {
		return ws.Event{}, err
	}

	y.mu.Lock()
	y.yapsSent++
	y.lastSource = usedSource
	y.lastError = lastErr
	y.lastActivity = time.Now()
	y.mu.Unlock()

	return ev, nil
}

func (y *Yapper) generateWithGemini(ctx context.Context, streamTitle, category string, history []chatEntry) (string, error) {
	prompt := buildGeminiPrompt(streamTitle, category, history)

	reqBody := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]string{
					{"text": prompt},
				},
			},
		},
		"generationConfig": map[string]any{
			"temperature":     0.9,
			"maxOutputTokens": 120,
		},
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}

	endpoint := fmt.Sprintf("%s/models/%s:generateContent?key=%s", y.geminiBaseURL, y.geminiModel, y.geminiAPIKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := y.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("gemini status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed geminiResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("gemini returned empty candidates")
	}

	text := sanitizeForTTS(parsed.Candidates[0].Content.Parts[0].Text)
	if text == "" {
		return "", fmt.Errorf("gemini returned blank text")
	}
	return text, nil
}

func buildGeminiPrompt(streamTitle, category string, history []chatEntry) string {
	var sb strings.Builder
	sb.WriteString("Kamu adalah Bang_Yapper, penonton akrab di live stream YouTube Indonesia yang jago mencairkan suasana. ")
	sb.WriteString("Tugasmu memberi 1 topik obrolan atau pertanyaan singkat agar streamer punya bahan bicara saat chat sedang sepi. ")
	sb.WriteString("Aturan: gunakan bahasa Indonesia santai, maksimal 1-2 kalimat pendek, tanpa markdown/tanda bintang/hashtag, tanpa tanda kutip pembuka-penutup, dan nyaman dibacakan Text-to-Speech.\n")

	if streamTitle != "" {
		sb.WriteString(fmt.Sprintf("Judul live stream: %s\n", streamTitle))
	}
	if category != "" && category != "all" {
		sb.WriteString(fmt.Sprintf("Fokus kategori topik: %s\n", category))
	}
	if len(history) > 0 {
		sb.WriteString("Konteks chat penonton terakhir:\n")
		for _, c := range history {
			sb.WriteString(fmt.Sprintf("- %s: %s\n", c.Author, c.Message))
		}
		sb.WriteString("Buat kelanjutan obrolan atau pertanyaan yang nyambung dengan konteks di atas atau judul stream.")
	} else {
		sb.WriteString("Belum ada chat terbaru. Buat 1 pertanyaan pembuka yang seru untuk memancing obrolan streamer.")
	}
	return sb.String()
}

func sanitizeForTTS(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "*", "")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.Trim(s, `"'`)
	s = strings.Join(strings.Fields(s), " ")
	return s
}

type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}
