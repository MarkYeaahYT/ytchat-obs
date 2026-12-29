package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"yt-saweria-overlay/internal/auth"
	"yt-saweria-overlay/internal/ws"
)

const (
	defaultBaseURL          = "https://www.googleapis.com/youtube/v3"
	defaultDiscoveryWait    = 15 * time.Second
	defaultPollInterval     = 5 * time.Second
	minPollInterval         = 2 * time.Second
	maxSeenIDs              = 2000
)

// PollerState describes the current state of the YouTube live chat poller.
type PollerState struct {
	StreamStatus      string `json:"streamStatus"`
	Source            string `json:"source"`
	Mode              string `json:"mode"`
	ManualVideoID     string `json:"manualVideoId,omitempty"`
	VideoID           string `json:"videoId,omitempty"`
	LiveChatID        string `json:"liveChatId,omitempty"`
	StreamTitle       string `json:"streamTitle,omitempty"`
	PollingIntervalMs int    `json:"pollingIntervalMs"`
	MessagesForwarded int64  `json:"messagesForwarded"`
	LastError         string `json:"lastError,omitempty"`
}

// ActivitySink receives live stream state and forwarded chat messages (e.g. for Bang_Yapper).
type ActivitySink interface {
	RecordChat(author, message string)
	SetStreamContext(live bool, title string)
}

// Poller periodically discovers the active YouTube live chat and broadcasts new messages.
type Poller struct {
	auth           *auth.Manager
	hub            *ws.Hub
	baseURL        string
	scraperBaseURL string

	mu                sync.RWMutex
	sink              ActivitySink
	source            string
	manualVideoID     string
	streamStatus      string
	videoID           string
	liveChatID        string
	streamTitle       string
	pageToken         string
	scraper           *scraperSession
	pollingInterval   time.Duration
	messagesForwarded int64
	lastError         string
	seen              map[string]struct{}
	seenOrder         []string

	wakeCh chan struct{}
}

// NewPoller creates a new YouTube Poller.
func NewPoller(authMgr *auth.Manager, hub *ws.Hub) *Poller {
	return &Poller{
		auth:            authMgr,
		hub:             hub,
		baseURL:         defaultBaseURL,
		scraperBaseURL:  defaultScraperBaseURL,
		source:          "api",
		streamStatus:    "idle",
		pollingInterval: defaultPollInterval,
		seen:            make(map[string]struct{}),
		wakeCh:          make(chan struct{}, 1),
	}
}

// SetSource switches between "api" (YouTube Data API v3) and "scraper" (experimental Innertube scraper).
func (p *Poller) SetSource(raw string) string {
	src := strings.ToLower(strings.TrimSpace(raw))
	if src != "scraper" {
		src = "api"
	}

	p.mu.Lock()
	p.source = src
	p.liveChatID = ""
	p.videoID = ""
	p.streamTitle = ""
	p.pageToken = ""
	p.scraper = nil
	p.lastError = ""
	p.seen = make(map[string]struct{})
	p.seenOrder = nil
	p.mu.Unlock()

	p.Wake()
	return src
}

// SetActivitySink registers an ActivitySink to receive stream context and chat activity.
func (p *Poller) SetActivitySink(sink ActivitySink) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sink = sink
}

