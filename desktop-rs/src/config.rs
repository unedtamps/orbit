//! Persisted desktop configuration and watched-episode state.
//!
//! Field names, defaults, and normalization mirror the Go implementation in
//! `desktop/internal/api/types.go`, `client.go`, and `watched.go` so that
//! `config.json` and `watched.json` remain 100% compatible.

use std::collections::{HashMap, HashSet};
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::thread::JoinHandle;
use std::time::Duration;

use anyhow::{Context, Result, anyhow};
use parking_lot::RwLock;
use serde::{Deserialize, Serialize};

pub const DEFAULT_BASE_URL: &str = "http://localhost:9999";
pub const DEFAULT_RING_BUFFER_MB: i32 = 48;
pub const DEFAULT_CACHE_MAX_GB: i32 = 2;
pub const DEFAULT_MAX_UPLOAD_KBPS: i32 = 1024;
pub const DEFAULT_MAX_SEED_RATIO: f64 = 2.0;
pub const DEFAULT_MAX_ACTIVE_SEEDS: i32 = 3;
pub const DEFAULT_PLAYER_SPEED: f64 = 1.0;
pub const DEFAULT_PLAYER_VOLUME: f64 = 1.0;
pub const DEFAULT_SUB_SIZE: f32 = 20.0;
pub const DEFAULT_SUB_BOTTOM: f32 = 108.0;
pub const MAX_SAVED_TITLE_STATES: usize = 200;

/// Default base URL honoring `ORBIT_API_URL` when set (trailing slashes trimmed).
pub fn default_base_url() -> String {
    let env = std::env::var("ORBIT_API_URL").unwrap_or_default();
    let trimmed = env.trim().trim_end_matches('/');
    if trimmed.is_empty() {
        DEFAULT_BASE_URL.to_string()
    } else {
        trimmed.to_string()
    }
}

fn fallback_config_dir() -> PathBuf {
    dirs::config_dir().unwrap_or_else(std::env::temp_dir)
}

fn fallback_cache_root() -> PathBuf {
    dirs::cache_dir().unwrap_or_else(std::env::temp_dir)
}

/// Default directory for Orbit Desktop's disk media cache.
pub fn default_cache_dir() -> String {
    fallback_cache_root()
        .join("orbit-desktop")
        .join("media")
        .to_string_lossy()
        .into_owned()
}

fn default_cache_dir_string() -> String {
    default_cache_dir()
}

/// Default cache directory for image assets (decoded images).
pub fn default_image_cache_dir() -> PathBuf {
    fallback_cache_root().join("orbit-desktop").join("images")
}

/// Path to the persisted config file: `<config_dir>/orbit-desktop/config.json`.
pub fn config_file_path() -> PathBuf {
    fallback_config_dir()
        .join("orbit-desktop")
        .join("config.json")
}

/// Path to the watched-episode store: `<config_dir>/orbit-desktop/watched.json`.
pub fn watched_file_path() -> PathBuf {
    fallback_config_dir()
        .join("orbit-desktop")
        .join("watched.json")
}

/// Path to the persisted player preferences & per-title state:
/// `<config_dir>/orbit-desktop/player_state.json`.
pub fn player_state_file_path() -> PathBuf {
    fallback_config_dir()
        .join("orbit-desktop")
        .join("player_state.json")
}

/// Persisted desktop client configuration.
///
/// `cache_max_gb == 0` selects RAM-only 0-disk mode; `cache_max_gb > 0` caps
/// disk cache in GiB.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct AppConfig {
    pub base_url: String,
    pub ring_buffer_mb: i32,
    pub cache_max_gb: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub cache_dir: String,
    pub prefer_remux: bool,
    pub prefetch_next_episode: bool,
    pub hardware_decode: bool,
    pub seed_enabled: bool,
    pub max_upload_kbps: i32,
    pub max_seed_ratio: f64,
    pub max_active_seeds: i32,
}

impl Default for AppConfig {
    fn default() -> Self {
        Self {
            base_url: default_base_url(),
            ring_buffer_mb: DEFAULT_RING_BUFFER_MB,
            cache_max_gb: DEFAULT_CACHE_MAX_GB,
            cache_dir: default_cache_dir_string(),
            prefer_remux: false,
            prefetch_next_episode: false,
            hardware_decode: false,
            seed_enabled: false,
            max_upload_kbps: DEFAULT_MAX_UPLOAD_KBPS,
            max_seed_ratio: DEFAULT_MAX_SEED_RATIO,
            max_active_seeds: DEFAULT_MAX_ACTIVE_SEEDS,
        }
    }
}

