# Orbit Desktop (Rust + Slint + Zero-Copy `libmpv`)

Native desktop cinema client for **Orbit** written in pure Rust + [Slint](https://slint.dev/) (zero WebView, zero Tauri), with **zero-copy OpenGL `libmpv`** video decoding and **`librqbit`** BitTorrent streaming.

## Requirements

- Rust toolchain (`rustc` + `cargo`, edition 2024)
- `libmpv` development/runtime library:
  - Arch Linux: `sudo pacman -S mpv`
  - Ubuntu/Debian: `sudo apt install libmpv-dev libmpv2`
  - macOS: `brew install mpv`

## Run & Build

```bash
cd desktop-rs
cargo run --release
```

Run tests:

```bash
cd desktop-rs
cargo test
```

## Architecture

- **`ui/*.slint`** — Native Criterion monochrome + `#d8a328` amber-gold GPU UI (FemtoVG OpenGL renderer).
- **`src/mpv.rs`** — Direct `libmpv` FFI + zero-copy OpenGL FBO bridge into Slint (`BorrowedOpenGLTextureBuilder`). Hardware decode (`hwdec=auto-safe`) is opt-in via **Settings → Playback → Hardware decode (GPU)** (`hwdec=no` by default so CUDA/NVDEC isn't loaded unless wanted).
- **`src/streamer.rs`** — `librqbit` 9.1 BitTorrent engine + loopback HTTP/1.1 Range server, Go-compatible disk cache `index.json` + LRU cap, permanent `Pinned` background downloads (max 2 active + queue), TV batch episodes, and opt-in seeding.
- **`src/api.rs` & `src/config.rs`** — Orbit API client, shared `config.json`/`watched.json`, and 32 MiB LRU bounded image cache (auto-cleared on entering the video player while keeping disk cache intact).
