<p align="center">
  <img src="static/favicon.svg" width="96" alt="Orbit Logo">
</p>

<h1 align="center">Orbit</h1>

<p align="center">A clean, Criterion-inspired cinema app and self-hosted discovery server.<br>Browse films &amp; TV shows, stream directly in a lightweight native desktop app, and optionally cache or seed what you finish.</p>

<p align="center">
  <a href="https://github.com/unedtamps/orbit/releases/latest">
    <img src="https://img.shields.io/github/v/release/unedtamps/orbit?label=Download" alt="Latest Release">
  </a>
  <a href="https://github.com/unedtamps/orbit/actions/workflows/release.yml">
    <img src="https://github.com/unedtamps/orbit/actions/workflows/release.yml/badge.svg" alt="Release Build">
  </a>
  <a href="https://github.com/unedtamps/orbit/blob/master/LICENSE">
    <img src="https://img.shields.io/github/license/unedtamps/orbit" alt="License">
  </a>
</p>

---

## Download (Desktop App)

Download the latest native binary for your platform from **[GitHub Releases](https://github.com/unedtamps/orbit/releases/latest)**.

| Platform | Architecture | File |
|---|---|---|
| **Linux** | x86_64 | `orbit-desktop-linux-amd64.tar.gz` |
| **Linux** | ARM64 | `orbit-desktop-linux-arm64.tar.gz` |
| **macOS** | Apple Silicon (M1–M4) | `orbit-desktop-macos-arm64.tar.gz` |
| **macOS** | Intel | `orbit-desktop-macos-amd64.tar.gz` |
| **Windows** | x86_64 | `orbit-desktop-windows-amd64.zip` |

Verify downloads against `SHA256SUMS.txt` on the release page.

### Quick install notes

- **Linux:** Extract and run `./orbit-desktop`. Requires GStreamer 1.x plugins (`gstreamer1.0-plugins-base`, `gstreamer1.0-plugins-good`, `gstreamer1.0-libav`). Optional: install `ffmpeg` for automatic live remuxing of unsupported codecs.
- **macOS:** Extract and run `./orbit-desktop` (uses built-in AVFoundation). If Gatekeeper warns about an unsigned binary, run:
  ```bash
  xattr -dr com.apple.quarantine ./orbit-desktop
  ```
- **Windows:** Unzip and run `orbit-desktop-windows-amd64.exe` (uses built-in Media Foundation).

---

## Features

### Orbit Desktop (`desktop/`)
- **Native GPU UI (~18–20 MB, zero WebView, zero SQLite)** built with Go + [MyGo](https://github.com/egoist/mygo).
- **Editorial browsing** — Spotlight hero, archival *The Collection* marquee, **Continue Watching**, curated shelves (*Essential Classics*, *World Cinema*, *Acclaimed Series*), and an expandable **Directors** directory (`ALL` / `CLASSICS` / `CONTEMPORARY` + dynamic TMDB discovery).
- **Smart streaming** — Automatic quality/source selection, seamless server switching inside the same quality, and resume-from-timestamp.
- **TV season packs** — Play an entire season from a single batch magnet with a collapsible episode sidebar (with stills and automatic `WATCHED` badges at 100%).
- **Subtitles & playback** — Online subtitles, drag-and-drop local `.srt`/`.vtt`/`.ass`/`.ssa` files (or file picker), live sync/size/position adjustment, and `0.25x`–`5x` playback speed.
- **Disk cache & seeding (opt-in)** — Configurable LRU cache limit (`Off / 2 / 5 / 10 / 20 GB`), pin/save favorites, and optional qBittorrent-style seeding (off by default) that automatically pauses while you watch/leech and resumes afterward, with upload cap, stop ratio, and max active seed limits.

### Orbit Server / API
- Go backend serving TMDB catalog metadata, curated shelves, dynamic directors discovery, subtitles, and Jackett torrent search with SQLite caching.
- Interactive Swagger docs at `/apidocs/`.

---

## How to Use

1. **Launch Orbit Desktop** and open **Settings** (top-right gear icon) if you want to point to a custom server URL (default: `http://localhost:9999`, or use your own hosted Orbit instance).
2. **Browse or search** (`Cmd/Ctrl + K`) for movies, TV shows, actors, directors, or artists.
3. **Press Play** on any film or TV episode (or **Play Season** for a season batch).
4. Inside the player:
   - Switch **Quality** or **Server** from the bottom-right controls.
   - Drag and drop a subtitle file directly onto the player, or open **CC** to pick online tracks, load a local file, and adjust **Sync / Size / Pos**.
   - Adjust speed (`0.25x`–`5x`) via the speed button or `[` / `]`.
   - Open the right-edge `<` drawer on TV shows to switch episodes.
5. Open **Library** to resume cached titles, pin favorites (exempt from LRU auto-cleanup), or toggle per-title **Seed / Pause** once seeding is enabled in Settings.

### Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| `Cmd/Ctrl + K` | Focus search bar |
| `Space` | Play / Pause |
| `M` | Mute / Unmute |
| `F` | Toggle fullscreen |
| `[` / `]` | Decrease / increase speed |
| `Esc` | Close menu / exit fullscreen / go back |

---

## Run the Server Locally

### Docker Compose

```bash
git clone https://github.com/unedtamps/orbit.git
cd orbit

cp .envrc.example .env
# Fill in API_URL, API_KEY (Jackett), and TMDB_API_KEY

docker compose up -d
```

### From Source

```bash
# Prerequisites: Go 1.26+, Jackett running on port 9117
export API_URL=http://localhost:9117
export API_KEY=your_jackett_api_key
export TMDB_API_KEY=your_tmdb_api_key

go run .
```

The server listens on `http://localhost:9999` (API docs at `http://localhost:9999/apidocs/`).

| Environment Variable | Required | Default | Description |
|---|---|---|---|
| `API_URL` | Yes | — | Jackett URL (e.g. `http://localhost:9117`) |
| `API_KEY` | Yes | — | Jackett API key |
| `TMDB_API_KEY` | Yes | — | TMDB API Bearer token |
| `HOST_URL` | No | `http://localhost:9999` | Public URL (for Swagger docs) |
| `PORT` | No | `9999` | HTTP listen port |

---

## Build Desktop from Source

```bash
cd desktop
CGO_ENABLED=0 go build -trimpath -tags "mygo_noinspector nowebtorrent" \
  -ldflags "-s -w -X github.com/egoist/mygo.production=1" \
  -o orbit-desktop .
```

See [desktop/README.md](desktop/README.md) for development commands and tests.

## License

Apache 2.0
