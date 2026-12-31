//! BitTorrent streaming engine, HTTP Range server, disk LRU cache,
//! permanent background downloader, TV batch episode support, and opt-in
//! seeding built on `librqbit 9.1.0`.

use std::{
    borrow::Cow,
    collections::{HashMap, HashSet},
    fs,
    net::{Ipv4Addr, SocketAddr},
    num::NonZeroU32,
    path::{Component, Path, PathBuf},
    str::FromStr,
    sync::{
        Arc, OnceLock, Weak,
        atomic::{AtomicBool, Ordering},
    },
    time::{Duration, Instant, SystemTime, UNIX_EPOCH},
};

use anyhow::{Context, anyhow, bail};
use librqbit::{
    AddTorrent, AddTorrentOptions, ConnectionOptions, DhtSessionConfig, ListenerOptions, Magnet,
    ManagedTorrent, PeerConnectionOptions, Session, SessionOptions, TorrentStatsState,
    api::TorrentIdOrHash, dht::Id20, limits::LimitsConfig,
};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tokio::{
    io::{AsyncBufReadExt, AsyncRead, AsyncReadExt, AsyncSeekExt, AsyncWriteExt, BufReader},
    net::{TcpListener, TcpStream, tcp::OwnedWriteHalf},
    sync::{Mutex as AsyncMutex, watch},
    time::timeout,
};

const MAX_ACTIVE_DOWNLOADS: usize = 2;
const DOWNLOAD_METADATA_TIMEOUT: Duration = Duration::from_secs(60);
const DEFAULT_ACTIVE_SEEDS: i32 = 3;
const DEFAULT_MAX_PEERS_PER_TORRENT: usize = 32;
const PUBLIC_TRACKERS: &[&str] = &[
    "udp://tracker.opentrackr.org:1337/announce",
    "udp://open.stealth.si:80/announce",
    "udp://tracker.torrent.eu.org:451/announce",
    "udp://exodus.desync.com:6969/announce",
    "udp://open.demonii.com:1337/announce",
    "udp://tracker.dler.org:6969/announce",
    "http://tracker.opentrackr.org:1337/announce",
];

// ---------------------------------------------------------------------------
// Public data types
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(default)]
pub struct SeedConfig {
    pub enabled: bool,
    pub max_upload_kbps: i32,
    pub max_seed_ratio: f64,
    pub max_active_seeds: i32,
}

impl Default for SeedConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            max_upload_kbps: 0,
            max_seed_ratio: 0.0,
            max_active_seeds: DEFAULT_ACTIVE_SEEDS,
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct StreamerOptions {
    pub cache_dir: PathBuf,
    pub cache_max_bytes: u64,
    pub seed: SeedConfig,
}

/// Cache/playback metadata persisted in `index.json` (Go-compatible field
/// names). Missing fields default cleanly so Orbit's `index.json` loads as-is.
#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
#[serde(default)]
pub struct CacheMeta {
    pub info_hash: String,
    pub title: String,
    pub kind: String,
    pub media_id: i64,
    pub season: i32,
    pub episode: i32,
    pub poster_path: String,
    pub quality: String,
    pub magnet_uri: String,
    pub file_name: String,
    pub file_rel_path: String,
    pub file_index: usize,
    pub file_length: u64,
    pub bytes_completed: u64,
    pub disk_bytes: u64,
    pub pinned: bool,
    pub seed_paused: bool,
    pub seed_forced: bool,
    pub uploaded_bytes: u64,
    pub last_watched_at: String,
    pub created_at: String,
    pub resume_seconds: f64,
}

impl CacheMeta {
    pub fn complete(&self) -> bool {
        self.file_length > 0 && self.bytes_completed >= self.file_length
    }

    pub fn percent(&self) -> f64 {
        if self.file_length == 0 {
            return 0.0;
        }
        let pct = self.bytes_completed as f64 * 100.0 / self.file_length as f64;
        pct.clamp(0.0, 100.0)
    }

