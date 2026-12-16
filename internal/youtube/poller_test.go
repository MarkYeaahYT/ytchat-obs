package youtube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"yt-saweria-overlay/internal/auth"
	"yt-saweria-overlay/internal/ws"
)

func TestExtractVideoID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"dQw4w9WgXcQ", "dQw4w9WgXcQ"},
		{"https://www.youtube.com/watch?v=abc123XYZ", "abc123XYZ"},
		{"https://youtu.be/xyz789?t=10", "xyz789"},
		{"https://www.youtube.com/live/liveID999?feature=share", "liveID999"},
	}
	for _, tc := range cases {
		if got := ExtractVideoID(tc.in); got != tc.want {
			t.Errorf("ExtractVideoID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMapMessageToEvent(t *testing.T) {
	var msg liveChatMessage
	msg.ID = "msg-1"
	msg.AuthorDetails.DisplayName = "Rina"
	msg.AuthorDetails.IsChatModerator = true
	msg.Snippet.Type = "superChatEvent"
	msg.Snippet.SuperChatDetails = &struct {
		AmountDisplayString string `json:"amountDisplayString"`
		Currency            string `json:"currency"`
		UserComment         string `json:"userComment"`
		Tier                int    `json:"tier"`
	}{
		AmountDisplayString: "Rp100.000",
		Currency:            "IDR",
		UserComment:         "Semangat!",
		Tier:                4,
	}

	ev, ok := mapMessageToEvent(msg)
	if !ok {
		t.Fatal("expected event to map")
	}
	if ev.Type != "superchat" || ev.Author != "Rina" || ev.Amount != "Rp100.000" || !ev.IsModerator {
		t.Fatalf("unexpected mapped event: %+v", ev)
	}
}

func TestPollerDiscoveryAndPolling(t *testing.T) {
	pollCall := 0
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/liveBroadcasts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id": "vid-1",
						"snippet": map[string]any{
							"title":      "Test Live Stream",
							"liveChatId": "chat-1",
						},
					},
				},
			})
		case "/liveChat/messages":
			pollCall++
			if pollCall == 1 {
				// Initial attach backlog (should be skipped)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"nextPageToken":         "page-2",
					"pollingIntervalMillis": 2000,
					"items": []map[string]any{
						{
							"id": "old-msg",
							"snippet": map[string]any{
								"type":           "textMessageEvent",
								"displayMessage": "Old message",
							},
							"authorDetails": map[string]any{
								"displayName": "OldUser",
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken":         "page-3",
				"pollingIntervalMillis": 2000,
				"items": []map[string]any{
					{
						"id": "new-msg",
						"snippet": map[string]any{
							"type":           "textMessageEvent",
							"displayMessage": "Halo OBS!",
						},
						"authorDetails": map[string]any{
							"displayName": "Viewer1",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	tokenPath := filepath.Join(t.TempDir(), "token.json")
	tokBytes, _ := json.Marshal(&oauth2.Token{
		AccessToken: "fake-access-token",
		Expiry:      time.Now().Add(time.Hour),
	})
	if err := os.WriteFile(tokenPath, tokBytes, 0600); err != nil {
		t.Fatal(err)
	}

	authMgr := auth.NewManager("cid", "csec", "http://localhost:8080/auth/callback", tokenPath)
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	poller := NewPoller(authMgr, hub)
	poller.baseURL = apiSrv.URL

	// First step discovers chat-1 and polls initial backlog (0 forwarded).
	poller.step(ctx)
	if st := poller.State(); st.StreamStatus != "live" || st.MessagesForwarded != 0 {
		t.Fatalf("unexpected state after initial step: %+v", st)
	}

	// Second step polls page-2 and forwards new-msg (1 forwarded).
	poller.step(ctx)
	if st := poller.State(); st.MessagesForwarded != 1 {
		t.Fatalf("expected 1 forwarded message, got %d", st.MessagesForwarded)
	}
}