/// Deserialization shim mirroring Go's pointer fields so missing fields keep
/// defaults and negative sentinel values are normalized identically.
#[derive(Debug, Default, Deserialize)]
struct LoadedConfig {
    #[serde(default)]
    base_url: String,
    #[serde(default)]
    ring_buffer_mb: i32,
    #[serde(default)]
    cache_max_gb: Option<i32>,
    #[serde(default)]
    cache_dir: String,
    #[serde(default)]
    prefer_remux: bool,
    #[serde(default)]
    prefetch_next_episode: bool,
    #[serde(default)]
    hardware_decode: bool,
    #[serde(default)]
    seed_enabled: bool,
    #[serde(default)]
    max_upload_kbps: Option<i32>,
    #[serde(default)]
    max_seed_ratio: Option<f64>,
    #[serde(default)]
    max_active_seeds: Option<i32>,
}

/// Load configuration from `path`, merging sensible defaults for missing or
/// invalid fields.
pub fn load_config_from_path(path: &Path) -> AppConfig {
    let mut cfg = AppConfig::default();
    let Ok(data) = fs::read(path) else {
        return cfg;
    };
    let Ok(loaded) = serde_json::from_slice::<LoadedConfig>(&data) else {
        return cfg;
    };

    let base = loaded.base_url.trim().trim_end_matches('/');
    if !base.is_empty() {
        cfg.base_url = base.to_string();
    }
    if loaded.ring_buffer_mb > 0 {
        cfg.ring_buffer_mb = loaded.ring_buffer_mb;
    }
    if let Some(cache_max_gb) = loaded.cache_max_gb {
        cfg.cache_max_gb = if cache_max_gb < 0 {
            DEFAULT_CACHE_MAX_GB
        } else {
            cache_max_gb
        };
    }
    let cache_dir = loaded.cache_dir.trim();
    if !cache_dir.is_empty() {
        cfg.cache_dir = cache_dir.to_string();
    } else {
        cfg.cache_dir = default_cache_dir();
    }
    cfg.prefer_remux = loaded.prefer_remux;
    cfg.prefetch_next_episode = loaded.prefetch_next_episode;
    cfg.seed_enabled = loaded.seed_enabled;
    cfg.hardware_decode = loaded.hardware_decode;
    if let Some(max_upload_kbps) = loaded.max_upload_kbps {
        cfg.max_upload_kbps = if max_upload_kbps < 0 {
            DEFAULT_MAX_UPLOAD_KBPS
        } else {
            max_upload_kbps
        };
    }
    if let Some(max_seed_ratio) = loaded.max_seed_ratio {
        cfg.max_seed_ratio = if max_seed_ratio < 0.0 {
            DEFAULT_MAX_SEED_RATIO
        } else {
            max_seed_ratio
        };
    }
    if let Some(max_active_seeds) = loaded.max_active_seeds {
        cfg.max_active_seeds = if max_active_seeds <= 0 {
            DEFAULT_MAX_ACTIVE_SEEDS
        } else {
            max_active_seeds
        };
    }
    cfg
}

/// Load configuration from the default config path.
pub fn load_config() -> AppConfig {
    load_config_from_path(&config_file_path())
}

static TMP_COUNTER: AtomicU64 = AtomicU64::new(0);

/// Atomically write a file in `dir` via temp file + sync + rename.
fn atomic_write(dir: &Path, file_prefix: &str, target: &Path, data: &[u8]) -> Result<()> {
    atomic_write_impl(dir, file_prefix, target, data, true)
}

/// Atomically write a high-frequency state file without the expensive
/// synchronous `fsync`. Uses temp file + write + permissions + rename.
fn atomic_write_fast(target: &Path, data: &[u8]) -> Result<()> {
    let dir = target
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    let prefix = target
        .file_stem()
        .and_then(|s| s.to_str())
        .filter(|s| !s.is_empty())
        .unwrap_or("state");
    atomic_write_impl(dir, prefix, target, data, false)
}

