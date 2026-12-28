# Orbit Desktop

Native desktop cinema client for **Orbit**, built with pure Go + [MyGo](https://github.com/egoist/mygo) (zero WebView, native GPU UI & video rendering, zero SQLite).

## Download

Prebuilt binaries for Linux, macOS, and Windows are published on **[GitHub Releases](https://github.com/unedtamps/orbit/releases/latest)**.

## Highlights

- **Criterion-inspired editorial UI** — Matte obsidian cinema theme, archival ivory *The Collection* marquee, *Continue Watching* shelf, *Essential Classics* & expanded *Directors* directory (`ALL` / `CLASSICS` / `CONTEMPORARY` + `LOAD MORE`).
- **Native streaming & TV batch packs** — Sequential BitTorrent streaming (`anacrolix/torrent`), automatic quality/server failover control, resume-from-timestamp, TV season pack splitting, collapsible `<` episode sidebar with stills, and automatic `WATCHED` badges at 100%.
- **Subtitles & playback speed** — Online subtitles, drag-and-drop or file-picker local subtitles (`.srt`, `.vtt`, `.ass`, `.ssa`), live sync/size/position tuning, and `0.25x`–`5x` playback speed.
- **Disk cache (LRU) & optional seeding** — Configurable cache cap (`Off (RAM) / 2 / 5 / 10 / 20 GB`), pin/save favorites, and opt-in qBittorrent-style seeding (off by default) with pause-while-leeching, upload cap, stop ratio, and max active seed limits.

## Development

Live reload with `mygo dev` (`CGO_ENABLED=0` is automatic; `-background` keeps editor focus on rebuild):

```bash
cd desktop
GOFLAGS="-tags=nowebtorrent" mygo dev -background
```

Or run directly:

```bash
cd desktop
CGO_ENABLED=0 go run -tags nowebtorrent .
```

Verify and test:

```bash
cd desktop
CGO_ENABLED=0 go vet -tags "mygo_noinspector nowebtorrent" ./...
CGO_ENABLED=0 go test -count=1 -tags "mygo_noinspector nowebtorrent" ./...
```

## Release Build

```bash
cd desktop
CGO_ENABLED=0 go build -trimpath -tags "mygo_noinspector nowebtorrent" \
  -ldflags "-s -w -X github.com/egoist/mygo.production=1" \
  -o orbit-desktop .
```

Cross-compile with `GOOS=linux|darwin|windows` and `GOARCH=amd64|arm64` (`CGO_ENABLED=0`, ~18–20 MB stripped).

## Platform Media Requirements

- **Linux:** GStreamer 1.x + `gstreamer1.0-plugins-base`, `gstreamer1.0-plugins-good`, `gstreamer1.0-libav` (plus `bad`/`ugly` for extra codecs). Optional: `ffmpeg` for live remuxing.
- **macOS:** AVFoundation (built-in).
- **Windows:** Media Foundation (built-in).
- **Optional FFmpeg:** Enables automatic live Matroska (Linux) / fragmented MP4 (macOS/Windows) remux fallback when needed.

## Configuration

Persisted at `<os.UserConfigDir()>/orbit-desktop/config.json` (editable from **Settings**):

- **Server URL** (default `http://localhost:9999`)
- **Cache Limit** (`Off (RAM)`, `2 GB`, `5 GB`, `10 GB`, `20 GB`) — automatically sweeps oldest unpinned items via LRU; pinned items are never deleted.
- **Pre-download next TV episode** (default `Off`)
- **Seeding** — `Seed completed titles` (default `Off`), `Upload limit` (default `1 MB/s`), `Stop ratio` (default `2.0`), `Max active` (default `3`). Automatically pauses background uploads while watching/leeching and resumes afterward.

## Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| `Cmd/Ctrl + K` | Focus search bar |
| `Space` | Play / Pause (in player) |
| `←` / `→` | Seek back / forward 10s (in player) |
| `M` | Mute / Unmute (in player) |
| `F` | Toggle fullscreen (in player) |
| `[` / `]` | Decrease / increase speed |
| `Esc` | Close menu / exit fullscreen / go back |