    pub fn seed_ratio(&self) -> f64 {
        if self.file_length == 0 || self.uploaded_bytes == 0 {
            return 0.0;
        }
        self.uploaded_bytes as f64 / self.file_length as f64
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct CacheSummary {
    pub enabled: bool,
    pub dir: String,
    pub used_bytes: u64,
    pub pinned_bytes: u64,
    pub cap_bytes: u64,
    pub item_count: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
#[serde(default)]
pub struct StreamStats {
    #[serde(rename = "state")]
    pub state: String,
    #[serde(rename = "title")]
    pub title: String,
    #[serde(rename = "infoHash")]
    pub info_hash: String,
    #[serde(rename = "fileName")]
    pub file_name: String,
    #[serde(rename = "fileIndex")]
    pub file_index: usize,
    #[serde(rename = "fileLength")]
    pub file_length: u64,
    #[serde(rename = "numPeers")]
    pub num_peers: usize,
    #[serde(rename = "downloadRate")]
    pub download_rate: f64,
    #[serde(rename = "downloadedBytes")]
    pub downloaded_bytes: u64,
    #[serde(rename = "bufferPercent")]
    pub buffer_percent: f64,
    #[serde(rename = "ready")]
    pub ready: bool,
    #[serde(rename = "error")]
    pub error: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
#[serde(default)]
pub struct DownloadStatus {
    #[serde(rename = "infoHash")]
    pub info_hash: String,
    #[serde(rename = "title")]
    pub title: String,
    #[serde(rename = "kind")]
    pub kind: String,
    #[serde(rename = "mediaId")]
    pub media_id: i64,
    #[serde(rename = "posterPath")]
    pub poster_path: String,
    #[serde(rename = "quality")]
    pub quality: String,
    #[serde(rename = "state")]
    pub state: String,
    #[serde(rename = "downloadedBytes")]
    pub downloaded_bytes: u64,
    #[serde(rename = "fileLength")]
    pub file_length: u64,
    #[serde(rename = "downloadRate")]
    pub download_rate: f64,
    #[serde(rename = "percent")]
    pub percent: f64,
    #[serde(rename = "error")]
    pub error: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct SeedSummary {
    pub enabled: bool,
    pub active_count: usize,
    pub paused_for_leech: bool,
    pub upload_rate: f64,
    pub total_uploaded: u64,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct SeedItemStatus {
    pub info_hash: String,
    pub state: String,
    pub upload_rate: f64,
    pub uploaded_bytes: u64,
    pub ratio: f64,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
#[serde(default)]
pub struct BatchEpisode {
    pub file_index: usize,
    pub file_name: String,
    pub season: i32,
    pub episode: i32,
    pub length: u64,
    pub completed: u64,
    pub percent: f64,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct ActivePlayTarget {
    pub url: String,
    pub info_hash: String,
    pub file_name: String,
    pub is_local: bool,
    pub is_batch: bool,
}

// ---------------------------------------------------------------------------
// Internal types
// ---------------------------------------------------------------------------

#[derive(Debug, Clone)]
struct TorrentFileInfo {
    index: usize,
    name: String,
    rel_path: String,
    length: u64,
    is_video: bool,
}

#[derive(Debug, Clone)]
struct BatchCandidate {
    file_index: usize,
    file_name: String,
    file_path: String,
    season: i32,
    episode: i32,
    length: u64,
}

#[derive(Clone)]
enum StreamSource {
    Torrent {
        handle: Arc<ManagedTorrent>,
        file_index: usize,
        file_length: u64,
        file_name: String,
    },
    Local {
        path: PathBuf,
        file_name: String,
    },
}

#[derive(Clone)]
struct ActiveState {
    info_hash: String,
    title: String,
    file_name: String,
    file_rel_path: String,
    file_index: usize,
    prefetched_file_index: Option<usize>,
    file_length: u64,
    token: String,
    handle: Option<Arc<ManagedTorrent>>,
    is_local: bool,
    is_batch: bool,
    state: String,
    error: String,
    files: Vec<TorrentFileInfo>,
}

#[derive(Clone)]
struct SeedEntry {
    handle: Option<Arc<ManagedTorrent>>,
    state: String,
    base_uploaded: u64,
    last_bytes: u64,
    last_sample: Instant,
    upload_rate: f64,
}

struct DownloadEntry {
    info_hash: String,
    title: String,
    kind: String,
    media_id: i64,
    poster_path: String,
    quality: String,
    magnet_uri: String,
    meta: CacheMeta,
    state: String,
    downloaded_bytes: u64,
    file_length: u64,
    download_rate: f64,
    percent: f64,
    error: String,
    queued_at: Instant,
    cancel_tx: watch::Sender<bool>,
}

impl DownloadEntry {
    fn status(&self) -> DownloadStatus {
        DownloadStatus {
            info_hash: self.info_hash.clone(),
            title: self.title.clone(),
            kind: self.kind.clone(),
            media_id: self.media_id,
            poster_path: self.poster_path.clone(),
            quality: self.quality.clone(),
            state: self.state.clone(),
            downloaded_bytes: self.downloaded_bytes,
            file_length: self.file_length,
            download_rate: self.download_rate,
            percent: self.percent,
            error: self.error.clone(),
        }
    }
}

struct Inner {
    meta: HashMap<String, CacheMeta>,
    active: Option<ActiveState>,
    streams: HashMap<String, StreamSource>,
    downloads: HashMap<String, DownloadEntry>,
    seeds: HashMap<String, SeedEntry>,
    seed_cfg: SeedConfig,
    paused_for_leech: bool,
    cap_bytes: u64,
    next_token: u64,
    dirty: bool,
}

pub struct StreamerEngine {
    session: Arc<Session>,
    cache_dir: PathBuf,
    http_port: u16,
    inner: Mutex<Inner>,
    self_weak: OnceLock<Weak<StreamerEngine>>,
    reconcile_lock: AsyncMutex<()>,
    reconcile_scheduled: AtomicBool,
    shutting_down: AtomicBool,
}

impl StreamerEngine {
    pub async fn new(opts: StreamerOptions) -> anyhow::Result<Arc<Self>> {
        if opts.cache_dir.as_os_str().is_empty() {
            bail!("cache directory is required");
        }
        let seed_cfg = normalize_seed_config(opts.seed);
        fs::create_dir_all(&opts.cache_dir)
            .with_context(|| format!("create cache dir {:?}", opts.cache_dir))?;
        let cache_dir = fs::canonicalize(&opts.cache_dir).unwrap_or(opts.cache_dir.clone());

        let meta = load_cache_index(&cache_dir);

        let upload_bps = if seed_cfg.max_upload_kbps > 0 {
            NonZeroU32::new((seed_cfg.max_upload_kbps as u32).saturating_mul(1024))
        } else {
            None
        };

        let mut session_opts = SessionOptions::default();
        session_opts.dht = Some(DhtSessionConfig {
            bootstrap_addrs: None,
            port: None,
            persistence: None,
        });
        session_opts.disable_trackers = false;
        session_opts.fastresume = false;
        session_opts.persistence = None;
        session_opts.ipv4_only = true;
        session_opts.disable_local_service_discovery = true;
        session_opts.peer_limit = Some(DEFAULT_MAX_PEERS_PER_TORRENT);
        session_opts.concurrent_init_limit = Some(4);
        // librqbit uses this as the permit count for its blocking-work
        // semaphore (not OS threads). The default of 8 permits can be
        // exhausted by concurrent FileStream readers, stalling disk reads.
        session_opts.runtime_worker_threads = Some(16);
        session_opts.ratelimits = LimitsConfig {
            upload_bps,
            download_bps: None,
        };
        session_opts.listen = Some(ListenerOptions {
            ipv4_only: true,
            listen_addr: SocketAddr::from(([0, 0, 0, 0], 0)),
            ..Default::default()
        });
        session_opts.connect = Some(ConnectionOptions {
            enable_tcp: true,
            peer_opts: Some(PeerConnectionOptions {
                connect_timeout: Some(Duration::from_secs(10)),
                read_write_timeout: Some(Duration::from_secs(60)),
                keep_alive_interval: Some(Duration::from_secs(30)),
                max_request_window: Some(64),
            }),
            ..Default::default()
        });

        let session = Session::new_with_opts(cache_dir.clone(), session_opts)
            .await
            .context("create librqbit session")?;

        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0))
            .await
            .context("bind local stream HTTP server")?;
        let http_port = listener.local_addr()?.port();

        let engine = Arc::new(Self {
            session,
            cache_dir,
            http_port,
            inner: Mutex::new(Inner {
                meta,
                active: None,
                streams: HashMap::new(),
                downloads: HashMap::new(),
                seeds: HashMap::new(),
                seed_cfg,
                paused_for_leech: false,
                cap_bytes: opts.cache_max_bytes,
                next_token: 0,
                dirty: false,
            }),
            self_weak: OnceLock::new(),
            reconcile_lock: AsyncMutex::new(()),
            reconcile_scheduled: AtomicBool::new(false),
            shutting_down: AtomicBool::new(false),
        });
        let _ = engine.self_weak.set(Arc::downgrade(&engine));

        engine.enforce_cache_cap_sync(None);

        // Local HTTP Range server on 127.0.0.1:<ephemeral>.
        {
            let weak = Arc::downgrade(&engine);
            tokio::spawn(async move {
                loop {
                    match listener.accept().await {
                        Ok((stream, _)) => {
                            let Some(engine) = weak.upgrade() else {
                                break;
                            };
                            tokio::spawn(async move {
                                handle_connection(engine, stream).await;
                            });
                        }
                        Err(_) => {
                            tokio::time::sleep(Duration::from_millis(100)).await;
                        }
                    }
                }
            });
        }

        // Lightweight maintenance loop: cache progress, seed sampling, LRU
        // flush, and periodic seed reconciliation.
        {
            let weak = Arc::downgrade(&engine);
            tokio::spawn(async move {
                let mut interval = tokio::time::interval(Duration::from_secs(1));
                interval.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
                let mut tick: u64 = 0;
                loop {
                    interval.tick().await;
                    let Some(engine) = weak.upgrade() else {
                        break;
                    };
                    tick = tick.wrapping_add(1);
                    let _ = engine.active_stats();
                    engine.maybe_pause_completed_active().await;
                    engine.sample_seeds();
                    if tick % 2 == 0 {
                        engine.schedule_reconcile_seeds();
                    }
                    if tick % 10 == 0 {
                        engine.persist_index_async().await;
                    }
                }
            });
        }

        engine.schedule_reconcile_seeds();
        Ok(engine)
    }

    // -----------------------------------------------------------------------
    // Active streaming
    // -----------------------------------------------------------------------

    pub async fn start_magnet_with_meta(
        &self,
        magnet_uri: &str,
        mut meta: CacheMeta,
    ) -> anyhow::Result<ActivePlayTarget> {
        let magnet = magnet_uri.trim();
        if magnet.is_empty() {
            bail!("magnet URI is required");
        }
        let parsed_magnet = Magnet::parse(magnet).context("parse magnet")?;
        let id20 = parsed_magnet
            .as_id20()
            .context("magnet link didn't contain a BTv1 info hash")?;
        let ih = id20.as_string().to_ascii_lowercase();
        let magnet_name = parsed_magnet.name.clone();

        self.stop_active().await;

        let target_season = meta.season;
        let target_episode = meta.episode;
        meta.info_hash = ih.clone();
        meta.magnet_uri = magnet.to_string();
        meta.last_watched_at = now_rfc3339();
        if meta.created_at.is_empty() {
            meta.created_at = now_rfc3339();
        }
        if meta.title.is_empty() {
            if let Some(name) = magnet_name {
                if !name.trim().is_empty() {
                    meta.title = name;
                }
            }
        }

        // Detach any existing seed bookkeeping for this infohash; playback owns
        // the torrent handle while active.
        let effective_meta = {
            let mut inner = self.inner.lock();
            inner.seeds.remove(&ih);
            let effective = upsert_meta_locked(&mut inner.meta, meta.clone());
            inner.dirty = true;
            effective
        };
        self.enforce_cache_cap_sync(Some(&ih));

        let dir = self.torrent_data_dir(&ih);
        let mut add_opts = AddTorrentOptions {
            paused: true,
            overwrite: true,
            output_folder: Some(dir.to_string_lossy().into_owned()),
            ..Default::default()
        };
        if magnet_tracker_count(magnet) < 3 {
            add_opts.trackers = Some(public_trackers());
        }

        let add_fut = self
            .session
            .add_torrent(AddTorrent::Url(Cow::Borrowed(magnet)), Some(add_opts));
        let add_resp = timeout(Duration::from_secs(60), add_fut)
            .await
            .context("timed out resolving torrent metadata")?
            .context("add magnet")?;
        let handle: Arc<ManagedTorrent> = add_resp
            .into_handle()
            .context("unexpected list-only response from librqbit")?;

        handle
            .wait_until_initialized()
            .await
            .context("initialize torrent")?;

        let files = torrent_files(&handle)?;
        if files.is_empty() {
            bail!("torrent contains no files");
        }
        let batch = extract_batch_candidates(&files, target_season);
        let mut selected = select_best_file(&files).unwrap_or(0);
        if target_episode > 0 && files.len() > 1 {
            if let Some(ep) = batch.iter().find(|e| e.episode == target_episode) {
                selected = ep.file_index;
            }
        }
        let file = files
            .get(selected)
            .cloned()
            .ok_or_else(|| anyhow!("selected file index {selected} out of range"))?;

        let only: HashSet<usize> = [selected].into_iter().collect();
        self.session
            .update_only_files(&handle, &only)
            .await
            .context("select torrent file")?;

        if handle.is_paused() {
            self.session
                .unpause(&handle)
                .await
                .context("start torrent download")?;
        }

        let title = {
            let base_title = if effective_meta.title.trim().is_empty() {
                handle
                    .name()
                    .filter(|n| !n.trim().is_empty())
                    .unwrap_or_else(|| file.name.clone())
            } else {
                effective_meta.title.clone()
            };
            base_title
        };

        let progress = handle.stats();
        let completed = progress
            .file_progress
            .get(selected)
            .copied()
            .unwrap_or(0)
            .min(file.length);

        let token = {
            let mut inner = self.inner.lock();
            inner.next_token = inner.next_token.wrapping_add(1);
            format!("{}-{}", inner.next_token, ih)
        };

        let is_batch = batch.len() > 1;
        let active = ActiveState {
            info_hash: ih.clone(),
            title: title.clone(),
            file_name: file.name.clone(),
            file_rel_path: file.rel_path.clone(),
            file_index: selected,
            prefetched_file_index: None,
            file_length: file.length,
            token: token.clone(),
            handle: Some(handle.clone()),
            is_local: false,
            is_batch,
            state: "streaming".to_string(),
            error: String::new(),
            files: files.clone(),
        };

        {
            let mut inner = self.inner.lock();
            let _ = upsert_meta_locked(
                &mut inner.meta,
                CacheMeta {
                    info_hash: ih.clone(),
                    title: title.clone(),
                    ..Default::default()
                },
            );
            update_file_meta_locked(
                &mut inner.meta,
                &ih,
                &file.name,
                &file.rel_path,
                selected,
                file.length,
            );
            update_progress_meta_locked(&mut inner.meta, &ih, completed, completed);
            if let Some(m) = inner.meta.get_mut(&ih) {
                m.magnet_uri = magnet.to_string();
                m.last_watched_at = now_rfc3339();
                if m.created_at.is_empty() {
                    m.created_at = now_rfc3339();
                }
            }
            inner.paused_for_leech = file.length == 0 || completed < file.length;
            inner.streams.insert(
                token.clone(),
                StreamSource::Torrent {
                    handle: handle.clone(),
                    file_index: selected,
                    file_length: file.length,
                    file_name: file.name.clone(),
                },
            );
            inner.active = Some(active);
            inner.dirty = true;
        }
        self.persist_index_async().await;
        self.schedule_reconcile_seeds();

        Ok(ActivePlayTarget {
            url: self.stream_url(&token),
            info_hash: ih,
            file_name: file.name,
            is_local: false,
            is_batch,
        })
    }

    pub async fn start_local_file(&self, info_hash: &str) -> anyhow::Result<ActivePlayTarget> {
        let ih = normalize_info_hash(info_hash).ok_or_else(|| anyhow!("invalid info hash"))?;
        let meta = {
            let inner = self.inner.lock();
            inner.meta.get(&ih).cloned()
        }
        .ok_or_else(|| anyhow!("cached item {:?} not found", ih))?;

        let file_path = local_file_path(&self.cache_dir, &ih, &meta.file_rel_path);
        let exists = file_path.as_ref().map(|p| p.is_file()).unwrap_or(false);
        if exists && meta.complete() {
            let path = file_path.unwrap();
            self.stop_active().await;

            let file_name = if !meta.file_name.trim().is_empty() {
                meta.file_name.clone()
            } else {
                path.file_name()
                    .and_then(|s| s.to_str())
                    .unwrap_or("video")
                    .to_string()
            };
            let file_length = if meta.file_length > 0 {
                meta.file_length
            } else {
                fs::metadata(&path).map(|m| m.len()).unwrap_or(0)
            };
            let title = if !meta.title.trim().is_empty() {
                meta.title.clone()
            } else {
                file_name.clone()
            };

            let token = {
                let mut inner = self.inner.lock();
                inner.next_token = inner.next_token.wrapping_add(1);
                format!("{}-{}", inner.next_token, ih)
            };
            let files = vec![TorrentFileInfo {
                index: 0,
                name: file_name.clone(),
                rel_path: meta.file_rel_path.clone(),
                length: file_length,
                is_video: is_video_file(&file_name),
            }];
            let active = ActiveState {
                info_hash: ih.clone(),
                title,
                file_name: file_name.clone(),
                file_rel_path: meta.file_rel_path.clone(),
                file_index: 0,
                prefetched_file_index: None,
                file_length,
                token: token.clone(),
                handle: None,
                is_local: true,
                is_batch: false,
                state: "streaming".to_string(),
                error: String::new(),
                files,
            };

            {
                let mut inner = self.inner.lock();
                if let Some(m) = inner.meta.get_mut(&ih) {
                    m.last_watched_at = now_rfc3339();
                }
                inner.paused_for_leech = false;
                inner.streams.insert(
                    token.clone(),
                    StreamSource::Local {
                        path,
                        file_name: file_name.clone(),
                    },
                );
                inner.active = Some(active);
                inner.dirty = true;
            }
            self.persist_index_async().await;
            self.schedule_reconcile_seeds();

            return Ok(ActivePlayTarget {
                url: self.stream_url(&token),
                info_hash: ih,
                file_name,
                is_local: true,
                is_batch: false,
            });
        }

        if !meta.magnet_uri.trim().is_empty() {
            let magnet = meta.magnet_uri.clone();
            return self.start_magnet_with_meta(&magnet, meta).await;
        }
        if !exists {
            bail!(
                "cached file for {:?} is missing on disk and no magnet URI is saved",
                ih
            );
        }
        bail!(
            "cached file for {:?} is incomplete and no magnet URI is saved",
            ih
        );
    }

    pub async fn stop_active(&self) {
        let (active, had_prefetch) = {
            let mut inner = self.inner.lock();
            let mut active = inner.active.take();
            let had_prefetch = if let Some(ref mut a) = active {
                inner.streams.remove(&a.token);
                a.prefetched_file_index.take().is_some()
            } else {
                false
            };
            inner.paused_for_leech = false;
            if active.is_some() {
                inner.dirty = true;
            }
            (active, had_prefetch)
        };

        if let Some(active) = active {
            if let Some(handle) = active.handle.clone() {
                let ih = active.info_hash.clone();
                let active_download = {
                    let inner = self.inner.lock();
                    inner
                        .downloads
                        .get(&ih)
                        .map(|d| d.state == "metadata" || d.state == "downloading")
                        .unwrap_or(false)
                };
                if !active_download {
                    if had_prefetch {
                        let only: HashSet<usize> = [active.file_index].into_iter().collect();
                        let _ = self.session.update_only_files(&handle, &only).await;
                    }
                    self.pause_handle(&handle).await;
                    let seedable = {
                        let inner = self.inner.lock();
                        inner
                            .meta
                            .get(&ih)
                            .map(|m| seed_eligible_base(m, &inner.seed_cfg))
                            .unwrap_or(false)
                    };
                    if !seedable {
                        self.release_torrent_if_unused(&ih, handle).await;
                    }
                }
            }
        } else {
            self.persist_index_async().await;
            return;
        }

        self.persist_index_async().await;
        self.schedule_reconcile_seeds();
    }

    pub fn active_stats(&self) -> Option<StreamStats> {
        let (
            info_hash,
            title,
            file_name,
            file_index,
            file_length,
            token,
            handle,
            is_local,
        ) = {
            let inner = self.inner.lock();
            let a = inner.active.as_ref()?;
            (
                a.info_hash.clone(),
                a.title.clone(),
                a.file_name.clone(),
                a.file_index,
                a.file_length,
                a.token.clone(),
                a.handle.clone(),
                a.is_local,
            )
        };

        if is_local {
            return Some(StreamStats {
                state: "streaming".to_string(),
                title,
                info_hash,
                file_name,
                file_index,
                file_length,
                num_peers: 0,
                download_rate: 0.0,
                downloaded_bytes: file_length,
                buffer_percent: 100.0,
                ready: true,
                error: String::new(),
            });
        }

        let handle = handle?;
        let tstats = handle.stats();
        let completed = tstats
            .file_progress
            .get(file_index)
            .copied()
            .unwrap_or(0)
            .min(file_length);
        let buffer_percent = if file_length > 0 {
            (completed as f64 * 100.0 / file_length as f64).clamp(0.0, 100.0)
        } else {
            0.0
        };
        let download_rate = handle
            .live()
            .map(|live| live.down_speed_estimator().bps() as f64)
            .unwrap_or(0.0);
        let num_peers = tstats
            .live
            .as_ref()
            .map(|live| {
                (live.snapshot.peer_stats.live + live.snapshot.peer_stats.connecting) as usize
            })
            .unwrap_or(0);
        let error = tstats.error.clone().unwrap_or_default();
        let state = if !error.is_empty() || matches!(tstats.state, TorrentStatsState::Error) {
            "error"
        } else if tstats.live.is_some() || (file_length > 0 && completed >= file_length) {
            "streaming"
        } else {
            "buffering"
        };

        {
            let mut inner = self.inner.lock();
            let mut dirty = false;
            if update_progress_meta_locked(&mut inner.meta, &info_hash, completed, completed) {
                dirty = true;
            }
            if let Some(a) = inner.active.as_mut() {
                if a.token == token {
                    a.state = state.to_string();
                    a.error = error.clone();
                }
            }
            if dirty {
                inner.dirty = true;
            }
        }

        Some(StreamStats {
            state: state.to_string(),
            title,
            info_hash,
            file_name,
            file_index,
            file_length,
            num_peers,
            download_rate,
            downloaded_bytes: completed,
            buffer_percent,
            ready: error.is_empty(),
            error,
        })
    }

    pub fn batch_episodes(&self, target_season: i32) -> Vec<BatchEpisode> {
        let active = {
            let inner = self.inner.lock();
            inner.active.clone()
        };
        let Some(active) = active else {
            return Vec::new();
        };
        let candidates = extract_batch_candidates(&active.files, target_season);
        if candidates.is_empty() {
            return Vec::new();
        }
        if active.is_local {
            return candidates
                .into_iter()
                .map(|c| {
                    let completed = c.length;
                    BatchEpisode {
                        file_index: c.file_index,
                        file_name: c.file_name,
                        season: c.season,
                        episode: c.episode,
                        length: c.length,
                        completed,
                        percent: if c.length > 0 { 100.0 } else { 0.0 },
                    }
                })
                .collect();
        }

        let progress = active
            .handle
            .as_ref()
            .map(|h| h.stats().file_progress)
            .unwrap_or_default();

        candidates
            .into_iter()
            .map(|c| {
                let completed = progress
                    .get(c.file_index)
                    .copied()
                    .unwrap_or(0)
                    .min(c.length);
                let percent = if c.length > 0 {
                    (completed as f64 * 100.0 / c.length as f64).clamp(0.0, 100.0)
                } else {
                    0.0
                };
                BatchEpisode {
                    file_index: c.file_index,
                    file_name: c.file_name,
                    season: c.season,
                    episode: c.episode,
                    length: c.length,
                    completed,
                    percent,
                }
            })
            .collect()
    }

    pub async fn switch_batch_file(&self, file_index: usize) -> anyhow::Result<ActivePlayTarget> {
        let active = {
            let inner = self.inner.lock();
            inner.active.clone()
        }
        .ok_or_else(|| anyhow!("no active stream"))?;

        if active.is_local {
            if file_index != 0 && file_index != active.file_index {
                bail!("file index {file_index} out of range for local file");
            }
            let url = self.stream_url(&active.token);
            return Ok(ActivePlayTarget {
                url,
                info_hash: active.info_hash,
                file_name: active.file_name,
                is_local: true,
                is_batch: false,
            });
        }

        let handle = active
            .handle
            .clone()
            .ok_or_else(|| anyhow!("active torrent handle missing"))?;
        let file = active
            .files
            .iter()
            .find(|f| f.index == file_index)
            .cloned()
            .ok_or_else(|| anyhow!("file index {file_index} out of range"))?;

        let only: HashSet<usize> = [file_index].into_iter().collect();
        self.session
            .update_only_files(&handle, &only)
            .await
            .context("select batch episode file")?;
        if handle.is_paused() {
            let _ = self.session.unpause(&handle).await;
        }

        let token = {
            let mut inner = self.inner.lock();
            let valid = inner
                .active
                .as_ref()
                .map(|a| a.token == active.token)
                .unwrap_or(false);
            if !valid {
                bail!("active session changed");
            }
            let old_token = inner
                .active
                .as_ref()
                .map(|a| a.token.clone())
                .unwrap_or_default();
            inner.next_token = inner.next_token.wrapping_add(1);
            let token = format!("{}-{}", inner.next_token, active.info_hash);
            inner.streams.remove(&old_token);
            if let Some(a) = inner.active.as_mut() {
                a.token = token.clone();
                a.file_index = file.index;
                a.prefetched_file_index = None;
                a.file_name = file.name.clone();
                a.file_rel_path = file.rel_path.clone();
                a.file_length = file.length;
            }
            inner.streams.insert(
                token.clone(),
                StreamSource::Torrent {
                    handle: handle.clone(),
                    file_index: file.index,
                    file_length: file.length,
                    file_name: file.name.clone(),
                },
            );
            let _ = update_file_meta_locked(
                &mut inner.meta,
                &active.info_hash,
                &file.name,
                &file.rel_path,
                file.index,
                file.length,
            );
            if let Some(m) = inner.meta.get_mut(&active.info_hash) {
                m.last_watched_at = now_rfc3339();
            }
            inner.dirty = true;
            token
        };
        self.persist_index_async().await;

        Ok(ActivePlayTarget {
            url: self.stream_url(&token),
            info_hash: active.info_hash,
            file_name: file.name,
            is_local: false,
            is_batch: active.is_batch,
        })
    }

    pub async fn prefetch_batch_file(&self, file_index: usize) -> anyhow::Result<()> {
        let active = {
            let inner = self.inner.lock();
            inner.active.clone()
        };
        let Some(active) = active else {
            return Ok(());
        };
        if active.is_local {
            return Ok(());
        }
        let Some(handle) = active.handle.clone() else {
            return Ok(());
        };
        if file_index == active.file_index || active.prefetched_file_index == Some(file_index) {
            return Ok(());
        }
        if !active.files.iter().any(|f| f.index == file_index) {
            bail!("file index {file_index} out of range");
        }

        let only = HashSet::from([active.file_index, file_index]);
        self.session
            .update_only_files(&handle, &only)
            .await
            .context("prefetch batch episode file")?;

        {
            let mut inner = self.inner.lock();
            if let Some(a) = inner.active.as_mut() {
                if a.token == active.token && a.file_index == active.file_index {
                    a.prefetched_file_index = Some(file_index);
                }
            }
        }
        Ok(())
    }

    pub async fn clear_prefetch(&self) {
        let target = {
            let mut inner = self.inner.lock();
            let Some(a) = inner.active.as_mut() else {
                return;
            };
            if a.prefetched_file_index.is_none() {
                return;
            }
            match a.handle.clone() {
                Some(handle) => Some((a.token.clone(), a.file_index, handle)),
                None => {
                    a.prefetched_file_index = None;
                    None
                }
            }
        };
        let Some((token, file_index, handle)) = target else {
            return;
        };

        let only = HashSet::from([file_index]);
        let _ = self.session.update_only_files(&handle, &only).await;

        let mut inner = self.inner.lock();
        if let Some(a) = inner.active.as_mut() {
            if a.token == token && a.file_index == file_index {
                a.prefetched_file_index = None;
            }
        }
    }

    // -----------------------------------------------------------------------
    // Permanent background downloads (max 2 active + queue)
    // -----------------------------------------------------------------------

    pub async fn start_download(
        &self,
        magnet_uri: &str,
        mut meta: CacheMeta,
    ) -> anyhow::Result<String> {
        let magnet = magnet_uri.trim();
        if magnet.is_empty() {
            bail!("magnet URI is required");
        }
        let parsed = Magnet::parse(magnet).context("parse magnet")?;
        let id20 = parsed
            .as_id20()
            .context("magnet link didn't contain a BTv1 info hash")?;
        let ih = id20.as_string().to_ascii_lowercase();

        meta.info_hash = ih.clone();
        meta.magnet_uri = magnet.to_string();
        meta.pinned = true;
        if meta.kind.trim().is_empty() {
            meta.kind = "movie".to_string();
        }
        if meta.title.trim().is_empty() {
            if let Some(name) = parsed.name.clone() {
                if !name.trim().is_empty() {
                    meta.title = name;
                }
            }
        }
        if meta.last_watched_at.is_empty() {
            meta.last_watched_at = now_rfc3339();
        }
        if meta.created_at.is_empty() {
            meta.created_at = now_rfc3339();
        }

        let already_complete = {
            let mut inner = self.inner.lock();
            if let Some(cur) = inner.downloads.get(&ih) {
                if cur.state != "failed" {
                    return Ok(ih);
                }
            }
            inner.downloads.remove(&ih);
            let complete = inner.meta.get(&ih).map(|m| m.complete()).unwrap_or(false);
            if complete {
                let _ = upsert_meta_locked(&mut inner.meta, meta.clone());
                if let Some(m) = inner.meta.get_mut(&ih) {
                    m.pinned = true;
                }
                inner.dirty = true;
            }
            complete
        };
        if already_complete {
            self.persist_index_async().await;
            return Ok(ih);
        }

        let (tx, _rx) = watch::channel(false);
        {
            let mut inner = self.inner.lock();
            let effective = upsert_meta_locked(&mut inner.meta, meta.clone());
            if let Some(m) = inner.meta.get_mut(&ih) {
                m.pinned = true;
            }
            let title = if !effective.title.trim().is_empty() {
                effective.title.clone()
            } else {
                meta.title.clone()
            };
            let mut entry_meta = meta.clone();
            entry_meta.title = title.clone();
            entry_meta.pinned = true;
            let downloaded = entry_meta.bytes_completed;
            let length = entry_meta.file_length;
            let percent = if length > 0 {
                (downloaded as f64 * 100.0 / length as f64).clamp(0.0, 100.0)
            } else {
                0.0
            };
            let entry = DownloadEntry {
                info_hash: ih.clone(),
                title,
                kind: entry_meta.kind.clone(),
                media_id: entry_meta.media_id,
                poster_path: entry_meta.poster_path.clone(),
                quality: entry_meta.quality.clone(),
                magnet_uri: magnet.to_string(),
                meta: entry_meta,
                state: "queued".to_string(),
                downloaded_bytes: downloaded,
                file_length: length,
                download_rate: 0.0,
                percent,
                error: String::new(),
                queued_at: Instant::now(),
                cancel_tx: tx,
            };
            inner.downloads.insert(ih.clone(), entry);
            inner.dirty = true;
        }
        self.persist_index_async().await;
        self.promote_queued_downloads();
        Ok(ih)
    }

    pub async fn cancel_download(&self, info_hash: &str) {
        let Some(ih) = normalize_info_hash(info_hash) else {
            return;
        };
        let removed = {
            let mut inner = self.inner.lock();
            let removed = inner.downloads.remove(&ih);
            if let Some(entry) = &removed {
                let _ = entry.cancel_tx.send(true);
            }
            removed
        };
        if removed.is_some() {
            self.promote_queued_downloads();
            self.persist_index_async().await;
            self.schedule_reconcile_seeds();
        }
    }

    pub fn active_downloads(&self) -> Vec<DownloadStatus> {
        let mut out = {
            let inner = self.inner.lock();
            inner
                .downloads
                .values()
                .filter(|d| is_live_download_state(&d.state))
                .map(|d| d.status())
                .collect::<Vec<_>>()
        };
        out.sort_by(|a, b| {
            let ta = a.title.to_lowercase();
            let tb = b.title.to_lowercase();
            ta.cmp(&tb).then_with(|| a.info_hash.cmp(&b.info_hash))
        });
        out
    }

    pub fn download_for_media(&self, kind: &str, media_id: i64) -> Option<DownloadStatus> {
        if media_id <= 0 {
            return None;
        }
        let want_kind = kind.trim().to_lowercase();
        {
            let inner = self.inner.lock();
            let mut best: Option<DownloadStatus> = None;
            for dl in inner.downloads.values() {
                if dl.media_id != media_id {
                    continue;
                }
                let dl_kind = if dl.kind.trim().is_empty() {
                    "movie"
                } else {
                    dl.kind.as_str()
                };
                if !want_kind.is_empty() && dl_kind != want_kind {
                    continue;
                }
                let st = dl.status();
                let replace = match &best {
                    None => true,
                    Some(cur) => cur.state == "failed" && st.state != "failed",
                };
                if replace {
                    best = Some(st);
                }
            }
            if let Some(st) = best {
                return Some(st);
            }
        }

        let mut best_meta: Option<CacheMeta> = None;
        {
            let inner = self.inner.lock();
            for m in inner.meta.values() {
                if !m.pinned || m.media_id != media_id {
                    continue;
                }
                let item_kind = cache_item_kind(m);
                if !want_kind.is_empty() && item_kind != want_kind {
                    continue;
                }
                let better = match &best_meta {
                    None => true,
                    Some(cur) => cache_meta_preferred(m, cur),
                };
                if better {
                    best_meta = Some(m.clone());
                }
            }
        }
        let meta = best_meta?;
        let kind = cache_item_kind(&meta).to_string();
        let mut st = DownloadStatus {
            info_hash: normalize_info_hash(&meta.info_hash).unwrap_or(meta.info_hash.clone()),
            title: meta.title.clone(),
            kind,
            media_id: meta.media_id,
            poster_path: meta.poster_path.clone(),
            quality: meta.quality.clone(),
            ..Default::default()
        };
        if meta.complete() {
            st.state = "completed".to_string();
            st.downloaded_bytes = meta.file_length;
            st.file_length = meta.file_length;
            st.percent = 100.0;
        } else {
            st.state = "paused".to_string();
            st.downloaded_bytes = meta.bytes_completed;
            st.file_length = meta.file_length;
            st.percent = meta.percent();
        }
        Some(st)
    }

    // -----------------------------------------------------------------------
    // Cache and seeding controls
    // -----------------------------------------------------------------------

    pub fn list_cache(&self) -> Vec<CacheMeta> {
        let mut out = {
            let inner = self.inner.lock();
            inner
                .meta
                .values()
                .filter(|m| {
                    m.pinned || m.disk_bytes > 0 || m.bytes_completed > 0 || m.file_length > 0
                })
                .cloned()
                .collect::<Vec<_>>()
        };
        out.sort_by(|a, b| {
            b.last_watched_at
                .cmp(&a.last_watched_at)
                .then_with(|| b.created_at.cmp(&a.created_at))
                .then_with(|| a.info_hash.cmp(&b.info_hash))
        });
        out
    }

    pub fn cache_summary(&self) -> CacheSummary {
        let inner = self.inner.lock();
        let mut used = 0u64;
        let mut pinned = 0u64;
        for m in inner.meta.values() {
            used = used.saturating_add(m.disk_bytes);
            if m.pinned {
                pinned = pinned.saturating_add(m.disk_bytes);
            }
        }
        CacheSummary {
            enabled: inner.cap_bytes > 0,
            dir: self.cache_dir.to_string_lossy().into_owned(),
            used_bytes: used,
            pinned_bytes: pinned,
            cap_bytes: inner.cap_bytes,
            item_count: inner.meta.len(),
        }
    }

    pub fn set_cache_cap_bytes(&self, cap: u64) {
        {
            let mut inner = self.inner.lock();
            inner.cap_bytes = cap;
        }
        let exclude = {
            let inner = self.inner.lock();
            inner.active.as_ref().map(|a| a.info_hash.clone())
        };
        self.enforce_cache_cap_sync(exclude.as_deref());
    }

    pub fn set_pinned(&self, info_hash: &str, pinned: bool) {
        let Some(ih) = normalize_info_hash(info_hash) else {
            return;
        };
        let changed = {
            let mut inner = self.inner.lock();
            if let Some(m) = inner.meta.get_mut(&ih) {
                if m.pinned != pinned {
                    m.pinned = pinned;
                    inner.dirty = true;
                    true
                } else {
                    false
                }
            } else {
                false
            }
        };
        if changed {
            self.schedule_persist_index();
        }
    }

    pub fn save_resume(&self, info_hash: &str, seconds: f64) {
        let Some(ih) = normalize_info_hash(info_hash) else {
            return;
        };
        let sec = if seconds < 0.0 { 0.0 } else { seconds };
        let mut inner = self.inner.lock();
        if let Some(m) = inner.meta.get_mut(&ih) {
            m.resume_seconds = sec;
            m.last_watched_at = now_rfc3339();
            inner.dirty = true;
        }
    }

    pub async fn delete_cache_item(&self, info_hash: &str) -> anyhow::Result<()> {
        let ih = normalize_info_hash(info_hash).ok_or_else(|| anyhow!("invalid info hash"))?;

        let is_active = {
            let inner = self.inner.lock();
            inner
                .active
                .as_ref()
                .map(|a| a.info_hash == ih)
                .unwrap_or(false)
        };
        if is_active {
            self.stop_active().await;
        }
        self.cancel_download(&ih).await;

        let seed_handle = {
            let mut inner = self.inner.lock();
            inner.seeds.remove(&ih).and_then(|e| e.handle)
        };
        if let Some(handle) = seed_handle {
            self.pause_handle(&handle).await;
        }
        if let Ok(id) = Id20::from_str(&ih) {
            let _ = self.session.delete(TorrentIdOrHash::Hash(id), false).await;
        }

        {
            let mut inner = self.inner.lock();
            inner.meta.remove(&ih);
            inner.dirty = true;
        }
        let dir = self.item_dir(&ih);
        remove_dir_all_offloaded(dir, "remove cache item").await?;
        self.persist_index_async().await;
        self.schedule_reconcile_seeds();
        Ok(())
    }

    pub async fn clear_unpinned(&self) -> anyhow::Result<()> {
        let active_ih = {
            let inner = self.inner.lock();
            inner.active.as_ref().map(|a| a.info_hash.clone())
        };
        let mut to_delete = Vec::new();
        {
            let inner = self.inner.lock();
            for (ih, m) in inner.meta.iter() {
                if !m.pinned && active_ih.as_deref() != Some(ih.as_str()) {
                    to_delete.push(ih.clone());
                }
            }
        }
        for ih in to_delete {
            self.delete_cache_item(&ih).await?;
        }
        Ok(())
    }

    pub fn seed_summary(&self) -> SeedSummary {
        let (enabled, paused_for_leech, active_count, upload_rate, handles) = {
            let inner = self.inner.lock();
            let mut active_count = 0usize;
            let mut upload_rate = 0.0f64;
            let mut handles: Vec<(String, u64, Arc<ManagedTorrent>)> = Vec::new();
            for (ih, entry) in inner.seeds.iter() {
                if entry.state == "seeding" {
                    active_count += 1;
                    upload_rate += entry.upload_rate;
                }
                if let Some(h) = &entry.handle {
                    handles.push((ih.clone(), entry.base_uploaded, h.clone()));
                }
            }
            (
                inner.seed_cfg.enabled,
                inner.paused_for_leech,
                active_count,
                upload_rate,
                handles,
            )
        };

        let mut live_totals: HashMap<String, u64> = HashMap::with_capacity(handles.len());
        for (ih, base, handle) in handles {
            let live = handle.stats().uploaded_bytes;
            live_totals.insert(ih, base.saturating_add(live));
        }
        let total_uploaded = {
            let inner = self.inner.lock();
            let mut total = 0u64;
            for (ih, m) in inner.meta.iter() {
                let live = live_totals.get(ih).copied().unwrap_or(0);
                total = total.saturating_add(m.uploaded_bytes.max(live));
            }
            total
        };

        SeedSummary {
            enabled,
            active_count,
            paused_for_leech,
            upload_rate,
            total_uploaded,
        }
    }

    pub fn seed_status(&self, info_hash: &str) -> SeedItemStatus {
        let ih = normalize_info_hash(info_hash).unwrap_or_default();
        let mut out = SeedItemStatus {
            info_hash: ih.clone(),
            state: "idle".to_string(),
            upload_rate: 0.0,
            uploaded_bytes: 0,
            ratio: 0.0,
        };
        if ih.is_empty() {
            return out;
        }
        let (meta_opt, entry_opt, cfg, paused_leech) = {
            let inner = self.inner.lock();
            (
                inner.meta.get(&ih).cloned(),
                inner.seeds.get(&ih).cloned(),
                inner.seed_cfg.clone(),
                inner.paused_for_leech,
            )
        };
        let Some(meta) = meta_opt else {
            return out;
        };

        let mut uploaded = meta.uploaded_bytes;
        let mut rate = 0.0;
        let mut entry_state = None;
        if let Some(entry) = entry_opt {
            if let Some(h) = entry.handle.clone() {
                let live = h.stats().uploaded_bytes;
                let total = entry.base_uploaded.saturating_add(live);
                if total > uploaded {
                    uploaded = total;
                }
            }
            rate = entry.upload_rate;
            entry_state = Some(entry.state);
        }
        let ratio = if meta.file_length > 0 {
            uploaded as f64 / meta.file_length as f64
        } else {
            0.0
        };
        out.uploaded_bytes = uploaded;
        out.ratio = ratio;

        if !meta.complete() {
            out.state = "idle".to_string();
            return out;
        }
        if meta.seed_paused {
            out.state = "paused_user".to_string();
            return out;
        }
        if !(cfg.enabled || meta.seed_forced) {
            out.state = "idle".to_string();
            return out;
        }
        if cfg.max_seed_ratio > 0.0
            && (meta.seed_ratio() >= cfg.max_seed_ratio || ratio >= cfg.max_seed_ratio)
        {
            out.state = "ratio_reached".to_string();
            return out;
        }
        if let Some(st) = entry_state {
            out.state = st;
            out.upload_rate = rate;
            return out;
        }
        if paused_leech {
            out.state = "paused_leech".to_string();
        }
        out
    }

    pub fn set_seed_config(&self, cfg: SeedConfig) {
        let cfg = normalize_seed_config(cfg);
        let upload_bps = if cfg.max_upload_kbps > 0 {
            NonZeroU32::new((cfg.max_upload_kbps as u32).saturating_mul(1024))
        } else {
            None
        };
        {
            let mut inner = self.inner.lock();
            inner.seed_cfg = cfg;
        }
        self.session.ratelimits.set_upload_bps(upload_bps);
        self.schedule_reconcile_seeds();
    }

    pub fn toggle_item_seed(&self, info_hash: &str) -> bool {
        let Some(ih) = normalize_info_hash(info_hash) else {
            return false;
        };
        let new_state = {
            let mut inner = self.inner.lock();
            let cfg = inner.seed_cfg.clone();
            let Some(meta) = inner.meta.get(&ih).cloned() else {
                return false;
            };
            let currently_wanted = !meta.seed_paused && (cfg.enabled || meta.seed_forced);
            let (forced, paused, new_state) = if currently_wanted {
                (false, true, false)
            } else {
                (true, false, true)
            };
            if let Some(m) = inner.meta.get_mut(&ih) {
                m.seed_forced = forced;
                m.seed_paused = paused;
            }
            inner.dirty = true;
            new_state
        };
        self.schedule_persist_index();
        self.schedule_reconcile_seeds();
        new_state
    }

    // -----------------------------------------------------------------------
    // Internal helpers
    // -----------------------------------------------------------------------

    fn item_dir(&self, ih: &str) -> PathBuf {
        self.cache_dir.join(ih)
    }

    fn torrent_data_dir(&self, ih: &str) -> PathBuf {
        self.item_dir(ih).join("data")
    }

    fn stream_url(&self, token: &str) -> String {
        format!("http://127.0.0.1:{}/stream/{}", self.http_port, token)
    }

    fn persist_index(&self) {
        let snap = {
            let mut inner = self.inner.lock();
            if !inner.dirty {
                return;
            }
            inner.dirty = false;
            inner.meta.clone()
        };
        let data = match serde_json::to_vec(&snap) {
            Ok(d) => d,
            Err(_) => {
                self.inner.lock().dirty = true;
                return;
            }
        };
        if !write_index_file(&self.cache_dir, &data) {
            self.inner.lock().dirty = true;
        }
    }

    async fn persist_index_async(&self) {
        let snap = {
            let mut inner = self.inner.lock();
            if !inner.dirty {
                return;
            }
            inner.dirty = false;
            inner.meta.clone()
        };
        let cache_dir = self.cache_dir.clone();
        let ok = tokio::task::spawn_blocking(move || match serde_json::to_vec(&snap) {
            Ok(data) => write_index_file(&cache_dir, &data),
            Err(_) => false,
        })
        .await
        .unwrap_or(false);
        if !ok {
            self.inner.lock().dirty = true;
        }
    }

    fn schedule_persist_index(&self) {
        match tokio::runtime::Handle::try_current() {
            Ok(rt) => {
                let Some(me) = self.self_weak.get().and_then(Weak::upgrade) else {
                    self.persist_index();
                    return;
                };
                rt.spawn(async move {
                    me.persist_index_async().await;
                });
            }
            Err(_) => self.persist_index(),
        }
    }

    fn enforce_cache_cap_sync(&self, exclude: Option<&str>) -> Vec<String> {
        let evicted = {
            let mut inner = self.inner.lock();
            let active_seeds: HashSet<String> = inner
                .seeds
                .iter()
                .filter(|(_, s)| s.state == "seeding")
                .map(|(ih, _)| ih.clone())
                .collect();
            let plan = plan_lru_evictions(&inner.meta, inner.cap_bytes, exclude, &active_seeds);
            if plan.is_empty() {
                return Vec::new();
            }
            for ih in &plan {
                inner.meta.remove(ih);
                inner.seeds.remove(ih);
            }
            inner.dirty = true;
            plan
        };
        let dirs: Vec<PathBuf> = evicted.iter().map(|ih| self.item_dir(ih)).collect();
        remove_dirs_background(dirs);
        self.schedule_persist_index();
        for ih in &evicted {
            self.spawn_forget_torrent(ih);
        }
        evicted
    }

    fn spawn_forget_torrent(&self, ih: &str) {
        let Ok(id) = Id20::from_str(ih) else {
            return;
        };
        let session = self.session.clone();
        if let Ok(rt) = tokio::runtime::Handle::try_current() {
            rt.spawn(async move {
                let _ = session.delete(TorrentIdOrHash::Hash(id), false).await;
            });
        }
    }

    fn schedule_reconcile_seeds(&self) {
        if self.reconcile_scheduled.swap(true, Ordering::AcqRel) {
            return;
        }
        let Some(me) = self.self_weak.get().and_then(Weak::upgrade) else {
            self.reconcile_scheduled.store(false, Ordering::Release);
            return;
        };
        match tokio::runtime::Handle::try_current() {
            Ok(rt) => {
                rt.spawn(async move {
                    me.reconcile_seeds().await;
                    me.reconcile_scheduled.store(false, Ordering::Release);
                });
            }
            Err(_) => {
                self.reconcile_scheduled.store(false, Ordering::Release);
            }
        }
    }

    async fn pause_handle(&self, handle: &Arc<ManagedTorrent>) {
        if !handle.is_paused() {
            let _ = self.session.pause(handle).await;
        }
    }

    async fn release_torrent_if_unused(&self, ih: &str, handle: Arc<ManagedTorrent>) {
        let keep = {
            let inner = self.inner.lock();
            let active_same = inner
                .active
                .as_ref()
                .and_then(|a| a.handle.as_ref())
                .map(|h| h.info_hash() == handle.info_hash())
                .unwrap_or(false);
            let dl_active = inner
                .downloads
                .get(ih)
                .map(|d| d.state == "metadata" || d.state == "downloading")
                .unwrap_or(false);
            let seed_handle = inner
                .seeds
                .get(ih)
                .and_then(|s| s.handle.as_ref())
                .map(|h| h.info_hash() == handle.info_hash())
                .unwrap_or(false);
            let seedable = inner
                .meta
                .get(ih)
                .map(|m| seed_eligible_base(m, &inner.seed_cfg))
                .unwrap_or(false);
            active_same || dl_active || seed_handle || seedable
        };
        if !keep {
            let _ = self
                .session
                .delete(TorrentIdOrHash::Hash(handle.info_hash()), false)
                .await;
        }
    }

    fn handle_owned_by_active_or_download(&self, ih: &str, handle: &Arc<ManagedTorrent>) -> bool {
        let inner = self.inner.lock();
        let active = inner
            .active
            .as_ref()
            .and_then(|a| a.handle.as_ref())
            .map(|h| h.info_hash() == handle.info_hash())
            .unwrap_or(false);
        let dl = inner
            .downloads
            .get(ih)
            .map(|d| d.state == "metadata" || d.state == "downloading")
            .unwrap_or(false);
        active || dl
    }

    fn download_entry_state(&self, ih: &str) -> Option<String> {
        let inner = self.inner.lock();
        inner.downloads.get(ih).map(|d| d.state.clone())
    }

    fn spawn_download_task(&self, ih: &str) {
        let Some(me) = self.self_weak.get().and_then(Weak::upgrade) else {
            return;
        };
        let ih = ih.to_string();
        match tokio::runtime::Handle::try_current() {
            Ok(rt) => {
                rt.spawn(async move {
                    me.run_download(ih).await;
                });
            }
            Err(_) => {
                let mut inner = self.inner.lock();
                if let Some(e) = inner.downloads.get_mut(ih.as_str()) {
                    e.state = "failed".to_string();
                    e.error = "no async runtime".to_string();
                }
                inner.dirty = true;
            }
        }
    }

    fn promote_queued_downloads(&self) {
        let mut to_spawn = Vec::new();
        {
            let mut inner = self.inner.lock();
            loop {
                if self.shutting_down.load(Ordering::Acquire) {
                    break;
                }
                let active = inner
                    .downloads
                    .values()
                    .filter(|d| d.state == "metadata" || d.state == "downloading")
                    .count();
                if active >= MAX_ACTIVE_DOWNLOADS {
                    break;
                }
                let next = inner
                    .downloads
                    .iter()
                    .filter(|(_, d)| d.state == "queued")
                    .min_by(|a, b| a.1.queued_at.cmp(&b.1.queued_at).then_with(|| a.0.cmp(b.0)))
                    .map(|(ih, _)| ih.clone());
                let Some(ih) = next else {
                    break;
                };
                let mut started = false;
                if let Some(entry) = inner.downloads.get_mut(&ih) {
                    entry.state = "metadata".to_string();
                    entry.error.clear();
                    entry.download_rate = 0.0;
                    entry.percent = 0.0;
                    started = true;
                }
                if started {
                    inner.dirty = true;
                    to_spawn.push(ih);
                }
            }
        }
        for ih in to_spawn {
            self.spawn_download_task(&ih);
        }
    }

    fn fail_download(&self, ih: &str, err: &str) {
        let mut inner = self.inner.lock();
        if let Some(entry) = inner.downloads.get_mut(ih) {
            entry.state = "failed".to_string();
            entry.error = err.to_string();
            entry.download_rate = 0.0;
        }
    }

    async fn finish_cancelled_download(&self, ih: &str, handle: &Arc<ManagedTorrent>) {
        let idx = {
            let inner = self.inner.lock();
            inner.meta.get(ih).map(|m| m.file_index).unwrap_or(0)
        };
        let stats = handle.stats();
        let completed = stats.file_progress.get(idx).copied().unwrap_or(0);
        {
            let mut inner = self.inner.lock();
            if update_progress_meta_locked(&mut inner.meta, ih, completed, completed) {
                inner.dirty = true;
            }
        }
        self.persist_index_async().await;
        self.release_torrent_if_unused(ih, handle.clone()).await;
        self.promote_queued_downloads();
        self.schedule_reconcile_seeds();
    }

    async fn run_download(&self, ih: String) {
        let (magnet_uri, mut cancel_rx) = {
            let inner = self.inner.lock();
            let Some(entry) = inner.downloads.get(&ih) else {
                return;
            };
            if entry.state != "metadata" {
                return;
            }
            (entry.magnet_uri.clone(), entry.cancel_tx.subscribe())
        };

        let dir = self.torrent_data_dir(&ih);
        let mut add_opts = AddTorrentOptions {
            paused: false,
            overwrite: true,
            output_folder: Some(dir.to_string_lossy().into_owned()),
            ..Default::default()
        };
        if magnet_tracker_count(&magnet_uri) < 3 {
            add_opts.trackers = Some(public_trackers());
        }
        let add_fut = self.session.add_torrent(
            AddTorrent::Url(Cow::Borrowed(magnet_uri.as_str())),
            Some(add_opts),
        );
        let add_result = tokio::select! {
            _ = cancel_rx.changed() => {
                self.promote_queued_downloads();
                return;
            }
            res = timeout(DOWNLOAD_METADATA_TIMEOUT, add_fut) => res,
        };
        let handle = match add_result {
            Err(_) => {
                self.fail_download(&ih, "no peers found");
                self.promote_queued_downloads();
                return;
            }
            Ok(Err(e)) => {
                self.fail_download(&ih, &format!("add magnet: {e:#}"));
                self.promote_queued_downloads();
                return;
            }
            Ok(Ok(resp)) => match resp.into_handle() {
                Some(h) => h,
                None => {
                    self.fail_download(&ih, "no downloadable torrent handle");
                    self.promote_queued_downloads();
                    return;
                }
            },
        };

        if self.download_entry_state(&ih).as_deref() != Some("metadata") {
            self.release_torrent_if_unused(&ih, handle).await;
            self.promote_queued_downloads();
            return;
        }

        // Wait for initialization while remaining responsive to cancellation.
        let init_result = loop {
            if self.download_entry_state(&ih).as_deref() != Some("metadata") {
                self.release_torrent_if_unused(&ih, handle).await;
                self.promote_queued_downloads();
                return;
            }
            match timeout(Duration::from_millis(250), handle.wait_until_initialized()).await {
                Ok(res) => break res,
                Err(_) => continue,
            }
        };
        if let Err(e) = init_result {
            self.fail_download(&ih, &format!("initialize torrent: {e:#}"));
            self.release_torrent_if_unused(&ih, handle).await;
            self.promote_queued_downloads();
            return;
        }
        if self.download_entry_state(&ih).as_deref() != Some("metadata") {
            self.release_torrent_if_unused(&ih, handle).await;
            self.promote_queued_downloads();
            return;
        }

        let files = match torrent_files(&handle) {
            Ok(f) => f,
            Err(e) => {
                self.fail_download(&ih, &format!("read torrent metadata: {e:#}"));
                self.release_torrent_if_unused(&ih, handle).await;
                self.promote_queued_downloads();
                return;
            }
        };
        let Some(best_idx) = select_best_file(&files) else {
            self.fail_download(&ih, "no downloadable video file in torrent");
            self.release_torrent_if_unused(&ih, handle).await;
            self.promote_queued_downloads();
            return;
        };
        let file = files[best_idx].clone();

        let only: HashSet<usize> = [best_idx].into_iter().collect();
        let _ = self.session.update_only_files(&handle, &only).await;

        let current_title = {
            let inner = self.inner.lock();
            inner
                .downloads
                .get(&ih)
                .map(|d| d.title.clone())
                .unwrap_or_default()
        };
        let handle_name = handle.name().unwrap_or_default();
        let title = if !current_title.trim().is_empty() {
            current_title
        } else if !handle_name.trim().is_empty() {
            handle_name
        } else {
            file.name.clone()
        };

        let entry_present = {
            let mut inner = self.inner.lock();
            if let Some(entry) = inner.downloads.get_mut(&ih) {
                entry.state = "downloading".to_string();
                entry.title = title.clone();
                entry.file_length = file.length;
                entry.downloaded_bytes = 0;
                entry.percent = 0.0;
                entry.error.clear();
                entry.meta.title = title.clone();
                entry.meta.file_name = file.name.clone();
                entry.meta.file_rel_path = file.rel_path.clone();
                entry.meta.file_index = best_idx;
                entry.meta.file_length = file.length;
                entry.meta.pinned = true;
                let _ = upsert_meta_locked(
                    &mut inner.meta,
                    CacheMeta {
                        info_hash: ih.clone(),
                        title: title.clone(),
                        ..Default::default()
                    },
                );
                update_file_meta_locked(
                    &mut inner.meta,
                    &ih,
                    &file.name,
                    &file.rel_path,
                    best_idx,
                    file.length,
                );
                if let Some(m) = inner.meta.get_mut(&ih) {
                    m.pinned = true;
                }
                inner.dirty = true;
                true
            } else {
                false
            }
        };
        if !entry_present {
            self.release_torrent_if_unused(&ih, handle).await;
            self.promote_queued_downloads();
            return;
        }
        self.persist_index_async().await;

        let mut last_time = Instant::now();
        let mut last_bytes = 0u64;
        let mut rate = 0.0f64;
        loop {
            if self.download_entry_state(&ih).as_deref() != Some("downloading") {
                self.finish_cancelled_download(&ih, &handle).await;
                return;
            }
            let stats = handle.stats();
            if matches!(stats.state, TorrentStatsState::Error) {
                let err = stats.error.unwrap_or_else(|| "torrent error".to_string());
                self.fail_download(&ih, &err);
                self.release_torrent_if_unused(&ih, handle).await;
                self.promote_queued_downloads();
                return;
            }
            let completed = if file.length > 0 {
                stats
                    .file_progress
                    .get(best_idx)
                    .copied()
                    .unwrap_or(0)
                    .min(file.length)
            } else {
                stats.file_progress.get(best_idx).copied().unwrap_or(0)
            };
            let now = Instant::now();
            let dt = now.duration_since(last_time).as_secs_f64();
            if dt > 0.0 {
                let delta = completed.saturating_sub(last_bytes);
                if delta > 0 {
                    let inst = delta as f64 / dt;
                    rate = if rate == 0.0 {
                        inst
                    } else {
                        0.35 * inst + 0.65 * rate
                    };
                } else {
                    rate *= 0.65;
                    if rate < 1.0 {
                        rate = 0.0;
                    }
                }
                last_time = now;
                last_bytes = completed;
            }
            let complete = file.length > 0 && completed >= file.length;
            let pct = if file.length > 0 {
                (completed as f64 * 100.0 / file.length as f64).clamp(0.0, 100.0)
            } else {
                0.0
            };

            let cancelled = {
                let mut inner = self.inner.lock();
                if let Some(entry) = inner.downloads.get_mut(&ih) {
                    entry.downloaded_bytes = completed;
                    entry.file_length = file.length;
                    entry.download_rate = if complete { 0.0 } else { rate };
                    entry.percent = pct;
                    if complete {
                        entry.state = "completed".to_string();
                    }
                    false
                } else {
                    true
                }
            };
            if cancelled {
                self.finish_cancelled_download(&ih, &handle).await;
                return;
            }
            {
                let mut inner = self.inner.lock();
                if update_progress_meta_locked(&mut inner.meta, &ih, completed, completed) {
                    inner.dirty = true;
                }
                if complete {
                    if let Some(m) = inner.meta.get_mut(&ih) {
                        m.file_length = file.length;
                        m.bytes_completed = file.length;
                        m.disk_bytes = m.disk_bytes.max(file.length);
                        m.pinned = true;
                        m.file_name = file.name.clone();
                        m.file_rel_path = file.rel_path.clone();
                        m.file_index = best_idx;
                        if m.title.trim().is_empty() {
                            m.title = title.clone();
                        }
                    }
                    inner.downloads.remove(&ih);
                    inner.dirty = true;
                }
            }
            if complete {
                self.persist_index_async().await;
                let keep = {
                    let inner = self.inner.lock();
                    let seedable = inner
                        .meta
                        .get(&ih)
                        .map(|m| seed_eligible_base(m, &inner.seed_cfg))
                        .unwrap_or(false);
                    let active_same = inner
                        .active
                        .as_ref()
                        .and_then(|a| a.handle.as_ref())
                        .map(|h| h.info_hash() == handle.info_hash())
                        .unwrap_or(false);
                    seedable || active_same
                };
                if !keep {
                    self.release_torrent_if_unused(&ih, handle).await;
                }
                self.promote_queued_downloads();
                self.schedule_reconcile_seeds();
                return;
            }

            self.persist_index_async().await;
            tokio::select! {
                _ = tokio::time::sleep(Duration::from_millis(750)) => {}
                _ = cancel_rx.changed() => {
                    self.finish_cancelled_download(&ih, &handle).await;
                    return;
                }
            }
        }
    }

    async fn maybe_pause_completed_active(&self) {
        let (info_hash, file_index, file_length, handle, is_local) = {
            let inner = self.inner.lock();
            let Some(a) = inner.active.as_ref() else {
                return;
            };
            (
                a.info_hash.clone(),
                a.file_index,
                a.file_length,
                a.handle.clone(),
                a.is_local,
            )
        };
        if is_local {
            return;
        }
        let Some(handle) = handle else {
            return;
        };
        if handle.is_paused() {
            return;
        }
        let stats = handle.stats();
        let completed = stats
            .file_progress
            .get(file_index)
            .copied()
            .unwrap_or(0);
        if file_length == 0 || completed < file_length {
            return;
        }
        let seed_ok = {
            let inner = self.inner.lock();
            inner
                .meta
                .get(&info_hash)
                .map(|m| seed_eligible_base(m, &inner.seed_cfg))
                .unwrap_or(false)
        };
        if !seed_ok {
            self.pause_handle(&handle).await;
        }
    }

    fn sample_seeds(&self) {
        let rows: Vec<(String, Option<Arc<ManagedTorrent>>, u64, Instant)> = {
            let inner = self.inner.lock();
            inner
                .seeds
                .iter()
                .map(|(ih, e)| (ih.clone(), e.handle.clone(), e.base_uploaded, e.last_sample))
                .collect()
        };
        if rows.is_empty() {
            return;
        }
        let now = Instant::now();
        let mut live: HashMap<String, u64> = HashMap::new();
        for (ih, handle_opt, base, _) in &rows {
            if let Some(handle) = handle_opt {
                let uploaded = handle.stats().uploaded_bytes;
                live.insert(ih.clone(), base.saturating_add(uploaded));
            }
        }

        let mut need_reconcile = false;
        {
            let mut inner = self.inner.lock();
            let cfg = inner.seed_cfg.clone();
            let mut dirty = false;
            for (ih, _, _, last_sample) in &rows {
                let live_total = live.get(ih).copied().unwrap_or(0);
                let live_counter = live_total
                    .saturating_sub(inner.seeds.get(ih).map(|e| e.base_uploaded).unwrap_or(0));
                if let Some(entry) = inner.seeds.get_mut(ih) {
                    let dt = now.duration_since(*last_sample).as_secs_f64();
                    let delta = live_counter.saturating_sub(entry.last_bytes);
                    let mut rate = entry.upload_rate;
                    if dt >= 0.25 {
                        if delta > 0 {
                            let inst = delta as f64 / dt;
                            rate = if rate == 0.0 {
                                inst
                            } else {
                                0.35 * inst + 0.65 * rate
                            };
                        } else {
                            rate *= 0.65;
                            if rate < 1.0 {
                                rate = 0.0;
                            }
                        }
                        entry.last_bytes = live_counter;
                        entry.last_sample = now;
                    }
                    entry.upload_rate = if entry.state == "seeding" { rate } else { 0.0 };
                }
                if let Some(meta) = inner.meta.get_mut(ih) {
                    if live_total > meta.uploaded_bytes {
                        meta.uploaded_bytes = live_total;
                        dirty = true;
                    }
                    if cfg.max_seed_ratio > 0.0 && meta.file_length > 0 {
                        let ratio = live_total as f64 / meta.file_length as f64;
                        if ratio >= cfg.max_seed_ratio {
                            need_reconcile = true;
                        }
                    }
                }
            }
            if dirty {
                inner.dirty = true;
            }
        }
        if need_reconcile {
            self.schedule_reconcile_seeds();
        }
    }

    async fn add_seed_torrent(&self, meta: &CacheMeta) -> Option<Arc<ManagedTorrent>> {
        if meta.magnet_uri.trim().is_empty() {
            return None;
        }
        let dir = self.torrent_data_dir(&meta.info_hash);
        let mut opts = AddTorrentOptions {
            paused: false,
            overwrite: true,
            output_folder: Some(dir.to_string_lossy().into_owned()),
            ..Default::default()
        };
        if meta.file_length > 0 {
            opts.only_files = Some(vec![meta.file_index]);
        }
        if magnet_tracker_count(&meta.magnet_uri) < 3 {
            opts.trackers = Some(public_trackers());
        }
        let fut = self.session.add_torrent(
            AddTorrent::Url(Cow::Borrowed(meta.magnet_uri.as_str())),
            Some(opts),
        );
        match timeout(Duration::from_secs(30), fut).await {
            Ok(Ok(resp)) => resp.into_handle(),
            _ => None,
        }
    }

    async fn reconcile_seeds(&self) {
        let _guard = self.reconcile_lock.lock().await;
        let (cfg, active, metas, existing_seeds) = {
            let inner = self.inner.lock();
            if !inner.seed_cfg.enabled
                && inner.seeds.is_empty()
                && !inner.paused_for_leech
                && !inner.meta.values().any(|m| m.seed_forced)
            {
                return;
            }
            let active = inner.active.as_ref().map(|a| {
                (
                    a.is_local,
                    a.handle.clone(),
                    a.file_index,
                    a.file_length,
                    a.info_hash.clone(),
                )
            });
            (
                inner.seed_cfg.clone(),
                active,
                inner.meta.values().cloned().collect::<Vec<_>>(),
                inner.seeds.clone(),
            )
        };

        let leeching = match &active {
            Some((false, Some(h), file_index, file_length, _)) => {
                let stats = h.stats();
                let completed = stats.file_progress.get(*file_index).copied().unwrap_or(0);
                *file_length == 0 || completed < *file_length
            }
            _ => false,
        };

        let mut eligible: Vec<CacheMeta> = metas
            .into_iter()
            .filter(|m| seed_eligible_base(m, &cfg))
            .collect();
        eligible.sort_by(|a, b| {
            let ap = a.pinned || a.seed_forced;
            let bp = b.pinned || b.seed_forced;
            bp.cmp(&ap)
                .then_with(|| b.seed_forced.cmp(&a.seed_forced))
                .then_with(|| b.last_watched_at.cmp(&a.last_watched_at))
                .then_with(|| a.info_hash.cmp(&b.info_hash))
        });

        let max_active = if cfg.max_active_seeds <= 0 {
            DEFAULT_ACTIVE_SEEDS as usize
        } else {
            cfg.max_active_seeds as usize
        };
        let mut desired: HashMap<String, String> = HashMap::new();
        let mut active_count = 0usize;
        for m in &eligible {
            if leeching {
                desired.insert(m.info_hash.clone(), "paused_leech".to_string());
            } else if active_count < max_active {
                desired.insert(m.info_hash.clone(), "seeding".to_string());
                active_count += 1;
            } else {
                desired.insert(m.info_hash.clone(), "queued".to_string());
            }
        }

        let active_handle_info = active.as_ref().and_then(|(is_local, handle, _, _, ih)| {
            if *is_local {
                None
            } else {
                handle.as_ref().map(|h| (ih.clone(), h.clone()))
            }
        });

        let mut next_seeds: HashMap<String, SeedEntry> = HashMap::new();
        for meta in &eligible {
            let ih = meta.info_hash.clone();
            let want = desired
                .get(&ih)
                .cloned()
                .unwrap_or_else(|| "queued".to_string());
            let existing = existing_seeds.get(&ih).cloned();
            if want == "seeding" {
                let mut handle_opt = existing.as_ref().and_then(|e| e.handle.clone());
                if handle_opt.is_none() {
                    if let Some((aih, ah)) = &active_handle_info {
                        if *aih == ih {
                            handle_opt = Some(ah.clone());
                        }
                    }
                }
                if handle_opt.is_none() {
                    if let Ok(id) = Id20::from_str(&ih) {
                        handle_opt = self.session.get(TorrentIdOrHash::Hash(id));
                    }
                }
                if handle_opt.is_none() && !meta.magnet_uri.trim().is_empty() {
                    handle_opt = self.add_seed_torrent(meta).await;
                }
                let Some(handle) = handle_opt else {
                    let base = existing
                        .as_ref()
                        .map(|e| e.base_uploaded)
                        .unwrap_or(meta.uploaded_bytes);
                    next_seeds.insert(
                        ih,
                        SeedEntry {
                            handle: None,
                            state: "queued".to_string(),
                            base_uploaded: base,
                            last_bytes: 0,
                            last_sample: Instant::now(),
                            upload_rate: 0.0,
                        },
                    );
                    continue;
                };
                if handle.is_paused() {
                    let _ = self.session.unpause(&handle).await;
                }
                let base = existing
                    .as_ref()
                    .map(|e| e.base_uploaded)
                    .unwrap_or(meta.uploaded_bytes);
                let (last_bytes, last_sample, upload_rate) = existing
                    .as_ref()
                    .map(|e| (e.last_bytes, e.last_sample, e.upload_rate))
                    .unwrap_or((0, Instant::now(), 0.0));
                next_seeds.insert(
                    ih,
                    SeedEntry {
                        handle: Some(handle),
                        state: "seeding".to_string(),
                        base_uploaded: base,
                        last_bytes,
                        last_sample,
                        upload_rate,
                    },
                );
            } else {
                let mut handle_opt = existing.as_ref().and_then(|e| e.handle.clone());
                if let Some(h) = &handle_opt {
                    if !self.handle_owned_by_active_or_download(&ih, h) {
                        self.pause_handle(h).await;
                    }
                } else if let Some((aih, ah)) = &active_handle_info {
                    if *aih == ih {
                        handle_opt = Some(ah.clone());
                    }
                }
                let base = existing
                    .as_ref()
                    .map(|e| e.base_uploaded)
                    .unwrap_or(meta.uploaded_bytes);
                let (last_bytes, last_sample) = existing
                    .as_ref()
                    .map(|e| (e.last_bytes, e.last_sample))
                    .unwrap_or((0, Instant::now()));
                next_seeds.insert(
                    ih,
                    SeedEntry {
                        handle: handle_opt,
                        state: want,
                        base_uploaded: base,
                        last_bytes,
                        last_sample,
                        upload_rate: 0.0,
                    },
                );
            }
        }

        let mut removed: Vec<(String, SeedEntry)> = Vec::new();
        for (ih, entry) in existing_seeds.iter() {
            if !next_seeds.contains_key(ih) {
                removed.push((ih.clone(), entry.clone()));
            }
        }
        let mut meta_uploads: Vec<(String, u64)> = Vec::new();
        for (ih, entry) in &removed {
            let live = entry
                .handle
                .as_ref()
                .map(|h| h.stats().uploaded_bytes)
                .unwrap_or(0);
            let total = entry.base_uploaded.saturating_add(live);
            if total > 0 {
                meta_uploads.push((ih.clone(), total));
            }
        }

        {
            let mut inner = self.inner.lock();
            inner.paused_for_leech = leeching;
            inner.seeds = next_seeds;
            let mut dirty = false;
            for (ih, total) in meta_uploads {
                if let Some(m) = inner.meta.get_mut(&ih) {
                    if total > m.uploaded_bytes {
                        m.uploaded_bytes = total;
                        dirty = true;
                    }
                }
            }
            if dirty {
                inner.dirty = true;
            }
        }

        for (ih, entry) in removed {
            if let Some(handle) = entry.handle {
                if self.handle_owned_by_active_or_download(&ih, &handle) {
                    continue;
                }
                self.pause_handle(&handle).await;
                let _ = self
                    .session
                    .delete(TorrentIdOrHash::Hash(handle.info_hash()), false)
                    .await;
            }
        }
        self.persist_index_async().await;
    }
}

// ---------------------------------------------------------------------------
// Free helpers: metadata / cache / file selection / episodes / range parsing
// ---------------------------------------------------------------------------

fn write_index_file(cache_dir: &Path, data: &[u8]) -> bool {
    let tmp = cache_dir.join("index.json.tmp");
    let dst = cache_dir.join("index.json");
    if fs::write(&tmp, data).is_err() {
        return false;
    }
    if fs::rename(&tmp, &dst).is_err() {
        return fs::write(&dst, data).is_ok();
    }
    true
}

async fn remove_dir_all_offloaded(dir: PathBuf, context: &'static str) -> anyhow::Result<()> {
    tokio::task::spawn_blocking(move || -> anyhow::Result<()> {
        if dir.exists() {
            fs::remove_dir_all(&dir).with_context(|| format!("{context} {:?}", dir))?;
        }
        Ok(())
    })
    .await
    .map_err(|e| anyhow!("{context} task failed: {e}"))?
}

fn remove_dirs_background(dirs: Vec<PathBuf>) {
    if dirs.is_empty() {
        return;
    }
    let run = move || {
        for dir in dirs {
            if dir.exists() {
                let _ = fs::remove_dir_all(&dir);
            }
        }
    };
    if let Ok(rt) = tokio::runtime::Handle::try_current() {
        rt.spawn(async move {
            let _ = tokio::task::spawn_blocking(run).await;
        });
    } else {
        std::thread::spawn(run);
    }
}

fn normalize_seed_config(mut cfg: SeedConfig) -> SeedConfig {
    if cfg.max_upload_kbps < 0 {
        cfg.max_upload_kbps = 0;
    }
    if cfg.max_seed_ratio < 0.0 {
        cfg.max_seed_ratio = 0.0;
    }
    if cfg.max_active_seeds <= 0 {
        cfg.max_active_seeds = DEFAULT_ACTIVE_SEEDS;
    }
    cfg
}

fn normalize_info_hash(s: &str) -> Option<String> {
    let t = s.trim().to_ascii_lowercase();
    if t.len() == 40 && t.bytes().all(|b| b.is_ascii_hexdigit()) {
        Some(t)
    } else {
        None
    }
}

fn public_trackers() -> Vec<String> {
    PUBLIC_TRACKERS.iter().map(|s| s.to_string()).collect()
}

fn magnet_tracker_count(magnet_uri: &str) -> usize {
    magnet_uri.matches("tr=").count()
}

fn is_live_download_state(state: &str) -> bool {
    matches!(state, "metadata" | "downloading" | "queued" | "failed")
}

fn now_rfc3339() -> String {
    let secs = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64;
    format_unix_secs(secs)
}

fn format_unix_secs(secs: i64) -> String {
    let days = secs.div_euclid(86_400);
    let rem = secs.rem_euclid(86_400);
    let (h, m, s) = (rem / 3600, (rem % 3600) / 60, rem % 60);
    let (y, mo, d) = civil_from_days(days);
    format!("{y:04}-{mo:02}-{d:02}T{h:02}:{m:02}:{s:02}Z")
}

fn civil_from_days(z: i64) -> (i64, u32, u32) {
    let z = z + 719_468;
    let era = if z >= 0 { z } else { z - 146_096 } / 146_097;
    let doe = (z - era * 146_097) as u64;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe as i64 + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = (doy - (153 * mp + 2) / 5 + 1) as u32;
    let m = if mp < 10 { mp + 3 } else { mp - 9 } as u32;
    (if m <= 2 { y + 1 } else { y }, m, d)
}

fn sanitize_rel_path(rel: &str) -> Option<PathBuf> {
    if rel.starts_with('/') || rel.starts_with('\\') {
        return None;
    }
    let norm = rel.replace('\\', "/");
    let mut out = PathBuf::new();
    let mut pushed = false;
    for part in norm.split('/') {
        if part.is_empty() || part == "." {
            continue;
        }
        if part == ".." {
            return None;
        }
        let p = Path::new(part);
        match p.components().next() {
            Some(Component::Normal(_)) => {
                out.push(part);
                pushed = true;
            }
            _ => return None,
        }
    }
    if pushed { Some(out) } else { None }
}

fn local_file_path(cache_dir: &Path, ih: &str, rel_path: &str) -> Option<PathBuf> {
    if ih.len() != 40 || !ih.bytes().all(|b| b.is_ascii_hexdigit()) {
        return None;
    }
    let rel = sanitize_rel_path(rel_path)?;
    Some(cache_dir.join(ih).join("data").join(rel))
}

fn load_cache_index(cache_dir: &Path) -> HashMap<String, CacheMeta> {
    let mut meta = HashMap::new();
    let index_path = cache_dir.join("index.json");
    if let Ok(data) = fs::read(&index_path) {
        if !data.is_empty() {
            if let Ok(loaded) = serde_json::from_slice::<HashMap<String, CacheMeta>>(&data) {
                for (key, m) in loaded {
                    let ih =
                        normalize_info_hash(&key).or_else(|| normalize_info_hash(&m.info_hash));
                    if let Some(ih) = ih {
                        let mut m = m;
                        m.info_hash = ih.clone();
                        meta.insert(ih, m);
                    }
                }
            }
        }
    }

    let mut to_remove: Vec<String> = Vec::new();
    for (ih, m) in meta.iter_mut() {
        let tdir = cache_dir.join(ih);
        if !tdir.is_dir() {
            to_remove.push(ih.clone());
            continue;
        }
        if !m.file_rel_path.is_empty() {
            if let Some(clean) = sanitize_rel_path(&m.file_rel_path) {
                let s = clean.to_string_lossy().replace('\\', "/");
                if s != m.file_rel_path {
                    m.file_rel_path = s;
                }
            } else {
                m.file_rel_path.clear();
            }
        }
        if m.complete() {
            let exists = local_file_path(cache_dir, ih, &m.file_rel_path)
                .map(|p| p.is_file())
                .unwrap_or(false);
            if !exists {
                to_remove.push(ih.clone());
                continue;
            }
        }
        let mut disk = m.disk_bytes;
        if m.complete() {
            if let Some(p) = local_file_path(cache_dir, ih, &m.file_rel_path) {
                if let Ok(st) = fs::metadata(&p) {
                    if st.is_file() && st.len() > disk {
                        disk = st.len();
                    }
                }
            }
            if m.file_length > disk {
                disk = m.file_length;
            }
        } else if disk == 0 && m.bytes_completed > 0 {
            disk = m.bytes_completed;
        }
        if disk > m.disk_bytes {
            m.disk_bytes = disk;
        }
        if !m.pinned && m.disk_bytes == 0 && m.bytes_completed == 0 && m.file_length == 0 {
            to_remove.push(ih.clone());
        }
    }
    for ih in to_remove {
        meta.remove(&ih);
        let _ = fs::remove_dir_all(cache_dir.join(&ih));
    }
    meta
}

fn upsert_meta_locked(map: &mut HashMap<String, CacheMeta>, meta: CacheMeta) -> CacheMeta {
    let ih = meta.info_hash.trim().to_ascii_lowercase();
    if ih.is_empty() {
        return meta;
    }
    let now = now_rfc3339();
    let mut existing = match map.get(&ih).cloned() {
        Some(e) => e,
        None => CacheMeta {
            info_hash: ih.clone(),
            created_at: now.clone(),
            seed_paused: meta.seed_paused,
            seed_forced: meta.seed_forced,
            ..Default::default()
        },
    };
    existing.info_hash = ih.clone();
    if !meta.title.is_empty() {
        existing.title = meta.title;
    }
    if !meta.kind.is_empty() {
        existing.kind = meta.kind;
    }
    if meta.media_id > 0 {
        existing.media_id = meta.media_id;
    }
    if meta.season > 0 {
        existing.season = meta.season;
    }
    if meta.episode > 0 {
        existing.episode = meta.episode;
    }
    if !meta.poster_path.is_empty() {
        existing.poster_path = meta.poster_path;
    }
    if !meta.quality.is_empty() {
        existing.quality = meta.quality;
    }
    if !meta.magnet_uri.is_empty() {
        existing.magnet_uri = meta.magnet_uri;
    }
    if !meta.file_name.is_empty() {
        existing.file_name = meta.file_name;
    }
    if !meta.file_rel_path.is_empty() {
        if let Some(clean) = sanitize_rel_path(&meta.file_rel_path) {
            existing.file_rel_path = clean.to_string_lossy().replace('\\', "/");
        }
    }
    if meta.file_length > 0 {
        existing.file_length = meta.file_length;
        existing.file_index = meta.file_index;
    }
    if meta.bytes_completed > existing.bytes_completed {
        existing.bytes_completed = meta.bytes_completed;
    }
    if meta.disk_bytes > existing.disk_bytes {
        existing.disk_bytes = meta.disk_bytes;
    }
    if meta.pinned {
        existing.pinned = true;
    }
    if meta.uploaded_bytes > existing.uploaded_bytes {
        existing.uploaded_bytes = meta.uploaded_bytes;
    }
    if meta.resume_seconds > 0.0 && existing.resume_seconds == 0.0 {
        existing.resume_seconds = meta.resume_seconds;
    }
    if existing.created_at.is_empty() {
        existing.created_at = now.clone();
    }
    if !meta.last_watched_at.is_empty() {
        existing.last_watched_at = meta.last_watched_at;
    } else {
        existing.last_watched_at = now;
    }
    map.insert(ih, existing.clone());
    existing
}

fn update_file_meta_locked(
    map: &mut HashMap<String, CacheMeta>,
    ih: &str,
    file_name: &str,
    file_rel_path: &str,
    file_index: usize,
    file_length: u64,
) -> bool {
    let Some(m) = map.get_mut(ih) else {
        return false;
    };
    let mut changed = false;
    if !file_name.is_empty() && m.file_name != file_name {
        m.file_name = file_name.to_string();
        changed = true;
    }
    if !file_rel_path.is_empty() {
        if let Some(clean) = sanitize_rel_path(file_rel_path) {
            let clean = clean.to_string_lossy().replace('\\', "/");
            if m.file_rel_path != clean {
                m.file_rel_path = clean;
                changed = true;
            }
        }
    }
    if m.file_index != file_index {
        m.file_index = file_index;
        changed = true;
    }
    if file_length > 0 && m.file_length != file_length {
        m.file_length = file_length;
        changed = true;
    }
    changed
}

fn update_progress_meta_locked(
    map: &mut HashMap<String, CacheMeta>,
    ih: &str,
    bytes_completed: u64,
    disk_hint: u64,
) -> bool {
    let Some(m) = map.get_mut(ih) else {
        return false;
    };
    let before_bytes = m.bytes_completed;
    let before_disk = m.disk_bytes;
    if bytes_completed > m.bytes_completed {
        m.bytes_completed = bytes_completed;
    }
    if disk_hint > m.disk_bytes {
        m.disk_bytes = disk_hint;
    }
    if m.file_length > 0 && m.bytes_completed >= m.file_length && m.file_length > m.disk_bytes {
        m.disk_bytes = m.file_length;
    }
    m.bytes_completed != before_bytes || m.disk_bytes != before_disk
}

fn cache_item_kind(meta: &CacheMeta) -> &str {
    let k = meta.kind.trim().to_lowercase();
    if !k.is_empty() {
        // Return a stable string slice from known kinds.
        if k == "episode" {
            return "episode";
        }
        if k == "movie" {
            return "movie";
        }
    }
    if meta.season == 0 && meta.episode == 0 {
        "movie"
    } else {
        "episode"
    }
}

fn cache_meta_preferred(a: &CacheMeta, b: &CacheMeta) -> bool {
    if a.complete() != b.complete() {
        return a.complete();
    }
    if a.last_watched_at != b.last_watched_at {
        return a.last_watched_at > b.last_watched_at;
    }
    if a.created_at != b.created_at {
        return a.created_at > b.created_at;
    }
    a.info_hash < b.info_hash
}

fn plan_lru_evictions(
    meta: &HashMap<String, CacheMeta>,
    cap_bytes: u64,
    exclude: Option<&str>,
    active_seeds: &HashSet<String>,
) -> Vec<String> {
    if cap_bytes == 0 {
        return Vec::new();
    }
    let mut total_unpinned = 0u64;
    let mut non_seeds: Vec<(String, String, String, u64)> = Vec::new();
    let mut seeds: Vec<(String, String, String, u64)> = Vec::new();
    for (ih, m) in meta.iter() {
        if m.pinned {
            continue;
        }
        total_unpinned = total_unpinned.saturating_add(m.disk_bytes);
        if exclude == Some(ih.as_str()) {
            continue;
        }
        let cand = (
            m.last_watched_at.clone(),
            m.created_at.clone(),
            ih.clone(),
            m.disk_bytes,
        );
        if active_seeds.contains(ih) {
            seeds.push(cand);
        } else {
            non_seeds.push(cand);
        }
    }
    if total_unpinned <= cap_bytes || (non_seeds.is_empty() && seeds.is_empty()) {
        return Vec::new();
    }
    let sort = |v: &mut Vec<(String, String, String, u64)>| {
        v.sort_by(|a, b| {
            a.0.cmp(&b.0)
                .then_with(|| a.1.cmp(&b.1))
                .then_with(|| a.2.cmp(&b.2))
        });
    };
    sort(&mut non_seeds);
    sort(&mut seeds);
    let mut evict = Vec::new();
    for group in [non_seeds, seeds] {
        for c in group {
            if total_unpinned <= cap_bytes {
                break;
            }
            evict.push(c.2);
            total_unpinned = total_unpinned.saturating_sub(c.3);
        }
    }
    evict
}

fn torrent_files(handle: &Arc<ManagedTorrent>) -> anyhow::Result<Vec<TorrentFileInfo>> {
    handle.with_metadata(|metadata| {
        metadata
            .file_infos
            .iter()
            .enumerate()
            .map(|(index, fi)| {
                let rel_path = fi.relative_filename.to_string_lossy().replace('\\', "/");
                let name = fi
                    .relative_filename
                    .file_name()
                    .and_then(|s| s.to_str())
                    .filter(|s| !s.is_empty())
                    .map(|s| s.to_string())
                    .unwrap_or_else(|| {
                        Path::new(&rel_path)
                            .file_name()
                            .and_then(|s| s.to_str())
                            .unwrap_or("video")
                            .to_string()
                    });
                let is_video = is_video_file(&rel_path);
                TorrentFileInfo {
                    index,
                    name,
                    rel_path,
                    length: fi.len,
                    is_video,
                }
            })
            .collect()
    })
}

fn is_video_file(name: &str) -> bool {
    let lower = name.to_ascii_lowercase();
    match lower.rsplit('.').next() {
        Some(ext) if lower.contains('.') => {
            matches!(ext, "mp4" | "m4v" | "mkv" | "webm" | "mov" | "avi")
        }
        _ => false,
    }
}

fn content_type_for_file(name: &str) -> &'static str {
    let lower = name.to_ascii_lowercase();
    match lower.rsplit('.').next() {
        Some("mp4") | Some("m4v") => "video/mp4",
        Some("mkv") => "video/x-matroska",
        Some("webm") => "video/webm",
        Some("mov") => "video/quicktime",
        Some("avi") => "video/x-msvideo",
        _ => "application/octet-stream",
    }
}

fn select_best_file(files: &[TorrentFileInfo]) -> Option<usize> {
    if files.is_empty() {
        return None;
    }
    let mut best_video: Option<usize> = None;
    let mut best_video_len: i64 = -1;
    let mut best_any = 0usize;
    let mut best_any_len = files[0].length;
    for (i, f) in files.iter().enumerate() {
        if f.length > best_any_len {
            best_any = i;
            best_any_len = f.length;
        }
        if f.is_video && (f.length as i64) > best_video_len {
            best_video = Some(i);
            best_video_len = f.length as i64;
        }
    }
    best_video.or(Some(best_any))
}

fn seed_eligible_base(meta: &CacheMeta, cfg: &SeedConfig) -> bool {
    if !meta.complete() || meta.seed_paused {
        return false;
    }
    if !(cfg.enabled || meta.seed_forced) {
        return false;
    }
    if cfg.max_seed_ratio > 0.0 && meta.seed_ratio() >= cfg.max_seed_ratio {
        return false;
    }
    true
}

// --- Episode parsing (no regex dependency) ---

fn is_sample_or_extra_path(filename: &str) -> bool {
    let norm = filename.replace('\\', "/").to_ascii_lowercase();
    let parts: Vec<&str> = norm.split('/').collect();
    for (i, seg) in parts.iter().enumerate() {
        if *seg == "extras" && i + 1 < parts.len() {
            return true;
        }
    }
    let tokens: Vec<&str> = norm
        .split(|c: char| !c.is_ascii_alphanumeric())
        .filter(|s| !s.is_empty())
        .collect();
    for (i, tok) in tokens.iter().enumerate() {
        match *tok {
            "sample" | "trailer" | "featurette" | "promo" => return true,
            "deleted" => {
                if tokens.get(i + 1).map_or(false, |n| *n == "scene") {
                    return true;
                }
            }
            _ => {}
        }
    }
    false
}

fn is_ignored_anime_number(n: i32) -> bool {
    matches!(n, 264 | 265 | 720 | 1080) || (2020..=2035).contains(&n)
}

fn parse_dir_season(dir: &str) -> i32 {
    if dir.is_empty() || dir == "." || dir == "/" {
        return 0;
    }
    let lower = dir.to_ascii_lowercase();
    let b = lower.as_bytes();
    let mut matches: Vec<i32> = Vec::new();
    let mut i = 0;
    while i < b.len() {
        let prev_ok = i == 0 || matches!(b[i - 1], b'/' | b'.' | b'_' | b' ' | b'-');
        if prev_ok {
            let mut tok_len = 0usize;
            let mut skip_seps = false;
            if lower[i..].starts_with("season") {
                tok_len = 6;
                skip_seps = true;
            } else if b[i] == b's' {
                tok_len = 1;
            }
            if tok_len > 0 {
                let mut j = i + tok_len;
                if skip_seps {
                    while j < b.len() && matches!(b[j], b' ' | b'.' | b'_' | b'-') {
                        j += 1;
                    }
                }
                let ds = j;
                while j < b.len() && b[j].is_ascii_digit() && j - ds < 2 {
                    j += 1;
                }
                let dlen = j - ds;
                if dlen >= 1 && dlen <= 2 {
                    let next_ok = j == b.len() || matches!(b[j], b'/' | b'.' | b'_' | b' ' | b'-');
                    if next_ok {
                        if let Ok(n) = lower[ds..j].parse::<i32>() {
                            if n > 0 && n <= 50 {
                                matches.push(n);
                            }
                        }
                    }
                }
                i = j.max(i + 1);
                continue;
            }
        }
        i += 1;
    }
    matches.last().copied().unwrap_or(0)
}

fn strip_extension(base: &str) -> &str {
    match base.rfind('.') {
        Some(0) => base,
        Some(i) => {
            let res = &base[..i];
            if res.is_empty() { base } else { res }
        }
        None => base,
    }
}

fn valid_season_episode(s: i32, e: i32) -> bool {
    (0..=50).contains(&s) && (1..=999).contains(&e)
}

fn scan_se_pattern(s: &str) -> Option<(i32, i32)> {
    let b = s.as_bytes();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b's' && (i == 0 || !b[i - 1].is_ascii_alphanumeric()) {
            let mut j = i + 1;
            let ds = j;
            while j < b.len() && b[j].is_ascii_digit() && j - ds < 2 {
                j += 1;
            }
            if j > ds && j - ds <= 2 && !(j < b.len() && b[j].is_ascii_digit()) {
                if let Ok(season) = s[ds..j].parse::<i32>() {
                    let mut k = j;
                    while k < b.len() && matches!(b[k], b' ' | b'.' | b'_' | b'-') {
                        k += 1;
                    }
                    if k < b.len() && b[k] == b'e' {
                        let mut m = k + 1;
                        let es = m;
                        while m < b.len() && b[m].is_ascii_digit() && m - es < 3 {
                            m += 1;
                        }
                        if m > es && m - es <= 3 && !(m < b.len() && b[m].is_ascii_digit()) {
                            if let Ok(ep) = s[es..m].parse::<i32>() {
                                return Some((season, ep));
                            }
                        }
                    }
                }
            }
        }
        i += 1;
    }
    None
}

fn scan_nx_pattern(s: &str) -> Option<(i32, i32)> {
    let b = s.as_bytes();
    let mut i = 0;
    while i < b.len() {
        if b[i].is_ascii_digit() && (i == 0 || !b[i - 1].is_ascii_alphanumeric()) {
            let mut j = i;
            while j < b.len() && b[j].is_ascii_digit() {
                j += 1;
            }
            let dlen = j - i;
            if (1..=2).contains(&dlen) && j < b.len() && b[j] == b'x' {
                let prefix = &s[..i];
                if prefix.ends_with("1920") || prefix.ends_with("1280") || prefix.ends_with("3840")
                {
                    i = j + 1;
                    continue;
                }
                let mut m = j + 1;
                let es = m;
                while m < b.len() && b[m].is_ascii_digit() && m - es < 3 {
                    m += 1;
                }
                if m > es && m - es <= 3 {
                    let next_ok = m == b.len()
                        || !b[m].is_ascii_alphanumeric()
                        || (b[m] == b'v' && m + 1 < b.len() && b[m + 1].is_ascii_digit());
                    if next_ok {
                        if let (Ok(season), Ok(ep)) =
                            (s[i..j].parse::<i32>(), s[es..m].parse::<i32>())
                        {
                            return Some((season, ep));
                        }
                    }
                }
            }
            i = j.max(i + 1);
            continue;
        }
        i += 1;
    }
    None
}

fn scan_season_word_pattern(s: &str) -> Option<(i32, i32)> {
    let b = s.as_bytes();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b's'
            && (i == 0 || !b[i - 1].is_ascii_alphanumeric())
            && s[i..].starts_with("season")
        {
            let mut j = i + 6;
            while j < b.len() && matches!(b[j], b' ' | b'.' | b'_' | b'-') {
                j += 1;
            }
            let ds = j;
            while j < b.len() && b[j].is_ascii_digit() && j - ds < 2 {
                j += 1;
            }
            if j > ds && j - ds <= 2 && !(j < b.len() && b[j].is_ascii_digit()) {
                if let Ok(season) = s[ds..j].parse::<i32>() {
                    let mut k = j;
                    while k < b.len() && matches!(b[k], b' ' | b'.' | b'_' | b'-') {
                        k += 1;
                    }
                    let mut tok_len = 0usize;
                    if s[k..].starts_with("episode") {
                        tok_len = 7;
                    } else if s[k..].starts_with("ep.") {
                        tok_len = 3;
                    } else if s[k..].starts_with("ep") {
                        tok_len = 2;
                    } else if k < b.len() && b[k] == b'e' {
                        tok_len = 1;
                    }
                    if tok_len > 0 {
                        let mut m = k + tok_len;
                        while m < b.len() && matches!(b[m], b' ' | b'.' | b'_' | b'-') {
                            m += 1;
                        }
                        let es = m;
                        while m < b.len() && b[m].is_ascii_digit() && m - es < 3 {
                            m += 1;
                        }
                        if m > es && m - es <= 3 && !(m < b.len() && b[m].is_ascii_digit()) {
                            if let Ok(ep) = s[es..m].parse::<i32>() {
                                return Some((season, ep));
                            }
                        }
                    }
                }
            }
            i += 6;
            continue;
        }
        i += 1;
    }
    None
}

fn scan_ep_only_pattern(s: &str) -> Option<i32> {
    let b = s.as_bytes();
    let mut i = 0;
    while i < b.len() {
        if i == 0 || !b[i - 1].is_ascii_alphanumeric() {
            let mut tok_len = 0usize;
            if s[i..].starts_with("episode") {
                tok_len = 7;
            } else if s[i..].starts_with("ep.") {
                tok_len = 3;
            } else if s[i..].starts_with("ep") {
                tok_len = 2;
            } else if b[i] == b'e' {
                tok_len = 1;
            }
            if tok_len > 0 {
                let mut j = i + tok_len;
                while j < b.len() && matches!(b[j], b' ' | b'.' | b'_' | b'-') {
                    j += 1;
                }
                let es = j;
                while j < b.len() && b[j].is_ascii_digit() && j - es < 3 {
                    j += 1;
                }
                if j > es && j - es <= 3 && !(j < b.len() && b[j].is_ascii_digit()) {
                    if let Ok(ep) = s[es..j].parse::<i32>() {
                        return Some(ep);
                    }
                }
            }
        }
        i += 1;
    }
    None
}

fn scan_anime_dash(s: &str) -> Option<i32> {
    let b = s.as_bytes();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'-' {
            let lead_ok = i == 0 || matches!(b[i - 1], b' ' | b'\t' | b'_');
            if lead_ok {
                let mut j = i + 1;
                while j < b.len() && b[j].is_ascii_whitespace() {
                    j += 1;
                }
                let ds = j;
                while j < b.len() && b[j].is_ascii_digit() && j - ds < 4 {
                    j += 1;
                }
                let de = j;
                if de > ds && de - ds <= 4 && !(de < b.len() && b[de].is_ascii_digit()) {
                    if j + 1 < b.len() && b[j] == b'v' && b[j + 1].is_ascii_digit() {
                        j += 1;
                        while j < b.len() && b[j].is_ascii_digit() {
                            j += 1;
                        }
                    }
                    let trail_ok = j == b.len()
                        || matches!(b[j], b' ' | b'\t' | b'[' | b'(' | b'.' | b'_' | b'-');
                    if trail_ok {
                        if let Ok(ep) = s[ds..de].parse::<i32>() {
                            if (1..=999).contains(&ep) && !is_ignored_anime_number(ep) {
                                return Some(ep);
                            }
                        }
                    }
                }
            }
        }
        i += 1;
    }
    None
}

fn scan_anime_bracket(s: &str) -> Option<i32> {
    let b = s.as_bytes();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'[' {
            let mut j = i + 1;
            let ds = j;
            while j < b.len() && b[j].is_ascii_digit() && j - ds < 4 {
                j += 1;
            }
            let de = j;
            if de > ds && de - ds <= 4 {
                if j + 1 < b.len() && b[j] == b'v' && b[j + 1].is_ascii_digit() {
                    j += 1;
                    while j < b.len() && b[j].is_ascii_digit() {
                        j += 1;
                    }
                }
                if j < b.len() && b[j] == b']' {
                    if let Ok(ep) = s[ds..de].parse::<i32>() {
                        if (1..=999).contains(&ep) && !is_ignored_anime_number(ep) {
                            return Some(ep);
                        }
                    }
                }
            }
        }
        i += 1;
    }
    None
}

fn parse_season_episode(filename: &str) -> Option<(i32, i32)> {
    let norm = filename.trim().replace('\\', "/");
    if norm.is_empty() || is_sample_or_extra_path(&norm) {
        return None;
    }
    let base = norm.rsplit('/').next().unwrap_or(&norm);
    let dir = match norm.rfind('/') {
        Some(i) => &norm[..i],
        None => "",
    };
    let base_no_ext = strip_extension(base);
    let lower = base_no_ext.to_ascii_lowercase();

    if let Some((s, e)) = scan_se_pattern(&lower) {
        if valid_season_episode(s, e) {
            return Some((s, e));
        }
    }
    if let Some((s, e)) = scan_nx_pattern(&lower) {
        if valid_season_episode(s, e) {
            return Some((s, e));
        }
    }
    if let Some((s, e)) = scan_season_word_pattern(&lower) {
        if valid_season_episode(s, e) {
            return Some((s, e));
        }
    }
    if let Some(e) = scan_ep_only_pattern(&lower) {
        if (1..=999).contains(&e) {
            return Some((parse_dir_season(dir), e));
        }
    }
    if let Some(e) = scan_anime_dash(&lower) {
        return Some((parse_dir_season(dir), e));
    }
    if let Some(e) = scan_anime_bracket(&lower) {
        return Some((parse_dir_season(dir), e));
    }
    None
}

fn extract_batch_candidates(files: &[TorrentFileInfo], target_season: i32) -> Vec<BatchCandidate> {
    let mut candidates: Vec<&TorrentFileInfo> = files
        .iter()
        .filter(|f| {
            f.is_video && !is_sample_or_extra_path(&f.rel_path) && !is_sample_or_extra_path(&f.name)
        })
        .collect();
    if candidates.is_empty() {
        return Vec::new();
    }
    if candidates.len() >= 3 {
        let mut lengths: Vec<u64> = candidates
            .iter()
            .filter(|f| f.length > 0)
            .map(|f| f.length)
            .collect();
        if lengths.len() >= 3 {
            lengths.sort_unstable();
            let median = lengths[lengths.len() / 2];
            if median > 0 {
                candidates.retain(|f| f.length == 0 || f.length.saturating_mul(20) >= median);
            }
        }
    }
    if candidates.is_empty() {
        return Vec::new();
    }

    let mut parsed: Vec<BatchCandidate> = Vec::new();
    let mut has_target_season = false;
    for f in &candidates {
        let source = if !f.rel_path.is_empty() {
            f.rel_path.as_str()
        } else {
            f.name.as_str()
        };
        let mut parsed_ep = parse_season_episode(source);
        if parsed_ep.is_none() && !f.name.is_empty() && f.name != source {
            parsed_ep = parse_season_episode(&f.name);
        }
        let Some((s, e)) = parsed_ep else {
            continue;
        };
        if target_season > 0 && s == target_season {
            has_target_season = true;
        }
        parsed.push(BatchCandidate {
            file_index: f.index,
            file_name: f.name.clone(),
            file_path: f.rel_path.clone(),
            season: s,
            episode: e,
            length: f.length,
        });
    }

    let mut out: Vec<BatchCandidate>;
    if parsed.is_empty() {
        let mut fallback = candidates.clone();
        fallback.sort_by(|a, b| a.rel_path.cmp(&b.rel_path));
        out = fallback
            .into_iter()
            .enumerate()
            .map(|(i, f)| BatchCandidate {
                file_index: f.index,
                file_name: f.name.clone(),
                file_path: f.rel_path.clone(),
                season: target_season,
                episode: (i + 1) as i32,
                length: f.length,
            })
            .collect();
    } else if target_season > 0 && has_target_season {
        out = parsed
            .into_iter()
            .filter(|e| e.season == target_season || e.season == 0)
            .collect();
    } else {
        out = parsed;
    }

    out.sort_by(|a, b| {
        a.season
            .cmp(&b.season)
            .then_with(|| a.episode.cmp(&b.episode))
            .then_with(|| a.file_path.cmp(&b.file_path))
    });
    out
}

// --- HTTP Range parsing / local server ---

#[derive(Debug, PartialEq, Eq)]
enum RangeError {
    Invalid,
    Unsatisfiable,
}

fn parse_range_header(header: &str, total_len: u64) -> Result<Option<(u64, u64)>, RangeError> {
    let h = header.trim();
    let rest = h.strip_prefix("bytes=").ok_or(RangeError::Invalid)?;
    let first = rest.split(',').next().map(str::trim).unwrap_or("");
    if first.is_empty() {
        return Err(RangeError::Invalid);
    }
    let (start_s, end_s) = first.split_once('-').ok_or(RangeError::Invalid)?;
    let start_s = start_s.trim();
    let end_s = end_s.trim();
    if start_s.is_empty() {
        let suffix: u64 = end_s.parse().map_err(|_| RangeError::Invalid)?;
        if suffix == 0 || total_len == 0 {
            return Err(RangeError::Unsatisfiable);
        }
        let start = total_len.saturating_sub(suffix);
        return Ok(Some((start, total_len - 1)));
    }
    let start: u64 = start_s.parse().map_err(|_| RangeError::Invalid)?;
    if total_len == 0 || start >= total_len {
        return Err(RangeError::Unsatisfiable);
    }
    let end = if end_s.is_empty() {
        total_len - 1
    } else {
        let e: u64 = end_s.parse().map_err(|_| RangeError::Invalid)?;
        if e < start {
            return Err(RangeError::Invalid);
        }
        e.min(total_len - 1)
    };
    Ok(Some((start, end)))
}

struct HttpRequest {
    method: String,
    path: String,
    headers: Vec<(String, String)>,
}

async fn read_http_request(
    reader: &mut BufReader<tokio::net::tcp::OwnedReadHalf>,
    idle_timeout: Duration,
) -> Option<HttpRequest> {
    let mut line = String::new();
    let n = timeout(idle_timeout, reader.read_line(&mut line))
        .await
        .ok()?
        .ok()?;
    if n == 0 {
        return None;
    }
    let trimmed = line.trim_end_matches(|c| c == '\r' || c == '\n');
    let mut parts = trimmed.split_whitespace();
    let method = parts.next()?.to_string();
    let raw_path = parts.next()?.to_string();
    let path = raw_path
        .split('?')
        .next()
        .unwrap_or(raw_path.as_str())
        .to_string();

    let mut headers = Vec::new();
    let mut total = 0usize;
    loop {
        line.clear();
        let n = timeout(idle_timeout, reader.read_line(&mut line))
            .await
            .ok()?
            .ok()?;
        if n == 0 {
            break;
        }
        total += n;
        if total > 32_768 || headers.len() > 128 {
            return None;
        }
        let trimmed = line.trim_end_matches(|c| c == '\r' || c == '\n');
        if trimmed.is_empty() {
            break;
        }
        if let Some((name, value)) = trimmed.split_once(':') {
            headers.push((name.trim().to_ascii_lowercase(), value.trim().to_string()));
        }
    }
    Some(HttpRequest {
        method,
        path,
        headers,
    })
}

async fn write_headers(
    writer: &mut OwnedWriteHalf,
    status: &str,
    headers: &[(String, String)],
) -> bool {
    let mut out = format!("HTTP/1.1 {status}\r\n");
    for (k, v) in headers {
        out.push_str(k);
        out.push_str(": ");
        out.push_str(v);
        out.push_str("\r\n");
    }
    out.push_str("\r\n");
    writer.write_all(out.as_bytes()).await.is_ok()
}

async fn write_simple_response(
    writer: &mut OwnedWriteHalf,
    status: &str,
    extra: &[(&str, String)],
) {
    let mut headers = vec![
        ("Content-Length".to_string(), "0".to_string()),
        ("Connection".to_string(), "close".to_string()),
    ];
    for (k, v) in extra {
        headers.push((k.to_string(), v.clone()));
    }
    let _ = write_headers(writer, status, &headers).await;
}

const STREAM_COPY_BUF_BYTES: usize = 64 * 1024;
const STREAM_WRITE_TIMEOUT: Duration = Duration::from_secs(120);

async fn stream_body<R: AsyncRead + Unpin>(
    mut reader: R,
    writer: &mut OwnedWriteHalf,
    mut remaining: u64,
    buf: &mut [u8],
) -> bool {
    while remaining > 0 {
        let want = remaining.min(buf.len() as u64) as usize;
        match reader.read(&mut buf[..want]).await {
            Ok(0) => return false,
            Ok(n) => {
                match timeout(STREAM_WRITE_TIMEOUT, writer.write_all(&buf[..n])).await {
                    Ok(Ok(())) => {}
                    _ => return false,
                }
                remaining -= n as u64;
            }
            Err(_) => return false,
        }
    }
    true
}

async fn handle_connection(engine: Arc<StreamerEngine>, stream: TcpStream) {
    let _ = stream.set_nodelay(true);
    let (read_half, mut writer) = stream.into_split();
    let mut reader = BufReader::new(read_half);
    let mut copy_buf = vec![0u8; STREAM_COPY_BUF_BYTES];
    let mut first_request = true;
    loop {
        let idle_timeout = if first_request {
            Duration::from_secs(10)
        } else {
            Duration::from_secs(15)
        };
        let Some(req) = read_http_request(&mut reader, idle_timeout).await else {
            break;
        };
        first_request = false;
        if !handle_one_request(&engine, &mut writer, req, &mut copy_buf).await {
            break;
        }
    }
}

async fn handle_one_request(
    engine: &StreamerEngine,
    writer: &mut OwnedWriteHalf,
    req: HttpRequest,
    copy_buf: &mut [u8],
) -> bool {
    let close_requested = req.headers.iter().any(|(k, v)| {
        k == "connection"
            && v.split(',')
                .any(|part| part.trim().eq_ignore_ascii_case("close"))
    });

    if req.method != "GET" && req.method != "HEAD" {
        write_simple_response(
            writer,
            "405 Method Not Allowed",
            &[("Allow", "GET, HEAD".to_string())],
        )
        .await;
        return false;
    }
    let token = match req.path.strip_prefix("/stream/") {
        Some(t) if !t.is_empty() => t.to_string(),
        _ => {
            write_simple_response(writer, "404 Not Found", &[]).await;
            return false;
        }
    };
    let source = {
        let inner = engine.inner.lock();
        inner.streams.get(&token).cloned()
    };
    let Some(source) = source else {
        write_simple_response(writer, "404 Not Found", &[]).await;
        return false;
    };

    let (file_name, total_len) = match &source {
        StreamSource::Torrent {
            file_length,
            file_name,
            ..
        } => (file_name.clone(), *file_length),
        StreamSource::Local {
            path, file_name, ..
        } => {
            let len = match tokio::fs::metadata(path).await {
                Ok(m) => m.len(),
                Err(_) => {
                    write_simple_response(writer, "404 Not Found", &[]).await;
                    return false;
                }
            };
            (file_name.clone(), len)
        }
    };

    let range_header = req
        .headers
        .iter()
        .find(|(k, _)| k == "range")
        .map(|(_, v)| v.clone());
    let range = match range_header.as_deref() {
        Some(v) => match parse_range_header(v, total_len) {
            Ok(r) => r,
            Err(RangeError::Invalid) | Err(RangeError::Unsatisfiable) => {
                write_simple_response(
                    writer,
                    "416 Range Not Satisfiable",
                    &[("Content-Range", format!("bytes */{total_len}"))],
                )
                .await;
                return false;
            }
        },
        None => None,
    };

    let (status, start, end) = match range {
        Some((s, e)) => ("206 Partial Content", s, e),
        None => {
            if total_len == 0 {
                ("200 OK", 0, 0)
            } else {
                ("200 OK", 0, total_len - 1)
            }
        }
    };
    let content_length = if total_len == 0 {
        0
    } else {
        end.saturating_sub(start) + 1
    };
    let keep_alive = !close_requested;
    let connection_header = if keep_alive { "keep-alive" } else { "close" };
    let mut headers = vec![
        (
            "Content-Type".to_string(),
            content_type_for_file(&file_name).to_string(),
        ),
        ("Accept-Ranges".to_string(), "bytes".to_string()),
        ("Content-Length".to_string(), content_length.to_string()),
        ("Connection".to_string(), connection_header.to_string()),
    ];
    if status == "206 Partial Content" {
        headers.push((
            "Content-Range".to_string(),
            format!("bytes {start}-{end}/{total_len}"),
        ));
    }

    if req.method == "HEAD" || content_length == 0 {
        let ok = write_headers(writer, status, &headers).await;
        return ok && keep_alive;
    }

    match source {
        StreamSource::Local { path, .. } => {
            let mut file = match tokio::fs::File::open(&path).await {
                Ok(f) => f,
                Err(_) => {
                    write_simple_response(writer, "404 Not Found", &[]).await;
                    return false;
                }
            };
            if file.seek(std::io::SeekFrom::Start(start)).await.is_err() {
                write_simple_response(writer, "500 Internal Server Error", &[]).await;
                return false;
            }
            if !write_headers(writer, status, &headers).await {
                return false;
            }
            let complete = stream_body(file, writer, content_length, copy_buf).await;
            complete && keep_alive
        }
        StreamSource::Torrent {
            handle, file_index, ..
        } => {
            let mut file_stream = match handle.clone().stream(file_index).await {
                Ok(s) => s,
                Err(_) => {
                    write_simple_response(writer, "503 Service Unavailable", &[]).await;
                    return false;
                }
            };
            if file_stream.seek(std::io::SeekFrom::Start(start)).await.is_err() {
                write_simple_response(writer, "500 Internal Server Error", &[]).await;
                return false;
            }
            if !write_headers(writer, status, &headers).await {
                return false;
            }
            let complete = stream_body(file_stream, writer, content_length, copy_buf).await;
            complete && keep_alive
        }
    }
}

// ---------------------------------------------------------------------------
// Unit tests
// ---------------------------------------------------------------------------

#[cfg(test)]
mod tests {
    use super::*;