fn atomic_write_impl(
    dir: &Path,
    file_prefix: &str,
    target: &Path,
    data: &[u8],
    sync: bool,
) -> Result<()> {
    fs::create_dir_all(dir).with_context(|| format!("create directory {}", dir.display()))?;

    let unique = format!(
        "{}-{}-{}.tmp",
        file_prefix,
        std::process::id(),
        TMP_COUNTER.fetch_add(1, Ordering::Relaxed)
    );
    let tmp_path = dir.join(unique);

    let write_result = (|| -> Result<()> {
        let mut file = OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&tmp_path)
            .with_context(|| format!("create temp file {}", tmp_path.display()))?;
        file.write_all(data)
            .with_context(|| format!("write temp file {}", tmp_path.display()))?;
        if sync {
            file.sync_all()
                .with_context(|| format!("sync temp file {}", tmp_path.display()))?;
        }
        drop(file);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            fs::set_permissions(&tmp_path, fs::Permissions::from_mode(0o644))
                .with_context(|| format!("chmod temp file {}", tmp_path.display()))?;
        }
        fs::rename(&tmp_path, target)
            .with_context(|| format!("replace file {}", target.display()))?;
        Ok(())
    })();

    if write_result.is_err() {
        let _ = fs::remove_file(&tmp_path);
    }
    write_result
}

/// Normalize and write configuration to `path` atomically.
pub fn save_config_to_path(path: &Path, cfg: &AppConfig) -> Result<()> {
    let mut cfg = cfg.clone();
    cfg.base_url = cfg.base_url.trim().trim_end_matches('/').to_string();
    if cfg.base_url.is_empty() {
        cfg.base_url = DEFAULT_BASE_URL.to_string();
    }
    if cfg.ring_buffer_mb <= 0 {
        cfg.ring_buffer_mb = DEFAULT_RING_BUFFER_MB;
    }
    if cfg.cache_max_gb < 0 {
        cfg.cache_max_gb = 0;
    }
    if cfg.max_upload_kbps < 0 {
        cfg.max_upload_kbps = 0;
    }
    if cfg.max_seed_ratio < 0.0 {
        cfg.max_seed_ratio = 0.0;
    }
    if cfg.max_active_seeds <= 0 {
        cfg.max_active_seeds = DEFAULT_MAX_ACTIVE_SEEDS;
    }
    cfg.cache_dir = cfg.cache_dir.trim().to_string();
    if cfg.cache_dir.is_empty() {
        cfg.cache_dir = default_cache_dir();
    }

    let mut data = serde_json::to_vec_pretty(&cfg).context("encode config")?;
    data.push(b'\n');

    let dir = path
        .parent()
        .ok_or_else(|| anyhow!("config path has no parent directory"))?;
    atomic_write(dir, "config", path, &data)
}

/// Save configuration to the default config path atomically.
pub fn save_config(cfg: &AppConfig) -> Result<()> {
    save_config_to_path(&config_file_path(), cfg)
}

/// Canonical persistence key for a TV episode: `tv:{id}:s{season}e{ep}`.
pub fn episode_key(tv_id: i32, season: i32, ep: i32) -> String {
    format!("tv:{tv_id}:s{season}e{ep}")
}

#[derive(Debug, Default, Serialize, Deserialize)]
struct WatchedFilePayload {
    #[serde(default)]
    episodes: HashMap<String, bool>,
}

/// Tracks watched episode keys with atomic JSON persistence.
#[derive(Debug)]
pub struct WatchedStore {
    path: PathBuf,
    keys: RwLock<HashMap<String, bool>>,
}

impl WatchedStore {
    /// Load the watched store from the default config path. Missing or
    /// unreadable files yield an empty store.
    pub fn load() -> Self {
        Self::load_from_path(watched_file_path())
    }

    /// Load the watched store from `path`. Missing or unreadable files yield
    /// an empty store bound to `path`.
    pub fn load_from_path(path: impl Into<PathBuf>) -> Self {
        let path = path.into();
        let mut keys = HashMap::new();
        if !path.as_os_str().is_empty() {
            if let Ok(data) = fs::read(&path) {
                if let Ok(payload) = serde_json::from_slice::<WatchedFilePayload>(&data) {
                    for (k, watched) in payload.episodes {
                        if watched && !k.is_empty() {
                            keys.insert(k, true);
                        }
                    }
                }
            }
        }
        Self {
            path,
            keys: RwLock::new(keys),
        }
    }

    #[allow(dead_code)]
    pub fn path(&self) -> &Path {
        &self.path
    }

    pub fn is_episode_watched(&self, tv_id: i32, season: i32, ep: i32) -> bool {
        let key = episode_key(tv_id, season, ep);
        self.keys.read().get(&key).copied().unwrap_or(false)
    }

