# ytchat-obs

Aplikasi web lokal ringan berbasis **Go (Golang)** dan **Vanilla HTML/CSS/JS** untuk menampilkan komentar, Super Chat, Super Sticker, dan Membership YouTube Live secara *real-time* di **OBS Studio** (Browser Source) dengan tampilan alert neobrutalism khas **Saweria**, autentikasi **Google OAuth 2.0**, serta **Web Speech TTS** (ala SpeechChat).

---

## Fitur Utama

- **Google OAuth 2.0 + Auto-Refresh Token** — Login sekali lewat `/admin`, token tersimpan lokal di `token.json` dan diperbarui otomatis.
- **Auto-Detect Live Stream** — Mendeteksi siaran aktif milik akun secara otomatis (`liveBroadcasts?broadcastStatus=active&mine=true`).
- **Manual Video ID Fallback** — Bisa memasukkan Video ID atau URL YouTube publik di `/admin` untuk mengetes atau memantau siaran lain.
- **Hemat Kuota YouTube API** — Menggunakan `pageToken` dan menghormati `pollingIntervalMillis` dari Google, serta melewati *backlog* pesan lama saat pertama kali terhubung.
- **OBS Overlay Transparan (Saweria Style)** — Desain neobrutalism dengan antrean FIFO (*one-by-one*), WebSocket *auto-reconnect*, dan dukungan Text-to-Speech (`id-ID`).
- **Single Binary Standalone** — Aset `web/` tertanam via `//go:embed web` (dengan *fallback* ke folder `web/` lokal saat pengembangan).

---

## Struktur Proyek

```text
ytchat-obs/
├── .env.example                 # Template GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET, PORT
├── .agents/skills/              # Agent skill untuk pengembangan & build proyek ini
├── go.mod
├── main.go                      # Entrypoint, HTTP router, //go:embed web, graceful shutdown
├── internal/
│   ├── auth/oauth.go            # Handler /auth/login, /auth/callback, /auth/logout, token.json
│   ├── youtube/poller.go        # Auto-detect liveBroadcasts, manual Video ID, & liveChat poller
│   └── ws/hub.go                # WebSocket connection manager & JSON event broadcaster
└── web/
    ├── overlay/                 # Canvas transparan OBS Browser Source (HTML/CSS/JS)
    └── admin/                   # Mini control panel (/admin)
```

---

## Persiapan Google Cloud Console (OAuth 2.0)

1. Buka [Google Cloud Console](https://console.cloud.google.com/) dan buat/pilih project.
2. Aktifkan **YouTube Data API v3**.
3. Konfigurasikan **OAuth consent screen** (pilih *External*, tambahkan scope `https://www.googleapis.com/auth/youtube.readonly`, dan masukkan email Anda di **Test users** jika status app masih *Testing*).
4. Buat **Credentials → OAuth client ID → Web application**:
   - **Authorized JavaScript origins:** `http://localhost:8080`
   - **Authorized redirect URIs:** `http://localhost:8080/auth/callback`
5. Salin **Client ID** dan **Client Secret**.

---

## Cara Menjalankan

### 1. Konfigurasi `.env`
Salin `.env.example` menjadi `.env` di folder yang sama dengan aplikasi:

```sh
cp .env.example .env
```

Isi kredensial Anda:

```env
GOOGLE_CLIENT_ID=your-google-client-id.apps.googleusercontent.com
GOOGLE_CLIENT_SECRET=your-google-client-secret
PORT=8080
EXPOSE_LAN=false
```

> **Akses dari Komputer Lain (1 Jaringan LAN):** Ubah `EXPOSE_LAN=true` di `.env` atau jalankan dengan flag `-lan` (`go run . -lan` / `yt-saweria-overlay-windows-amd64.exe -lan`). Alamat IP LAN akan tampil di log terminal dan di panel `/admin`. (Login Google OAuth tetap dilakukan via `localhost` di komputer tempat aplikasi berjalan.)

### 2. Jalankan dari Source atau Binary

Dari source (Go 1.22+):
```sh
go run .
```

Mode development (*hot-reload* otomatis saat file `.go` berubah menggunakan [Air](https://github.com/air-verse/air)):
```sh
air
# atau dengan akses LAN:
air -- -lan
```

Atau jalankan binary hasil compile dari folder `build/`:
- **macOS (Apple Silicon):** `./build/yt-saweria-overlay-darwin-arm64`
- **Windows (x64):** `yt-saweria-overlay-windows-amd64.exe`

### 3. Setup di OBS Studio & Admin Panel
1. Buka `http://localhost:8080/admin` di browser.
2. Klik **Login with Google** dan pilih channel YouTube yang ingin dipantau.
3. Klik **Kirim Test Alert** untuk memastikan overlay merespons.
4. Di OBS Studio, tambahkan **Source → Browser**:
   - **URL:** `http://localhost:8080/`
   - **Width:** `600` | **Height:** `320`

### Parameter URL Opsional untuk Overlay
Anda dapat menyesuaikan perilaku overlay melalui query string di OBS Browser Source:
- `?mode=a` | `?mode=b` | `?mode=c` — Mengunci tampilan overlay ke Mode A (Saweria Alert), Mode B (Streamlabs Chat Box), atau Mode C (Placeholder). Tanpa parameter ini, overlay mengikuti pilihan Mode di `/admin`.
- `?tts=0` / `?tts=1` — Mengatur Text-to-Speech (default ON di Mode A, default OFF di Mode B & C).
- `?volume=0.8` — Mengatur volume suara TTS (`0.0`–`1.0` atau `0`–`100`; tanpa parameter ini mengikuti slider di `/admin`).
- `?duration=6000` — Durasi tampil tiap kartu alert Mode A dalam milidetik (default `6000`, minimal `2000`).
- `?position=top` atau `?position=center` — Posisi overlay pada canvas (default `bottom`).
- `?maxMessages=25` — Maksimal pesan yang tampil di Mode B Streamlabs Chat Box (default `25`, rentang `5–100`).
- `?fade=15000` — Waktu auto-fadeout pesan di Mode B dalam milidetik (default `15000` / 15 detik; isi `0` untuk menonaktifkan).

Contoh: `http://localhost:8080/?duration=5000&position=top&tts=1`

---

## Build Binary (Cross-Compile)

```sh
# macOS (Apple Silicon)
GOOS=darwin GOARCH=arm64 go build -o build/yt-saweria-overlay-darwin-arm64 .

# Windows PC x64
GOOS=windows GOARCH=amd64 go build -o build/yt-saweria-overlay-windows-amd64.exe .
```

## Menjalankan Unit Test

```sh
go test -v ./...
```