    fn file(index: usize, path: &str, length: u64) -> TorrentFileInfo {
        let name = Path::new(path)
            .file_name()
            .and_then(|s| s.to_str())
            .unwrap_or(path)
            .to_string();
        TorrentFileInfo {
            index,
            name,
            rel_path: path.to_string(),
            length,
            is_video: is_video_file(path),
        }
    }

    fn meta(ih: &str, watched: &str, disk: u64, pinned: bool) -> CacheMeta {
        CacheMeta {
            info_hash: ih.to_string(),
            title: ih.to_string(),
            file_length: disk,
            bytes_completed: disk,
            disk_bytes: disk,
            pinned,
            last_watched_at: watched.to_string(),
            created_at: watched.to_string(),
            ..Default::default()
        }
    }

    #[test]
    fn parses_http_range_headers() {
        assert_eq!(parse_range_header("bytes=0-99", 1000), Ok(Some((0, 99))));
        assert_eq!(parse_range_header("bytes=100-", 1000), Ok(Some((100, 999))));
        assert_eq!(parse_range_header("bytes=-100", 1000), Ok(Some((900, 999))));
        assert_eq!(
            parse_range_header("bytes=900-5000", 1000),
            Ok(Some((900, 999)))
        );
        assert_eq!(parse_range_header("bytes=0-0", 1), Ok(Some((0, 0))));
        assert_eq!(
            parse_range_header("bytes=0-10, 20-30", 100),
            Ok(Some((0, 10)))
        );
        assert_eq!(
            parse_range_header("items=0-5", 100),
            Err(RangeError::Invalid)
        );
        assert_eq!(
            parse_range_header("bytes=abc", 100),
            Err(RangeError::Invalid)
        );
        assert_eq!(
            parse_range_header("bytes=500-100", 1000),
            Err(RangeError::Invalid)
        );
        assert_eq!(
            parse_range_header("bytes=1000-", 1000),
            Err(RangeError::Unsatisfiable)
        );
        assert_eq!(
            parse_range_header("bytes=-10", 0),
            Err(RangeError::Unsatisfiable)
        );
        assert_eq!(
            parse_range_header("bytes=-0", 100),
            Err(RangeError::Unsatisfiable)
        );
    }