    /// Mark an episode watched and persist atomically. No-op if already marked.
    pub fn mark_episode_watched(&self, tv_id: i32, season: i32, ep: i32) -> Result<()> {
        let key = episode_key(tv_id, season, ep);
        // Fast path: avoid taking the write lock or touching disk when already watched.
        if self.keys.read().get(&key).copied().unwrap_or(false) {
            return Ok(());
        }
        let mut keys = self.keys.write();
        if keys.get(&key).copied().unwrap_or(false) {
            return Ok(());
        }
        keys.insert(key.clone(), true);
        if let Err(err) = self.save_locked(&keys) {
            keys.remove(&key);
            return Err(err);
        }
        Ok(())
    }

    /// Remove the watched mark for an episode and persist atomically. No-op if
    /// not currently marked.
    #[allow(dead_code)]
    pub fn unmark_episode_watched(&self, tv_id: i32, season: i32, ep: i32) -> Result<()> {
        let key = episode_key(tv_id, season, ep);
        // Fast path: avoid taking the write lock or touching disk when not marked.
        if !self.keys.read().get(&key).copied().unwrap_or(false) {
            return Ok(());
        }
        let mut keys = self.keys.write();
        if !keys.get(&key).copied().unwrap_or(false) {
            return Ok(());
        }
        keys.remove(&key);
        if let Err(err) = self.save_locked(&keys) {
            keys.insert(key, true);
            return Err(err);
        }
        Ok(())
    }

    /// All currently watched episode keys.
    #[allow(dead_code)]
    pub fn all_keys(&self) -> HashSet<String> {
        self.keys
            .read()
            .iter()
            .filter(|(_, watched)| **watched)
            .map(|(key, _)| key.clone())
            .collect()
    }

    fn save_locked(&self, keys: &HashMap<String, bool>) -> Result<()> {
        if self.path.as_os_str().is_empty() {
            return Err(anyhow!("watched store path is empty"));
        }
        let mut episodes = HashMap::with_capacity(keys.len());
        for (k, watched) in keys {
            if *watched {
                episodes.insert(k.clone(), true);
            }
        }
        let payload = WatchedFilePayload { episodes };
        let mut data = serde_json::to_vec_pretty(&payload).context("encode watched state")?;
        data.push(b'\n');

        atomic_write_fast(&self.path, &data)
    }
}

/// Per-title persisted playback state (exact subtitle choice, sync offset, and
/// resume timestamp).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct TitlePlayerState {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sub_enabled: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sub_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sub_vtt_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sub_language: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub custom_sub_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub custom_sub_name: String,
    #[serde(default)]
    pub sub_offset: f64,
    #[serde(default)]
    pub resume_seconds: f64,
    #[serde(default)]
    pub updated_at: u64,
}

fn trim_in_place(s: &mut String) {
    let trimmed = s.trim();
    if trimmed.len() != s.len() {
        *s = trimmed.to_string();
    }
}

impl TitlePlayerState {
    fn normalize(&mut self) {
        if !self.sub_offset.is_finite() {
            self.sub_offset = 0.0;
        } else {
            self.sub_offset = self.sub_offset.clamp(-30.0, 30.0);
        }
        if !self.resume_seconds.is_finite() || self.resume_seconds < 0.0 {
            self.resume_seconds = 0.0;
        }
        trim_in_place(&mut self.sub_id);
        trim_in_place(&mut self.sub_vtt_url);
        trim_in_place(&mut self.sub_language);
        trim_in_place(&mut self.custom_sub_path);
        trim_in_place(&mut self.custom_sub_name);
    }
}

fn title_semantic_eq(a: &TitlePlayerState, b: &TitlePlayerState) -> bool {
    a.sub_enabled == b.sub_enabled
        && a.sub_id == b.sub_id
        && a.sub_vtt_url == b.sub_vtt_url
        && a.sub_language == b.sub_language
        && a.custom_sub_path == b.custom_sub_path
        && a.custom_sub_name == b.custom_sub_name
        && a.sub_offset == b.sub_offset
        && a.resume_seconds == b.resume_seconds
}

/// Persisted latest player preferences + per-title playback state.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PlayerState {
    pub speed: f64,
    pub volume: f64,
    pub muted: bool,
    pub stats_visible: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub preferred_quality: String,
    pub sub_enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sub_language: String,
    pub sub_size: f32,
    pub sub_bottom: f32,
    #[serde(default, skip_serializing_if = "HashMap::is_empty")]
    pub titles: HashMap<String, TitlePlayerState>,
}

