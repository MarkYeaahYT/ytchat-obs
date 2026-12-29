package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"yt-saweria-overlay/internal/ws"
)

const (
	defaultScraperBaseURL      = "https://www.youtube.com"
	defaultScraperPollInterval = 2500 * time.Millisecond
	minScraperPollInterval     = 1500 * time.Millisecond
	scraperUserAgent           = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

var (
	reInnertubeKey     = regexp.MustCompile(`"INNERTUBE_API_KEY"\s*:\s*"([^"]+)"`)
	reInnertubeVersion = regexp.MustCompile(`"INNERTUBE_CLIENT_VERSION"\s*:\s*"([^"]+)"`)
	reHTMLTitle        = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

type scraperSession struct {
	apiKey        string
	clientVersion string
	continuation  string
	title         string
	initialAttach bool
}

func (p *Poller) stepScraper(ctx context.Context) time.Duration {
	p.mu.RLock()
	manualID := p.manualVideoID
	sess := p.scraper
	p.mu.RUnlock()

	if manualID == "" {
		p.setStatus("waiting_video_id", "Masukkan Video ID atau URL YouTube Live untuk mode Scraper")
		return defaultDiscoveryWait
	}

	if sess == nil || sess.continuation == "" {
		p.setStatus("searching", "")
		newSess, err := p.initScraperSession(ctx, manualID)
		if err != nil {
			log.Printf("youtube-scraper: init error: %v", err)
			p.setStatus("error", err.Error())
			return defaultDiscoveryWait
		}

		p.mu.Lock()
		p.scraper = newSess
		p.videoID = manualID
		p.liveChatID = "scraper:" + manualID
		p.streamTitle = newSess.title
		p.streamStatus = "live"
		p.lastError = ""
		p.mu.Unlock()

		sess = newSess
		log.Printf("youtube-scraper: attached to video=%s (%s)", manualID, newSess.title)
	}

	nextWait, err := p.pollScraperMessages(ctx, sess)
	if err != nil {
		log.Printf("youtube-scraper: poll error: %v", err)
		p.mu.Lock()
		p.scraper = nil
		p.liveChatID = ""
		p.mu.Unlock()
		p.setStatus("error", err.Error())
		return defaultDiscoveryWait
	}

	p.setStatus("live", "")
	return nextWait
}

func (p *Poller) initScraperSession(ctx context.Context, videoID string) (*scraperSession, error) {
	base := p.scraperBaseURL
	if base == "" {
		base = defaultScraperBaseURL
	}
	base = strings.TrimRight(base, "/")

	// Try /live_chat popout first, then fallback to /watch?v=... if needed.
	urls := []string{
		fmt.Sprintf("%s/live_chat?is_popout=1&v=%s", base, url.QueryEscape(videoID)),
		fmt.Sprintf("%s/watch?v=%s", base, url.QueryEscape(videoID)),
	}

	var lastErr error
	for _, endpoint := range urls {
		sess, err := p.tryInitScraperFromURL(ctx, endpoint, videoID)
		if err == nil {
			return sess, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (p *Poller) tryInitScraperFromURL(ctx context.Context, endpoint, videoID string) (*scraperSession, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", scraperUserAgent)
	req.Header.Set("Accept-Language", "id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7")
	req.Header.Set("Cookie", "SOCS=CAI")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("page %s returned HTTP %d", endpoint, resp.StatusCode)
	}

	html := string(body)
	keyMatch := reInnertubeKey.FindStringSubmatch(html)
	if len(keyMatch) < 2 {
		return nil, fmt.Errorf("INNERTUBE_API_KEY not found (stream may not have live chat)")
	}
	clientVersion := "2.20241201.00.00"
	if verMatch := reInnertubeVersion.FindStringSubmatch(html); len(verMatch) >= 2 {
		clientVersion = verMatch[1]
	}

	rawInitData, ok := extractYtInitialDataJSON(html)
	if !ok {
		return nil, fmt.Errorf("ytInitialData not found in page")
	}

	cont := findInitialContinuation(rawInitData)
	if cont == "" {
		return nil, fmt.Errorf("no live chat continuation token found (stream may be offline or chat disabled)")
	}

	title := "Live Chat (" + videoID + ")"
	if titleMatch := reHTMLTitle.FindStringSubmatch(html); len(titleMatch) >= 2 {
		cleaned := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(titleMatch[1]), "- YouTube"))
		if cleaned != "" {
			title = cleaned
		}
	}

	return &scraperSession{
		apiKey:        keyMatch[1],
		clientVersion: clientVersion,
		continuation:  cont,
		title:         title,
		initialAttach: true,
	}, nil
}

func extractYtInitialDataJSON(html string) ([]byte, bool) {
	markers := []string{
		`var ytInitialData`,
		`window["ytInitialData"]`,
		`window['ytInitialData']`,
	}
	for _, marker := range markers {
		idx := strings.Index(html, marker)
		if idx < 0 {
			continue
		}
		rest := html[idx+len(marker):]
		eqIdx := strings.IndexByte(rest, '=')
		if eqIdx < 0 {
			continue
		}
		rest = rest[eqIdx+1:]
		braceIdx := strings.IndexByte(rest, '{')
		if braceIdx < 0 {
			continue
		}
		rest = rest[braceIdx:]
		if obj, ok := scanBalancedJSON(rest); ok {
			return []byte(obj), true
		}
	}
	return nil, false
}

func scanBalancedJSON(s string) (string, bool) {
	depth := 0
	inString := false
	escaped := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}

		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[:i+1], true
			}
		}
	}
	return "", false
}