    #[test]
    fn parses_sxxexx_filenames() {
        assert_eq!(parse_season_episode("Show.S01E05.1080p.mkv"), Some((1, 5)));
        assert_eq!(parse_season_episode("Show.s2e12.webm"), Some((2, 12)));
        assert_eq!(parse_season_episode("Show 1x03.mp4"), Some((1, 3)));
        assert_eq!(
            parse_season_episode("Show Season 2 Episode 4.mkv"),
            Some((2, 4))
        );
        assert_eq!(
            parse_season_episode("Season 2/Episode 05.mkv"),
            Some((2, 5))
        );
        assert_eq!(parse_season_episode("Anime - 05 [1080p].mkv"), Some((0, 5)));
        assert_eq!(parse_season_episode("Anime [07].mkv"), Some((0, 7)));
        assert_eq!(parse_season_episode("Movie.1920x1080.mkv"), None);
        assert_eq!(parse_season_episode("Show.S01E01.sample.mkv"), None);
        assert_eq!(parse_season_episode("extras/clip.mkv"), None);
        assert_eq!(parse_season_episode("Some Movie 2019.mkv"), None);
    }

    #[test]
    fn extracts_batch_episodes_filtering_season_and_samples() {
        let files = vec![
            file(0, "Show/Show.S01E01.mkv", 1_000),
            file(1, "Show/Show.S01E02.mkv", 1_000),
            file(2, "Show/Show.S02E01.mkv", 1_100),
            file(3, "Show/Show.S02E02.mkv", 1_100),
            file(4, "Show/Show.S02E02.sample.mkv", 10),
            file(5, "Show/readme.txt", 500),
        ];
        let season2 = extract_batch_candidates(&files, 2);
        assert_eq!(season2.len(), 2);
        assert_eq!(season2[0].episode, 1);
        assert_eq!(season2[0].file_index, 2);
        assert_eq!(season2[1].episode, 2);
        assert_eq!(season2[1].file_index, 3);

        let all = extract_batch_candidates(&files, 0);
        assert_eq!(all.len(), 4);
        assert_eq!(all[0].season, 1);
        assert_eq!(all[0].episode, 1);
    }