impl Default for PlayerState {
    fn default() -> Self {
        Self {
            speed: DEFAULT_PLAYER_SPEED,
            volume: DEFAULT_PLAYER_VOLUME,
            muted: false,
            stats_visible: false,
            preferred_quality: String::new(),
            sub_enabled: false,
            sub_language: String::new(),
            sub_size: DEFAULT_SUB_SIZE,
            sub_bottom: DEFAULT_SUB_BOTTOM,
            titles: HashMap::new(),
        }
    }
}

impl PlayerState {
    fn normalize(&mut self) {
        if !self.speed.is_finite() || self.speed <= 0.0 {
            self.speed = DEFAULT_PLAYER_SPEED;
        } else {
            self.speed = (self.speed.clamp(0.25, 5.0) * 100.0).round() / 100.0;
        }
        if !self.volume.is_finite() {
            self.volume = DEFAULT_PLAYER_VOLUME;
        } else {
            self.volume = (self.volume.clamp(0.0, 1.0) * 100.0).round() / 100.0;
        }
        if !self.sub_size.is_finite() || self.sub_size <= 0.0 {
            self.sub_size = DEFAULT_SUB_SIZE;
        } else {
            self.sub_size = self.sub_size.clamp(12.0, 40.0);
        }
        if !self.sub_bottom.is_finite() || self.sub_bottom <= 0.0 {
            self.sub_bottom = DEFAULT_SUB_BOTTOM;
        } else {
            self.sub_bottom = self.sub_bottom.clamp(60.0, 200.0);
        }
        trim_in_place(&mut self.preferred_quality);
        trim_in_place(&mut self.sub_language);
        self.titles.retain(|k, v| {
            if k.trim().is_empty() {
                return false;
            }
            v.normalize();
            true
        });
        trim_title_states(&mut self.titles, MAX_SAVED_TITLE_STATES);
    }
}

fn unix_now_secs() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or(0)
}

fn trim_title_states(titles: &mut HashMap<String, TitlePlayerState>, max_entries: usize) {
    if titles.len() <= max_entries {
        return;
    }
    let mut keys_by_age: Vec<(String, u64)> = titles
        .iter()
        .map(|(k, v)| (k.clone(), v.updated_at))
        .collect();
    keys_by_age.sort_by(|a, b| a.1.cmp(&b.1).then_with(|| a.0.cmp(&b.0)));
    let excess = titles.len().saturating_sub(max_entries);
    for (k, _) in keys_by_age.into_iter().take(excess) {
        titles.remove(&k);
    }
}

enum WriterCmd {
    Dirty,
    Flush(Sender<()>),
    Shutdown,
}

const PLAYER_STATE_DEBOUNCE: Duration = Duration::from_millis(750);

struct PlayerWriter {
    tx: Sender<WriterCmd>,
    join: parking_lot::Mutex<Option<JoinHandle<()>>>,
}

impl std::fmt::Debug for PlayerWriter {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("PlayerWriter").finish()
    }
}

impl PlayerWriter {
    fn spawn(path: PathBuf, state: Arc<RwLock<PlayerState>>) -> Self {
        let (tx, rx) = mpsc::channel();
        let join = std::thread::Builder::new()
            .name("orbit-player-state".into())
            .spawn(move || player_state_writer_loop(rx, path, state))
            .ok();
        Self {
            tx,
            join: parking_lot::Mutex::new(join),
        }
    }

    fn mark_dirty(&self) {
        let _ = self.tx.send(WriterCmd::Dirty);
    }

    fn flush(&self) {
        let (ack_tx, ack_rx) = mpsc::channel();
        if self.tx.send(WriterCmd::Flush(ack_tx)).is_ok() {
            let _ = ack_rx.recv();
        }
    }
}

impl Drop for PlayerWriter {
    fn drop(&mut self) {
        let _ = self.tx.send(WriterCmd::Shutdown);
        if let Some(handle) = self.join.lock().take() {
            let _ = handle.join();
        }
    }
}

fn flush_player_state(path: &Path, state: &RwLock<PlayerState>) {
    if path.as_os_str().is_empty() {
        return;
    }
    let snapshot = state.read().clone();
    let mut data = match serde_json::to_vec(&snapshot) {
        Ok(data) => data,
        Err(_) => return,
    };
    data.push(b'\n');
    let _ = atomic_write_fast(path, &data);
}

