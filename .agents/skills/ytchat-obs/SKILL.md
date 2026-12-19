---
name: ytchat-obs
description: >-
  Architecture, development workflow, testing, and cross-compilation guide for
  the ytchat-obs Go + OBS Browser Source project. Use when modifying OAuth2,
  YouTube Live Chat polling, WebSocket events, Saweria-style overlay UI, or
  building release binaries.
---

# ytchat-obs Developer Skill

## Architecture Overview

This is a single-user local Go web server (`main.go`, Go 1.22+ `http.ServeMux`) that bridges YouTube Live Chat to an OBS Browser Source overlay over WebSockets.

- **Entrypoint & Routing (`main.go`):**
  - Loads `.env` via `loadDotEnv(".env")` without overriding existing environment variables.
  - Embeds `web/` via `//go:embed web` (`resolveWebFS` prefers `web/` on disk when present for live UI edits, falling back to `embeddedWeb` for standalone binaries).
  - Routes: `GET /` (OBS overlay), `GET /admin` (control panel), `GET /ws` (WebSocket), `GET /auth/login`, `GET /auth/callback`, `POST /auth/logout`, `GET /api/status`, `POST /api/test-alert`, `POST /api/control`, `POST /api/video-id`.
- **OAuth 2.0 (`internal/auth/oauth.go`):**
  - Scope: `https://www.googleapis.com/auth/youtube.readonly`.
  - Redirect URI must match `http://localhost:<PORT>/auth/callback`.
  - Uses `persistingTokenSource` so refreshed access tokens are automatically written back to `token.json` (`0600`).
  - Invokes `onAuth` callback (`poller.Wake`) immediately after successful OAuth callback.
- **YouTube Poller (`internal/youtube/poller.go`):**
  - Auto-detects active broadcast via `GET /liveBroadcasts?part=snippet&broadcastStatus=active&mine=true` (scoped to the channel/Brand Account chosen during OAuth).
  - Supports manual Video ID / URL override (`ExtractVideoID` + `GET /videos?part=liveStreamingDetails,snippet&id=...`).
  - Polls `GET /liveChat/messages?liveChatId=...&part=snippet,authorDetails&pageToken=...`, respects `pollingIntervalMillis` (floor `2000ms`, default `5000ms`), skips historical backlog on initial attach (`pageToken == ""`), and deduplicates IDs with a bounded seen cache (`maxSeenIDs = 2000`).
- **WebSocket Hub (`internal/ws/hub.go`):**
  - Broadcasts `ws.Event` JSON payloads (`chat`, `superchat`, `supersticker`, `membership`, `control`).
- **Frontend (`web/overlay/` & `web/admin/`):**
  - Vanilla HTML/CSS/JS only (no build step or heavy frameworks).
  - `web/overlay/app.js` maintains a client-side FIFO queue, exponential-backoff WebSocket reconnect, and Web Speech API TTS (`id-ID`).

## Common Tasks

### Run Tests
```sh
go test -v ./...
```
Note: `internal/ws` and `internal/youtube` tests bind local `httptest.NewServer` ports on `127.0.0.1`.

### Cross-Compile Release Binaries
Always place compiled binaries in `build/` (ignored by `.gitignore`):
```sh
mkdir -p build
GOOS=darwin GOARCH=arm64 go build -o build/yt-saweria-overlay-darwin-arm64 .
GOOS=windows GOARCH=amd64 go build -o build/yt-saweria-overlay-windows-amd64.exe .
```

## Guardrails
- Never commit `.env`, `token.json`, or `build/` artifacts.
- Keep `pollingIntervalMillis` respected (minimum 2s) to protect the 10,000 units/day YouTube Data API v3 quota.
- Keep `web/overlay` transparent (`background: transparent`) and dependency-free for OBS Browser Source performance.