    #[test]
    fn parses_sxxexx_batch_episode_parser_details() {
        let files = vec![
            file(0, "Season 1/Episode 01.mkv", 100),
            file(1, "Season 1/Episode 02.mkv", 100),
            file(2, "Season 1/Episode 03.mkv", 100),
        ];
        let eps = extract_batch_candidates(&files, 1);
        assert_eq!(eps.len(), 3);
        assert_eq!(eps[0].season, 1);
        assert_eq!(eps[0].episode, 1);
        assert_eq!(eps[2].episode, 3);
    }

    #[test]
    fn selects_best_video_file() {
        let files = vec![
            file(0, "readme.txt", 10_000),
            file(1, "a.mkv", 500),
            file(2, "b.mp4", 2_000),
            file(3, "c.srt", 3_000),
        ];
        assert_eq!(select_best_file(&files), Some(2));

        let no_video = vec![file(0, "a.txt", 100), file(1, "b.bin", 900)];
        assert_eq!(select_best_file(&no_video), Some(1));
        assert_eq!(select_best_file(&[]), None);
    }

    #[test]
    fn lru_eviction_spares_pinned_items_and_exclude() {
        let mut map = HashMap::new();
        map.insert(
            "pinned".to_string(),
            meta("pinned", "2020-01-01T00:00:00Z", 800, true),
        );
        map.insert(
            "old".to_string(),
            meta("old", "2021-01-01T00:00:00Z", 300, false),
        );
        map.insert(
            "new".to_string(),
            meta("new", "2022-01-01T00:00:00Z", 400, false),
        );
        map.insert(
            "excluded".to_string(),
            meta("excluded", "2019-01-01T00:00:00Z", 100, false),
        );

        // Pinned bytes do not count toward unpinned cap usage; unpinned total is
        // 300 + 400 + 100 = 800. Cap 800 -> no eviction.
        assert!(plan_lru_evictions(&map, 800, None, &HashSet::new()).is_empty());

        // Cap 600 -> evict oldest non-excluded unpinned until <= 600.
        // Unpinned total 800; evict excluded? No: exclude sparingly keeps it,
        // so "old" (oldest remaining by time) is evicted -> 500 <= 600.
        let evicted = plan_lru_evictions(&map, 600, Some("excluded"), &HashSet::new());
        assert_eq!(evicted, vec!["old".to_string()]);
        assert!(!evicted.contains(&"pinned".to_string()));
        assert!(!evicted.contains(&"excluded".to_string()));

        // Cap 100 -> must evict every unpinned non-excluded item, pin spared.
        let evicted = plan_lru_evictions(&map, 100, Some("excluded"), &HashSet::new());
        assert_eq!(evicted, vec!["old".to_string(), "new".to_string()]);
        assert!(!evicted.contains(&"pinned".to_string()));
        assert!(!evicted.contains(&"excluded".to_string()));

        // Zero cap disables eviction.
        assert!(plan_lru_evictions(&map, 0, None, &HashSet::new()).is_empty());

        // Active seeds are evicted after non-seeding candidates.
        let active: HashSet<String> = ["new".to_string()].into_iter().collect();
        let evicted = plan_lru_evictions(&map, 500, Some("excluded"), &active);
        assert_eq!(evicted, vec!["old".to_string()]);
    }