fn player_state_writer_loop(
    rx: Receiver<WriterCmd>,
    path: PathBuf,
    state: Arc<RwLock<PlayerState>>,
) {
    let mut dirty = false;
    loop {
        let cmd = if dirty {
            match rx.recv_timeout(PLAYER_STATE_DEBOUNCE) {
                Ok(cmd) => cmd,
                Err(RecvTimeoutError::Timeout) => {
                    flush_player_state(&path, &state);
                    dirty = false;
                    continue;
                }
                Err(RecvTimeoutError::Disconnected) => {
                    flush_player_state(&path, &state);
                    break;
                }
            }
        } else {
            match rx.recv() {
                Ok(cmd) => cmd,
                Err(_) => break,
            }
        };
        match cmd {
            WriterCmd::Dirty => dirty = true,
            WriterCmd::Flush(ack) => {
                flush_player_state(&path, &state);
                dirty = false;
                let _ = ack.send(());
            }
            WriterCmd::Shutdown => {
                if dirty {
                    flush_player_state(&path, &state);
                }
                break;
            }
        }
    }
}

/// Thread-safe store for latest player settings and per-title playback state
/// with coalesced, atomic JSON persistence.
#[derive(Debug)]
pub struct PlayerStateStore {
    state: Arc<RwLock<PlayerState>>,
    writer: Option<PlayerWriter>,
}

impl PlayerStateStore {
    /// Load player state from `<config_dir>/orbit-desktop/player_state.json`.
    pub fn load() -> Self {
        Self::load_from_path(player_state_file_path())
    }

    /// Load player state from `path`. Missing or corrupt files yield defaults.
    pub fn load_from_path(path: impl Into<PathBuf>) -> Self {
        let path = path.into();
        let mut state = PlayerState::default();
        if !path.as_os_str().is_empty() {
            if let Ok(data) = fs::read(&path) {
                if let Ok(mut parsed) = serde_json::from_slice::<PlayerState>(&data) {
                    parsed.normalize();
                    state = parsed;
                }
            }
        }
        let state = Arc::new(RwLock::new(state));
        let writer = if path.as_os_str().is_empty() {
            None
        } else {
            Some(PlayerWriter::spawn(path, Arc::clone(&state)))
        };
        Self { state, writer }
    }

    pub fn snapshot(&self) -> PlayerState {
        self.state.read().clone()
    }

    pub fn title_state(&self, key: &str) -> Option<TitlePlayerState> {
        if key.trim().is_empty() {
            return None;
        }
        self.state.read().titles.get(key).cloned()
    }

    /// Flush any pending player state changes to disk and wait for completion.
    pub fn flush(&self) {
        if let Some(writer) = &self.writer {
            writer.flush();
        }
    }

    fn mark_dirty(&self) {
        if let Some(writer) = &self.writer {
            writer.mark_dirty();
        }
    }

    /// Mutate the persisted player state and schedule an atomic flush if anything changed.
    pub fn update<F>(&self, f: F)
    where
        F: FnOnce(&mut PlayerState),
    {
        let mut guard = self.state.write();
        let before = guard.clone();
        f(&mut guard);
        guard.normalize();
        if *guard == before {
            return;
        }
        drop(guard);
        self.mark_dirty();
    }