// Wake interrupts the current sleep interval so the poller re-evaluates immediately.
func (p *Poller) Wake() {
	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

// SetManualVideoID sets (or clears when empty) a manual YouTube Video ID or URL override.
func (p *Poller) SetManualVideoID(raw string) string {
	id := ExtractVideoID(raw)

	p.mu.Lock()
	p.manualVideoID = id
	p.liveChatID = ""
	p.videoID = ""
	p.streamTitle = ""
	p.pageToken = ""
	p.scraper = nil
	p.lastError = ""
	p.seen = make(map[string]struct{})
	p.seenOrder = nil
	p.mu.Unlock()

	p.Wake()
	return id
}

// State returns a snapshot of the poller's current state.
func (p *Poller) State() PollerState {
	p.mu.RLock()
	defer p.mu.RUnlock()

	mode := "auto"
	if p.manualVideoID != "" {
		mode = "manual"
	}

	return PollerState{
		StreamStatus:      p.streamStatus,
		Source:            p.source,
		Mode:              mode,
		ManualVideoID:     p.manualVideoID,
		VideoID:           p.videoID,
		LiveChatID:        p.liveChatID,
		StreamTitle:       p.streamTitle,
		PollingIntervalMs: int(p.pollingInterval.Milliseconds()),
		MessagesForwarded: p.messagesForwarded,
		LastError:         p.lastError,
	}
}

// Run starts the polling loop and blocks until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) {
	for {
		wait := p.step(ctx)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.wakeCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (p *Poller) step(ctx context.Context) time.Duration {
	p.mu.RLock()
	source := p.source
	p.mu.RUnlock()
	if source == "scraper" {
		return p.stepScraper(ctx)
	}

	client, ok := p.auth.Client(ctx)
	if !ok {
		p.setStatus("unauthenticated", "")
		return defaultDiscoveryWait
	}

	p.mu.RLock()
	chatID := p.liveChatID
	manualID := p.manualVideoID
	p.mu.RUnlock()

	if chatID == "" {
		p.setStatus("searching", "")
		var (
			foundChatID string
			foundTitle  string
			foundVidID  string
			err         error
		)
		if manualID != "" {
			foundChatID, foundTitle, err = p.fetchVideoChatID(ctx, client, manualID)
			foundVidID = manualID
		} else {
			foundChatID, foundTitle, foundVidID, err = p.fetchActiveBroadcast(ctx, client)
		}

		if err != nil {
			log.Printf("youtube: discovery error: %v", err)
			p.setStatus("error", err.Error())
			return defaultDiscoveryWait
		}
		if foundChatID == "" {
			p.setStatus("searching", "")
			return defaultDiscoveryWait
		}

		p.mu.Lock()
		p.liveChatID = foundChatID
		p.streamTitle = foundTitle
		p.videoID = foundVidID
		p.pageToken = ""
		p.streamStatus = "live"
		p.lastError = ""
		p.mu.Unlock()
		chatID = foundChatID
		log.Printf("youtube: attached to liveChatId=%s (%s)", chatID, foundTitle)
	}

	nextWait, err := p.pollMessages(ctx, client, chatID)
	if err != nil {
		log.Printf("youtube: poll error: %v", err)
		var apiErr *apiError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusForbidden) {
			// Stream ended or chat disabled; reset to re-discover.
			p.mu.Lock()
			p.liveChatID = ""
			p.pageToken = ""
			p.mu.Unlock()
		}
		p.setStatus("error", err.Error())
		return defaultDiscoveryWait
	}

	p.setStatus("live", "")
	return nextWait
}

func (p *Poller) setStatus(status, errMsg string) {
	p.mu.Lock()
	p.streamStatus = status
	p.lastError = errMsg
	sink := p.sink
	title := p.streamTitle
	p.mu.Unlock()

	if sink != nil {
		sink.SetStreamContext(status == "live", title)
	}
}

func (p *Poller) fetchActiveBroadcast(ctx context.Context, client *http.Client) (chatID, title, videoID string, err error) {
	endpoint := fmt.Sprintf("%s/liveBroadcasts?part=snippet&broadcastStatus=active&mine=true", p.baseURL)
	var resp liveBroadcastListResponse
	if err := doGetJSON(ctx, client, endpoint, &resp); err != nil {
		return "", "", "", err
	}
	if len(resp.Items) == 0 {
		return "", "", "", nil
	}
	item := resp.Items[0]
	return item.Snippet.LiveChatID, item.Snippet.Title, item.ID, nil
}

func (p *Poller) fetchVideoChatID(ctx context.Context, client *http.Client, videoID string) (chatID, title string, err error) {
	endpoint := fmt.Sprintf("%s/videos?part=liveStreamingDetails,snippet&id=%s", p.baseURL, url.QueryEscape(videoID))
	var resp videoListResponse
	if err := doGetJSON(ctx, client, endpoint, &resp); err != nil {
		return "", "", err
	}
	if len(resp.Items) == 0 {
		return "", "", fmt.Errorf("video %q not found", videoID)
	}
	item := resp.Items[0]
	if item.LiveStreamingDetails.ActiveLiveChatID == "" {
		return "", item.Snippet.Title, fmt.Errorf("video %q has no active live chat", videoID)
	}
	return item.LiveStreamingDetails.ActiveLiveChatID, item.Snippet.Title, nil
}

func (p *Poller) pollMessages(ctx context.Context, client *http.Client, chatID string) (time.Duration, error) {
	p.mu.RLock()
	pageToken := p.pageToken
	p.mu.RUnlock()

	params := url.Values{}
	params.Set("liveChatId", chatID)
	params.Set("part", "snippet,authorDetails")
	if pageToken != "" {
		params.Set("pageToken", pageToken)
	}

	endpoint := fmt.Sprintf("%s/liveChat/messages?%s", p.baseURL, params.Encode())
	var resp liveChatMessageListResponse
	if err := doGetJSON(ctx, client, endpoint, &resp); err != nil {
		return defaultPollInterval, err
	}

	interval := time.Duration(resp.PollingIntervalMillis) * time.Millisecond
	if interval <= 0 {
		interval = defaultPollInterval
	} else if interval < minPollInterval {
		interval = minPollInterval
	}

	isInitialAttach := pageToken == ""

	p.mu.Lock()
	if resp.NextPageToken != "" {
		p.pageToken = resp.NextPageToken
	}
	p.pollingInterval = interval
	p.mu.Unlock()

	for _, item := range resp.Items {
		if p.markSeen(item.ID) {
			continue
		}
		if isInitialAttach {
			// Skip backlog on initial attach so OBS isn't flooded with old messages.
			continue
		}
		ev, ok := mapMessageToEvent(item)
		if !ok {
			continue
		}
		if err := p.hub.BroadcastEvent(ev); err == nil {
			p.mu.Lock()
			p.messagesForwarded++
			sink := p.sink
			p.mu.Unlock()
			if sink != nil && ev.Message != "" {
				sink.RecordChat(ev.Author, ev.Message)
			}
		}
	}

	return interval, nil
}

func (p *Poller) markSeen(id string) bool {
	if id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, exists := p.seen[id]; exists {
		return true
	}
	p.seen[id] = struct{}{}
	p.seenOrder = append(p.seenOrder, id)
	if len(p.seenOrder) > maxSeenIDs {
		oldest := p.seenOrder[0]
		p.seenOrder = p.seenOrder[1:]
		delete(p.seen, oldest)
	}
	return false
}

func mapMessageToEvent(item liveChatMessage) (ws.Event, bool) {
	ev := ws.Event{
		ID:           item.ID,
		Author:       item.AuthorDetails.DisplayName,
		AuthorAvatar: item.AuthorDetails.ProfileImageURL,
		IsModerator:  item.AuthorDetails.IsChatModerator,
		IsMember:     item.AuthorDetails.IsChatSponsor,
		IsOwner:      item.AuthorDetails.IsChatOwner,
		Timestamp:    item.Snippet.PublishedAt,
	}

	switch item.Snippet.Type {
	case "textMessageEvent":
		ev.Type = "chat"
		ev.Message = item.Snippet.DisplayMessage
		if ev.Message == "" && item.Snippet.TextMessageDetails != nil {
			ev.Message = item.Snippet.TextMessageDetails.MessageText
		}
		return ev, ev.Message != ""

	case "superChatEvent":
		ev.Type = "superchat"
		if sc := item.Snippet.SuperChatDetails; sc != nil {
			ev.Amount = sc.AmountDisplayString
			ev.Currency = sc.Currency
			ev.Message = sc.UserComment
			ev.TierColor = superChatTierColor(sc.Tier)
		}
		return ev, true

	case "superStickerEvent":
		ev.Type = "supersticker"
		if ss := item.Snippet.SuperStickerDetails; ss != nil {
			ev.Amount = ss.AmountDisplayString
			ev.Currency = ss.Currency
			ev.TierColor = superChatTierColor(ss.Tier)
			if ss.SuperStickerMetadata != nil {
				ev.Message = ss.SuperStickerMetadata.AltText
			}
		}
		return ev, true

	case "newSponsorEvent":
		ev.Type = "membership"
		ev.TierColor = "#2ecc71"
		ev.Message = item.Snippet.DisplayMessage
		if ev.Message == "" {
			ev.Message = "Baru saja bergabung menjadi Member!"
		}
		return ev, true

	case "memberMilestoneChatEvent":
		ev.Type = "membership"
		ev.TierColor = "#2ecc71"
		if mm := item.Snippet.MemberMilestoneChatDetails; mm != nil {
			ev.Message = mm.UserComment
			if ev.Message == "" {
				ev.Message = fmt.Sprintf("Member selama %d bulan!", mm.MemberMonth)
			}
		} else {
			ev.Message = item.Snippet.DisplayMessage
		}
		return ev, true

	default:
		return ws.Event{}, false
	}
}

func superChatTierColor(tier int) string {
	switch {
	case tier >= 7:
		return "#e62117" // Red
	case tier == 6:
		return "#e91e63" // Magenta
	case tier == 5:
		return "#f57c00" // Orange
	case tier == 4:
		return "#ffb300" // Yellow/Amber (Saweria gold)
	case tier == 3:
		return "#00bfa5" // Teal
	case tier == 2:
		return "#00e5ff" // Cyan
	default:
		return "#4fc3f7" // Blue
	}
}

// ExtractVideoID parses a YouTube Video ID from a raw ID or common YouTube URL formats.
func ExtractVideoID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "/") && !strings.Contains(s, "?") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	if v := u.Query().Get("v"); v != "" {
		return v
	}
	host := strings.ToLower(u.Host)
	path := strings.Trim(u.Path, "/")
	if strings.Contains(host, "youtu.be") && path != "" {
		return strings.Split(path, "/")[0]
	}
	parts := strings.Split(path, "/")
	if len(parts) >= 2 && (parts[0] == "live" || parts[0] == "embed" || parts[0] == "shorts") {
		return parts[1]
	}
	return s
}

