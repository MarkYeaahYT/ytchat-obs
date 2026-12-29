package youtube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"yt-saweria-overlay/internal/auth"
	"yt-saweria-overlay/internal/ws"
)

func TestScraperInitAndPolling(t *testing.T) {
	pollCall := 0
	ytSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live_chat":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Main Game Seru - YouTube</title></head><body>
				<script>
					ytcfg.set({"INNERTUBE_API_KEY":"test-key-123","INNERTUBE_CLIENT_VERSION":"2.20260101.00.00"});
					var ytInitialData = {"continuationContents":{"liveChatContinuation":{"continuations":[{"invalidationContinuationData":{"continuation":"cont-init","timeoutMs":2000}}]}}};
				</script>
			</body></html>`))
		case "/youtubei/v1/live_chat/get_live_chat":
			pollCall++
			w.Header().Set("Content-Type", "application/json")
			if pollCall == 1 {
				// Initial attach backlog (should be skipped).
				_ = json.NewEncoder(w).Encode(map[string]any{
					"continuationContents": map[string]any{
						"liveChatContinuation": map[string]any{
							"continuations": []map[string]any{
								{"timedContinuationData": map[string]any{"continuation": "cont-2", "timeoutMs": 2000}},
							},
							"actions": []map[string]any{
								{
									"addChatItemAction": map[string]any{
										"item": map[string]any{
											"liveChatTextMessageRenderer": map[string]any{
												"id":         "old-chat-1",
												"authorName": map[string]any{"simpleText": "OldUser"},
												"message":    map[string]any{"runs": []map[string]any{{"text": "Old backlog"}}},
											},
										},
									},
								},
							},
						},
					},
				})
				return
			}

			// Live messages after attach: 1 chat + 1 superchat + 1 membership.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"continuationContents": map[string]any{
					"liveChatContinuation": map[string]any{
						"continuations": []map[string]any{
							{"timedContinuationData": map[string]any{"continuation": "cont-3", "timeoutMs": 2500}},
						},
						"actions": []map[string]any{
							{
								"addChatItemAction": map[string]any{
									"item": map[string]any{
										"liveChatTextMessageRenderer": map[string]any{
											"id":         "live-chat-1",
											"authorName": map[string]any{"simpleText": "Andi"},
											"authorBadges": []map[string]any{
												{"liveChatAuthorBadgeRenderer": map[string]any{"icon": map[string]any{"iconType": "MODERATOR"}}},
											},
											"message": map[string]any{"runs": []map[string]any{{"text": "Halo semua!"}}},
										},
									},
								},
							},
							{
								"addChatItemAction": map[string]any{
									"item": map[string]any{
										"liveChatPaidMessageRenderer": map[string]any{
											"id":                    "live-sc-1",
											"authorName":            map[string]any{"simpleText": "Sultan"},
											"purchaseAmountText":    map[string]any{"simpleText": "Rp50.000"},
											"headerBackgroundColor": uint32(0xFFFFB300),
											"message":               map[string]any{"runs": []map[string]any{{"text": "Semangat bang!"}}},
										},
									},
								},
							},
							{
								"addChatItemAction": map[string]any{
									"item": map[string]any{
										"liveChatMembershipItemRenderer": map[string]any{
											"id":            "live-mem-1",
											"authorName":    map[string]any{"simpleText": "MemberBaru"},
											"headerSubtext": map[string]any{"runs": []map[string]any{{"text": "Welcome to membership!"}}},
										},
									},
								},
							},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ytSrv.Close()

	// Unauthenticated auth manager: scraper mode must work without OAuth!
	authMgr := auth.NewManager("", "", "", "")
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	poller := NewPoller(authMgr, hub)
	poller.scraperBaseURL = ytSrv.URL
	poller.SetSource("scraper")
	poller.SetManualVideoID("vid-scrape-1")

	// Step 1: init session + initial backlog (0 forwarded).
	poller.step(ctx)
	if st := poller.State(); st.Source != "scraper" || st.StreamStatus != "live" || st.MessagesForwarded != 0 {
		t.Fatalf("unexpected state after scraper initial step: %+v", st)
	}

	// Step 2: poll live messages (3 forwarded: chat, superchat, membership).
	poller.step(ctx)
	if st := poller.State(); st.MessagesForwarded != 3 || st.StreamTitle != "Main Game Seru" {
		t.Fatalf("expected 3 forwarded messages and title 'Main Game Seru', got %+v", st)
	}
}

func TestScraperWatchFallbackAndBalancedJSON(t *testing.T) {
	ytSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live_chat":
			// Simulate /live_chat missing continuation token so scraper falls back to /watch.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><script>ytcfg.set({"INNERTUBE_API_KEY":"k1"});var ytInitialData = {};</script></html>`))
		case "/watch":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>Watch Fallback - YouTube</title></head><body><script>
				ytcfg.set({"INNERTUBE_API_KEY":"k-watch","INNERTUBE_CLIENT_VERSION":"2.20260101.00.00"});
				window["ytInitialData"] = {
					"note": "string with }; inside",
					"contents": {
						"twoColumnWatchNextResults": {
							"conversationBar": {
								"liveChatRenderer": {
									"continuations": [
										{"reloadContinuationData": {"continuation": "cont-from-watch"}}
									]
								}
							}
						}
					}
				};
			</script></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ytSrv.Close()

	poller := NewPoller(auth.NewManager("", "", "", ""), ws.NewHub())
	poller.scraperBaseURL = ytSrv.URL

	sess, err := poller.initScraperSession(context.Background(), "vid-watch-1")
	if err != nil {
		t.Fatalf("expected /watch fallback to succeed, got: %v", err)
	}
	if sess.apiKey != "k-watch" || sess.continuation != "cont-from-watch" || sess.title != "Watch Fallback" {
		t.Fatalf("unexpected session: %+v", sess)
	}
}