    /// Mutate a per-title entry (creating it if needed) and schedule an atomic flush.
    pub fn update_title<F>(&self, key: &str, f: F)
    where
        F: FnOnce(&mut TitlePlayerState),
    {
        let key = key.trim();
        if key.is_empty() {
            return;
        }
        let now = unix_now_secs();
        let mut guard = self.state.write();
        let existed = guard.titles.contains_key(key);
        let before = guard.titles.get(key).cloned();
        let changed = {
            let entry = guard.titles.entry(key.to_string()).or_default();
            f(entry);
            entry.normalize();
            let changed = match &before {
                Some(prev) => !title_semantic_eq(prev, entry),
                None => !title_semantic_eq(&TitlePlayerState::default(), entry),
            };
            if changed {
                entry.updated_at = now;
            }
            changed
        };
        if !changed {
            if !existed {
                guard.titles.remove(key);
            }
            return;
        }
        if guard.titles.len() > MAX_SAVED_TITLE_STATES {
            trim_title_states(&mut guard.titles, MAX_SAVED_TITLE_STATES);
        }
        drop(guard);
        self.mark_dirty();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_path(name: &str) -> PathBuf {
        let n = TMP_COUNTER.fetch_add(1, Ordering::Relaxed);
        std::env::temp_dir()
            .join(format!("orbit-config-test-{}-{}", std::process::id(), n))
            .join(name)
    }

    #[test]
    fn defaults_match_go_defaults() {
        let cfg = AppConfig::default();
        assert_eq!(cfg.ring_buffer_mb, 48);
        assert_eq!(cfg.cache_max_gb, 2);
        assert!(!cfg.prefer_remux);
        assert!(!cfg.prefetch_next_episode);
        assert!(!cfg.hardware_decode);
        assert!(!cfg.seed_enabled);
        assert_eq!(cfg.max_upload_kbps, 1024);
        assert_eq!(cfg.max_seed_ratio, 2.0);
        assert_eq!(cfg.max_active_seeds, 3);
        assert!(cfg.cache_dir.ends_with("orbit-desktop/media"));
        let expected_base = default_base_url();
        assert_eq!(cfg.base_url, expected_base);
        if std::env::var("ORBIT_API_URL").is_err() {
            assert_eq!(cfg.base_url, "http://localhost:9999");
        }
    }

    #[test]
    fn app_config_round_trip() {
        let cfg = AppConfig {
            base_url: "http://192.168.1.5:9999".to_string(),
            ring_buffer_mb: 96,
            cache_max_gb: 0,
            cache_dir: "/tmp/orbit-media".to_string(),
            prefer_remux: true,
            prefetch_next_episode: true,
            hardware_decode: true,
            seed_enabled: true,
            max_upload_kbps: 2048,
            max_seed_ratio: 3.5,
            max_active_seeds: 5,
        };
        let json = serde_json::to_string(&cfg).unwrap();
        let back: AppConfig = serde_json::from_str(&json).unwrap();
        assert_eq!(cfg, back);

        // Go JSON field names
        let value: serde_json::Value = serde_json::from_str(&json).unwrap();
        for key in [
            "base_url",
            "ring_buffer_mb",
            "cache_max_gb",
            "cache_dir",
            "prefer_remux",
            "prefetch_next_episode",
            "hardware_decode",
            "seed_enabled",
            "max_upload_kbps",
            "max_seed_ratio",
            "max_active_seeds",
        ] {
            assert!(value.get(key).is_some(), "missing key {key}");
        }
    }

    #[test]
    fn save_and_load_normalizes_and_preserves() {
        let dir = temp_path("save");
        let path = dir.join("config.json");

        let cfg = AppConfig {
            base_url: "  http://example.test:9999/// ".to_string(),
            ring_buffer_mb: 64,
            cache_max_gb: 0,
            cache_dir: String::new(),
            prefer_remux: true,
            prefetch_next_episode: false,
            hardware_decode: true,
            seed_enabled: false,
            max_upload_kbps: 0,
            max_seed_ratio: 0.0,
            max_active_seeds: 4,
        };
        save_config_to_path(&path, &cfg).unwrap();

        let loaded = load_config_from_path(&path);
        assert_eq!(loaded.base_url, "http://example.test:9999");
        assert_eq!(loaded.ring_buffer_mb, 64);
        assert_eq!(loaded.cache_max_gb, 0);
        assert_eq!(loaded.cache_dir, default_cache_dir());
        assert!(loaded.prefer_remux);
        assert!(!loaded.prefetch_next_episode);
        assert!(loaded.hardware_decode);
        assert!(!loaded.seed_enabled);
        assert_eq!(loaded.max_upload_kbps, 0);
        assert_eq!(loaded.max_seed_ratio, 0.0);
        assert_eq!(loaded.max_active_seeds, 4);

        let _ = fs::remove_dir_all(dir.parent().unwrap());
    }

    #[test]
    fn load_missing_file_returns_defaults() {
        let path = temp_path("does-not-exist").join("config.json");
        let loaded = load_config_from_path(&path);
        assert_eq!(loaded, AppConfig::default());
    }

    #[test]
    fn load_rejects_negative_sentinels() {
        let dir = temp_path("invalid");
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.json");
        fs::write(
            &path,
            r#"{
                "base_url": "",
                "ring_buffer_mb": -5,
                "cache_max_gb": -1,
                "max_upload_kbps": -2,
                "max_seed_ratio": -3.0,
                "max_active_seeds": 0
            }"#,
        )
        .unwrap();
        let loaded = load_config_from_path(&path);
        assert_eq!(loaded.cache_max_gb, 2);
        assert_eq!(loaded.ring_buffer_mb, 48);
        assert_eq!(loaded.max_upload_kbps, 1024);
        assert_eq!(loaded.max_seed_ratio, 2.0);
        assert_eq!(loaded.max_active_seeds, 3);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn watched_store_round_trip() {
        let dir = temp_path("watched");
        let path = dir.join("watched.json");
        let store = WatchedStore::load_from_path(&path);

        assert_eq!(episode_key(123, 1, 4), "tv:123:s1e4");
        assert!(!store.is_episode_watched(123, 1, 4));

        store.mark_episode_watched(123, 1, 4).unwrap();
        assert!(store.is_episode_watched(123, 1, 4));
        assert!(store.all_keys().contains("tv:123:s1e4"));

        // Persisted across reload.
        let reloaded = WatchedStore::load_from_path(&path);
        assert!(reloaded.is_episode_watched(123, 1, 4));
        assert!(!reloaded.is_episode_watched(123, 1, 5));

        // File payload matches Go shape.
        let raw = fs::read_to_string(&path).unwrap();
        let value: serde_json::Value = serde_json::from_str(&raw).unwrap();
        assert_eq!(value["episodes"]["tv:123:s1e4"], true);

        reloaded.unmark_episode_watched(123, 1, 4).unwrap();
        assert!(!reloaded.is_episode_watched(123, 1, 4));
        let reloaded_again = WatchedStore::load_from_path(&path);
        assert!(!reloaded_again.is_episode_watched(123, 1, 4));

        let _ = fs::remove_dir_all(dir.parent().unwrap());
    }

    #[test]
    fn player_state_store_round_trip_and_clamping() {
        let dir = temp_path("player-state");
        let path = dir.join("player_state.json");

        // Missing file loads defaults.
        let store = PlayerStateStore::load_from_path(&path);
        let init = store.snapshot();
        assert_eq!(init.speed, 1.0);
        assert_eq!(init.volume, 1.0);
        assert!(!init.muted);
        assert!(!init.sub_enabled);
        assert_eq!(init.sub_size, 20.0);
        assert_eq!(init.sub_bottom, 108.0);

        store.update(|ps| {
            ps.speed = 1.5;
            ps.volume = 0.72;
            ps.muted = true;
            ps.stats_visible = true;
            ps.preferred_quality = "1080p".to_string();
            ps.sub_enabled = true;
            ps.sub_language = "en".to_string();
            ps.sub_size = 24.0;
            ps.sub_bottom = 148.0;
        });
        store.update_title("movie:27205", |ts| {
            ts.sub_enabled = Some(true);
            ts.sub_id = "sub-42".to_string();
            ts.sub_vtt_url = "/api/subtitles/vtt?id=42".to_string();
            ts.sub_language = "en".to_string();
            ts.sub_offset = 0.75;
            ts.resume_seconds = 612.5;
        });
        store.flush();

        let reloaded = PlayerStateStore::load_from_path(&path);
        let snap = reloaded.snapshot();
        assert_eq!(snap.speed, 1.5);
        assert_eq!(snap.volume, 0.72);
        assert!(snap.muted);
        assert!(snap.stats_visible);
        assert_eq!(snap.preferred_quality, "1080p");
        assert!(snap.sub_enabled);
        assert_eq!(snap.sub_language, "en");
        assert_eq!(snap.sub_size, 24.0);
        assert_eq!(snap.sub_bottom, 148.0);

        let title = reloaded.title_state("movie:27205").expect("saved movie state");
        assert_eq!(title.sub_enabled, Some(true));
        assert_eq!(title.sub_id, "sub-42");
        assert_eq!(title.sub_offset, 0.75);
        assert_eq!(title.resume_seconds, 612.5);

        // Out-of-bounds values normalize safely on load.
        fs::write(
            &path,
            r#"{"speed": 99.0, "volume": -2.0, "sub_size": 2.0, "sub_bottom": 999.0}"#,
        )
        .unwrap();
        let clamped = PlayerStateStore::load_from_path(&path).snapshot();
        assert_eq!(clamped.speed, 5.0);
        assert_eq!(clamped.volume, 0.0);
        assert_eq!(clamped.sub_size, 12.0);
        assert_eq!(clamped.sub_bottom, 200.0);

        // Capping trims oldest title entries cleanly.
        let mut map = HashMap::new();
        for i in 0..(MAX_SAVED_TITLE_STATES + 10) {
            map.insert(
                format!("movie:{i}"),
                TitlePlayerState {
                    updated_at: i as u64,
                    ..Default::default()
                },
            );
        }
        trim_title_states(&mut map, MAX_SAVED_TITLE_STATES);
        assert_eq!(map.len(), MAX_SAVED_TITLE_STATES);
        assert!(!map.contains_key("movie:0"));
        assert!(map.contains_key(&format!("movie:{}", MAX_SAVED_TITLE_STATES + 9)));

        let _ = fs::remove_dir_all(dir.parent().unwrap());
    }
}
