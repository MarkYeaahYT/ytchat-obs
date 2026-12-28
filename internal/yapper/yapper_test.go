package yapper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"yt-saweria-overlay/internal/ws"
)

func TestLocalTopicBagNoImmediateRepeats(t *testing.T) {
	bag := newTopicBag()
	total := len(localTopics["gaming"])
	seen := make(map[string]bool)
	for i := 0; i < total; i++ {
		topic := bag.next("gaming")
		if seen[topic] {
			t.Fatalf("topic repeated before full cycle: %q", topic)
		}
		seen[topic] = true
	}
}

func TestRecordChatContextRingBuffer(t *testing.T) {
	hub := ws.NewHub()
	y := New(hub, "", "")

	// Should ignore Bang_Yapper's own messages.
	y.RecordChat(AuthorName, "self message")
	if st := y.Status(); st.ContextCount != 0 {
		t.Fatalf("expected 0 context entries, got %d", st.ContextCount)
	}

	for i := 1; i <= maxChatContext+5; i++ {
		y.RecordChat(fmt.Sprintf("User%d", i), fmt.Sprintf("Pesan %d", i))
	}
	st := y.Status()
	if st.ContextCount != maxChatContext {
		t.Fatalf("expected %d context entries, got %d", maxChatContext, st.ContextCount)
	}
}

func TestTriggerNowGeminiAndFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub := ws.NewHub()
	go hub.Run(ctx)

	wsSrv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("failed to dial ws: %v", err)
	}
	defer conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	shouldFail := false
	var capturedPrompt string
	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldFail {
			http.Error(w, "rate limit", http.StatusTooManyRequests)
			return
		}
		var body struct {
			Contents []struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"contents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Contents) > 0 && len(body.Contents[0].Parts) > 0 {
			capturedPrompt = body.Contents[0].Parts[0].Text
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []map[string]any{
				{
					"content": map[string]any{
						"parts": []map[string]string{
							{"text": `**"Bang, boss Elden Ring paling susah menurut Abang yang mana?"**`},
						},
					},
				},
			},
		})
	}))
	defer geminiSrv.Close()

	y := New(hub, "test-api-key", "gemini-3.5-flash-lite")
	y.geminiBaseURL = geminiSrv.URL
	y.SetStreamContext(true, "Push Rank Elden Ring Malam Ini")
	y.RecordChat("Andi", "Bang coba lawan Malenia tanpa summon!")

	ev, err := y.TriggerNow(ctx)
	if err != nil {
		t.Fatalf("TriggerNow failed: %v", err)
	}
	if ev.Author != AuthorName || ev.Type != "chat" {
		t.Fatalf("unexpected event identity: %+v", ev)
	}
	if ev.Message != "Bang, boss Elden Ring paling susah menurut Abang yang mana?" {
		t.Fatalf("unexpected sanitized message: %q", ev.Message)
	}
	if !strings.Contains(capturedPrompt, "Push Rank Elden Ring Malam Ini") || !strings.Contains(capturedPrompt, "Andi: Bang coba lawan Malenia tanpa summon!") {
		t.Fatalf("expected stream title and chat context in prompt, got: %s", capturedPrompt)
	}
	if st := y.Status(); st.LastSource != "gemini" || st.YapsSent != 1 {
		t.Fatalf("unexpected status after gemini trigger: %+v", st)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws ReadMessage failed: %v", err)
	}
	var got ws.Event
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal ws event: %v", err)
	}
	if got.Author != AuthorName || got.Message != ev.Message {
		t.Fatalf("unexpected ws broadcast: %+v", got)
	}

	// Now simulate Gemini failure and verify graceful fallback to local topic bank.
	shouldFail = true
	ev2, err := y.TriggerNow(ctx)
	if err != nil {
		t.Fatalf("TriggerNow fallback failed: %v", err)
	}
	if ev2.Message == "" || ev2.Author != AuthorName {
		t.Fatalf("expected valid fallback event, got %+v", ev2)
	}
	if st := y.Status(); st.LastSource != "local" || st.YapsSent != 2 || st.LastError == "" {
		t.Fatalf("unexpected status after fallback: %+v", st)
	}
}