type apiError struct {
	StatusCode int
	Body       string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("youtube api status %d: %s", e.StatusCode, e.Body)
}

func doGetJSON(ctx context.Context, client *http.Client, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &apiError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return json.Unmarshal(body, out)
}

// YouTube Data API v3 response structs (subset needed for live chat polling).

type liveBroadcastListResponse struct {
	Items []struct {
		ID      string `json:"id"`
		Snippet struct {
			Title      string `json:"title"`
			LiveChatID string `json:"liveChatId"`
		} `json:"snippet"`
	} `json:"items"`
}

type videoListResponse struct {
	Items []struct {
		ID      string `json:"id"`
		Snippet struct {
			Title string `json:"title"`
		} `json:"snippet"`
		LiveStreamingDetails struct {
			ActiveLiveChatID string `json:"activeLiveChatId"`
		} `json:"liveStreamingDetails"`
	} `json:"items"`
}

type liveChatMessageListResponse struct {
	NextPageToken         string            `json:"nextPageToken"`
	PollingIntervalMillis int               `json:"pollingIntervalMillis"`
	Items                 []liveChatMessage `json:"items"`
}

type liveChatMessage struct {
	ID      string `json:"id"`
	Snippet struct {
		Type               string `json:"type"`
		PublishedAt        string `json:"publishedAt"`
		DisplayMessage     string `json:"displayMessage"`
		TextMessageDetails *struct {
			MessageText string `json:"messageText"`
		} `json:"textMessageDetails"`
		SuperChatDetails *struct {
			AmountDisplayString string `json:"amountDisplayString"`
			Currency            string `json:"currency"`
			UserComment         string `json:"userComment"`
			Tier                int    `json:"tier"`
		} `json:"superChatDetails"`
		SuperStickerDetails *struct {
			AmountDisplayString  string `json:"amountDisplayString"`
			Currency             string `json:"currency"`
			Tier                 int    `json:"tier"`
			SuperStickerMetadata *struct {
				AltText string `json:"altText"`
			} `json:"superStickerMetadata"`
		} `json:"superStickerDetails"`
		MemberMilestoneChatDetails *struct {
			MemberMonth int    `json:"memberMonth"`
			UserComment string `json:"userComment"`
		} `json:"memberMilestoneChatDetails"`
	} `json:"snippet"`
	AuthorDetails struct {
		DisplayName     string `json:"displayName"`
		ProfileImageURL string `json:"profileImageUrl"`
		IsChatOwner     bool   `json:"isChatOwner"`
		IsChatModerator bool   `json:"isChatModerator"`
		IsChatSponsor   bool   `json:"isChatSponsor"`
	} `json:"authorDetails"`
}