func findInitialContinuation(rawJSON []byte) string {
	var initData struct {
		ContinuationContents struct {
			LiveChatContinuation struct {
				Continuations []scraperContinuation `json:"continuations"`
			} `json:"liveChatContinuation"`
		} `json:"continuationContents"`
		Contents struct {
			LiveChatRenderer struct {
				Continuations []scraperContinuation `json:"continuations"`
			} `json:"liveChatRenderer"`
			TwoColumnWatchNextResults struct {
				ConversationBar struct {
					LiveChatRenderer struct {
						Continuations []scraperContinuation `json:"continuations"`
					} `json:"liveChatRenderer"`
				} `json:"conversationBar"`
			} `json:"twoColumnWatchNextResults"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(rawJSON, &initData); err == nil {
		if c, _ := extractContinuation(initData.ContinuationContents.LiveChatContinuation.Continuations); c != "" {
			return c
		}
		if c, _ := extractContinuation(initData.Contents.LiveChatRenderer.Continuations); c != "" {
			return c
		}
		if c, _ := extractContinuation(initData.Contents.TwoColumnWatchNextResults.ConversationBar.LiveChatRenderer.Continuations); c != "" {
			return c
		}
	}

	// Fallback: walk generic JSON for any invalidation/timed/reload continuation token.
	var anyTree any
	if err := json.Unmarshal(rawJSON, &anyTree); err != nil {
		return ""
	}
	return walkForContinuation(anyTree)
}

func walkForContinuation(node any) string {
	switch v := node.(type) {
	case map[string]any:
		for _, key := range []string{"invalidationContinuationData", "timedContinuationData", "reloadContinuationData"} {
			if sub, ok := v[key].(map[string]any); ok {
				if tok, ok := sub["continuation"].(string); ok && tok != "" {
					return tok
				}
			}
		}
		for _, child := range v {
			if tok := walkForContinuation(child); tok != "" {
				return tok
			}
		}
	case []any:
		for _, child := range v {
			if tok := walkForContinuation(child); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func (p *Poller) pollScraperMessages(ctx context.Context, sess *scraperSession) (time.Duration, error) {
	base := p.scraperBaseURL
	if base == "" {
		base = defaultScraperBaseURL
	}

	endpoint := fmt.Sprintf("%s/youtubei/v1/live_chat/get_live_chat?key=%s", strings.TrimRight(base, "/"), url.QueryEscape(sess.apiKey))
	reqPayload := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"clientName":    "WEB",
				"clientVersion": sess.clientVersion,
			},
		},
		"continuation": sess.continuation,
	}
	rawBody, err := json.Marshal(reqPayload)
	if err != nil {
		return defaultScraperPollInterval, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return defaultScraperPollInterval, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", scraperUserAgent)
	req.Header.Set("Origin", strings.TrimRight(base, "/"))

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return defaultScraperPollInterval, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return defaultScraperPollInterval, err
	}
	if resp.StatusCode >= 400 {
		return defaultScraperPollInterval, fmt.Errorf("get_live_chat returned HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		ContinuationContents struct {
			LiveChatContinuation struct {
				Continuations []scraperContinuation `json:"continuations"`
				Actions       []scraperAction       `json:"actions"`
			} `json:"liveChatContinuation"`
		} `json:"continuationContents"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return defaultScraperPollInterval, err
	}

	cont := parsed.ContinuationContents.LiveChatContinuation
	nextCont, waitMs := extractContinuation(cont.Continuations)
	if nextCont == "" {
		return defaultScraperPollInterval, fmt.Errorf("live chat ended (missing next continuation)")
	}

	interval := defaultScraperPollInterval
	if waitMs > 0 {
		interval = time.Duration(waitMs) * time.Millisecond
		if interval < minScraperPollInterval {
			interval = minScraperPollInterval
		}
	}

	isInitialAttach := sess.initialAttach
	p.mu.Lock()
	sess.continuation = nextCont
	sess.initialAttach = false
	p.pollingInterval = interval
	p.mu.Unlock()

	for _, action := range cont.Actions {
		ev, ok := mapScraperActionToEvent(action)
		if !ok {
			continue
		}
		if p.markSeen(ev.ID) {
			continue
		}
		if isInitialAttach {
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

type scraperContinuation struct {
	InvalidationContinuationData *scraperContData `json:"invalidationContinuationData"`
	TimedContinuationData        *scraperContData `json:"timedContinuationData"`
	ReloadContinuationData       *scraperContData `json:"reloadContinuationData"`
}

type scraperContData struct {
	Continuation string `json:"continuation"`
	TimeoutMs    int    `json:"timeoutMs"`
}

func extractContinuation(list []scraperContinuation) (string, int) {
	for _, c := range list {
		if c.InvalidationContinuationData != nil && c.InvalidationContinuationData.Continuation != "" {
			return c.InvalidationContinuationData.Continuation, c.InvalidationContinuationData.TimeoutMs
		}
		if c.TimedContinuationData != nil && c.TimedContinuationData.Continuation != "" {
			return c.TimedContinuationData.Continuation, c.TimedContinuationData.TimeoutMs
		}
		if c.ReloadContinuationData != nil && c.ReloadContinuationData.Continuation != "" {
			return c.ReloadContinuationData.Continuation, c.ReloadContinuationData.TimeoutMs
		}
	}
	return "", 0
}

type scraperAction struct {
	AddChatItemAction *struct {
		Item struct {
			TextMessage    *scraperTextRenderer       `json:"liveChatTextMessageRenderer"`
			PaidMessage    *scraperPaidRenderer       `json:"liveChatPaidMessageRenderer"`
			PaidSticker    *scraperStickerRenderer    `json:"liveChatPaidStickerRenderer"`
			MembershipItem *scraperMembershipRenderer `json:"liveChatMembershipItemRenderer"`
		} `json:"item"`
	} `json:"addChatItemAction"`
}

type scraperRunsText struct {
	SimpleText string `json:"simpleText"`
	Runs       []struct {
		Text  string `json:"text"`
		Emoji *struct {
			EmojiID   string   `json:"emojiId"`
			Shortcuts []string `json:"shortcuts"`
		} `json:"emoji"`
	} `json:"runs"`
}

type scraperThumbnails struct {
	Thumbnails []struct {
		URL string `json:"url"`
	} `json:"thumbnails"`
}

type scraperBadge struct {
	LiveChatAuthorBadgeRenderer struct {
		Tooltip string `json:"tooltip"`
		Icon    *struct {
			IconType string `json:"iconType"`
		} `json:"icon"`
		CustomThumbnail *scraperThumbnails `json:"customThumbnail"`
	} `json:"liveChatAuthorBadgeRenderer"`
}

type scraperTextRenderer struct {
	ID           string            `json:"id"`
	AuthorName   scraperRunsText   `json:"authorName"`
	AuthorPhoto  scraperThumbnails `json:"authorPhoto"`
	AuthorBadges []scraperBadge    `json:"authorBadges"`
	Message      scraperRunsText   `json:"message"`
}

type scraperPaidRenderer struct {
	ID                    string            `json:"id"`
	AuthorName            scraperRunsText   `json:"authorName"`
	AuthorPhoto           scraperThumbnails `json:"authorPhoto"`
	AuthorBadges          []scraperBadge    `json:"authorBadges"`
	PurchaseAmountText    scraperRunsText   `json:"purchaseAmountText"`
	HeaderBackgroundColor uint32            `json:"headerBackgroundColor"`
	BodyBackgroundColor   uint32            `json:"bodyBackgroundColor"`
	Message               scraperRunsText   `json:"message"`
}

type scraperStickerRenderer struct {
	ID                 string            `json:"id"`
	AuthorName         scraperRunsText   `json:"authorName"`
	AuthorPhoto        scraperThumbnails `json:"authorPhoto"`
	AuthorBadges       []scraperBadge    `json:"authorBadges"`
	PurchaseAmountText scraperRunsText   `json:"purchaseAmountText"`
	BackgroundColor    uint32            `json:"backgroundColor"`
	Sticker            struct {
		Accessibility struct {
			AccessibilityData struct {
				Label string `json:"label"`
			} `json:"accessibilityData"`
		} `json:"accessibility"`
	} `json:"sticker"`
}

type scraperMembershipRenderer struct {
	ID                string            `json:"id"`
	AuthorName        scraperRunsText   `json:"authorName"`
	AuthorPhoto       scraperThumbnails `json:"authorPhoto"`
	AuthorBadges      []scraperBadge    `json:"authorBadges"`
	HeaderPrimaryText scraperRunsText   `json:"headerPrimaryText"`
	HeaderSubtext     scraperRunsText   `json:"headerSubtext"`
}

func mapScraperActionToEvent(action scraperAction) (ws.Event, bool) {
	if action.AddChatItemAction == nil {
		return ws.Event{}, false
	}
	item := action.AddChatItemAction.Item

	if r := item.TextMessage; r != nil {
		ev := baseScraperEvent(r.ID, r.AuthorName, r.AuthorPhoto, r.AuthorBadges)
		ev.Type = "chat"
		ev.Message = extractRunsText(r.Message)
		return ev, ev.Message != ""
	}
	if r := item.PaidMessage; r != nil {
		ev := baseScraperEvent(r.ID, r.AuthorName, r.AuthorPhoto, r.AuthorBadges)
		ev.Type = "superchat"
		ev.Amount = extractRunsText(r.PurchaseAmountText)
		ev.Message = extractRunsText(r.Message)
		color := r.HeaderBackgroundColor
		if color == 0 {
			color = r.BodyBackgroundColor
		}
		ev.TierColor = argbToHex(color, "#faae2b")
		return ev, true
	}
	if r := item.PaidSticker; r != nil {
		ev := baseScraperEvent(r.ID, r.AuthorName, r.AuthorPhoto, r.AuthorBadges)
		ev.Type = "supersticker"
		ev.Amount = extractRunsText(r.PurchaseAmountText)
		ev.Message = strings.TrimSpace(r.Sticker.Accessibility.AccessibilityData.Label)
		ev.TierColor = argbToHex(r.BackgroundColor, "#faae2b")
		return ev, true
	}
	if r := item.MembershipItem; r != nil {
		ev := baseScraperEvent(r.ID, r.AuthorName, r.AuthorPhoto, r.AuthorBadges)
		ev.Type = "membership"
		ev.IsMember = true
		msg := extractRunsText(r.HeaderSubtext)
		if msg == "" {
			msg = extractRunsText(r.HeaderPrimaryText)
		}
		if msg == "" {
			msg = "Selamat datang member baru!"
		}
		ev.Message = msg
		return ev, true
	}

	return ws.Event{}, false
}

func baseScraperEvent(id string, author scraperRunsText, photo scraperThumbnails, badges []scraperBadge) ws.Event {
	ev := ws.Event{
		ID:           id,
		Author:       extractRunsText(author),
		AuthorAvatar: pickAvatarURL(photo),
	}
	for _, b := range badges {
		iconType := ""
		if b.LiveChatAuthorBadgeRenderer.Icon != nil {
			iconType = strings.ToUpper(b.LiveChatAuthorBadgeRenderer.Icon.IconType)
		}
		switch iconType {
		case "OWNER":
			ev.IsOwner = true
		case "MODERATOR":
			ev.IsModerator = true
		}
		if b.LiveChatAuthorBadgeRenderer.CustomThumbnail != nil ||
			strings.Contains(strings.ToLower(b.LiveChatAuthorBadgeRenderer.Tooltip), "member") {
			ev.IsMember = true
		}
	}
	return ev
}

func extractRunsText(rt scraperRunsText) string {
	if rt.SimpleText != "" {
		return strings.TrimSpace(rt.SimpleText)
	}
	var b strings.Builder
	for _, r := range rt.Runs {
		if r.Text != "" {
			b.WriteString(r.Text)
		} else if r.Emoji != nil {
			if len(r.Emoji.Shortcuts) > 0 {
				b.WriteString(r.Emoji.Shortcuts[0])
			} else if r.Emoji.EmojiID != "" {
				b.WriteString(r.Emoji.EmojiID)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func pickAvatarURL(photo scraperThumbnails) string {
	if len(photo.Thumbnails) == 0 {
		return ""
	}
	return photo.Thumbnails[len(photo.Thumbnails)-1].URL
}

func argbToHex(argb uint32, fallback string) string {
	if argb == 0 {
		return fallback
	}
	return fmt.Sprintf("#%06x", argb&0x00FFFFFF)
}