    #[test]
    fn cache_meta_helpers_and_json_compatibility() {
        let m = CacheMeta {
            info_hash: "a".repeat(40),
            file_length: 1000,
            bytes_completed: 250,
            uploaded_bytes: 500,
            ..Default::default()
        };
        assert!(!m.complete());
        assert!((m.percent() - 25.0).abs() < 1e-9);
        assert!((m.seed_ratio() - 0.5).abs() < 1e-9);

        let json = serde_json::to_string(&m).unwrap();
        let v: serde_json::Value = serde_json::from_str(&json).unwrap();
        assert_eq!(v["info_hash"], m.info_hash);
        assert_eq!(v["file_length"], 1000);
        assert_eq!(v["bytes_completed"], 250);

        // Go's index.json omits empty fields; defaults must load.
        let loaded: CacheMeta = serde_json::from_str(
            r#"{"info_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"T","file_length":100,"bytes_completed":100}"#,
        )
        .unwrap();
        assert!(loaded.complete());
        assert_eq!(loaded.title, "T");
        assert_eq!(loaded.pinned, false);
    }

    #[test]
    fn sanitizes_relative_paths_and_derives_local_path() {
        assert!(sanitize_rel_path("../evil").is_none());
        assert!(sanitize_rel_path("/etc/passwd").is_none());
        assert_eq!(
            sanitize_rel_path("Show/./S01E01.mkv").unwrap(),
            PathBuf::from("Show/S01E01.mkv")
        );
        let ih = "0".repeat(40);
        let p = local_file_path(Path::new("/cache"), &ih, "Show/file.mkv").unwrap();
        assert_eq!(
            p,
            Path::new("/cache")
                .join(&ih)
                .join("data")
                .join("Show/file.mkv")
        );
    }

    #[test]
    fn filters_only_live_download_states() {
        for s in ["metadata", "downloading", "queued", "failed"] {
            assert!(is_live_download_state(s), "expected {s} to be live");
        }
        for s in ["completed", "paused", "seeding", "idle", ""] {
            assert!(!is_live_download_state(s), "expected {s} not to be live");
        }
    }
}
