use std::cell::RefCell;
use std::collections::{HashMap, HashSet};
use std::path::PathBuf;
use std::rc::Rc;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use parking_lot::RwLock;
use slint::{ComponentHandle, Image, Model, ModelRc, Rgba8Pixel, SharedPixelBuffer, SharedString, Timer, TimerMode, VecModel, Weak};
use tokio::sync::Semaphore;

use crate::api::{
    self, ApiClient, CastMember, DirectorCard, DirectorResponse, Episode, HomeCatalogResponse,
    ImageCache, MagnetResult, MovieDetails, MultiSearchResponse, PersonCredit, PersonResponse,
    SearchResult, SeasonDetails, ShelfPayload, SubtitleItem, TVDetails,
};
use crate::config::{self, AppConfig, PlayerStateStore, TitlePlayerState, WatchedStore};
use crate::diag;
use crate::mpv::{self, MpvPlayer};
use crate::sources::{self, SourceCandidate, SourcePlan};
use crate::streamer::{
    BatchEpisode, CacheMeta, DownloadStatus, SeedConfig, StreamerEngine, StreamerOptions,
};
use crate::{
    AppWindow, CastItem, DirectorItem, EpisodeItem, HeroItem, LibraryItem, MediaCardItem,
    MovieDetail, PersonDetail, QualityOption, SearchPreviewItem, SeasonTab, ServerOption,
    ShelfDetail, ShelfSection, SubtitleOption, TVDetail,
};

const SPEED_PRESETS: &[f64] = &[0.25, 0.5, 0.75, 1.0, 1.25, 1.5, 2.0, 3.0, 4.0, 5.0];

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
enum ImageScope {
    #[default]
    Home,
    Movie,
    Tv,
    CastModal,
    Person,
    Shelf,
    Search,
    SearchPreview,
    Directors,
    Library,
    Player,
}

thread_local! {
    static PENDING_IMAGES: RefCell<HashMap<u64, (ImageScope, Box<dyn FnOnce(Image)>)>> =
        RefCell::new(HashMap::new());
    static PENDING_DIRECTOR_IMAGES: RefCell<HashMap<u64, (ImageScope, Box<dyn FnOnce(Image, Image)>)>> =
        RefCell::new(HashMap::new());
    static HOME_LAZY: RefCell<HomeLazyState> = RefCell::new(HomeLazyState::default());
    static MOVIE_SIMILAR_LAZY: RefCell<MovieSimilarLazyState> =
        RefCell::new(MovieSimilarLazyState::default());
    static CAST_LAZY: RefCell<CastLazyState> = RefCell::new(CastLazyState::default());
    static LIBRARY_MODEL: RefCell<Option<Rc<VecModel<LibraryItem>>>> = const { RefCell::new(None) };
    static LIBRARY_IMAGES: RefCell<HashMap<String, Image>> = RefCell::new(HashMap::new());
    static LIBRARY_UI: RefCell<LibraryUiCache> = RefCell::new(LibraryUiCache::default());
    static DIRECTORS_MODEL: RefCell<Option<Rc<VecModel<DirectorItem>>>> = const { RefCell::new(None) };
    static CONTINUE_WATCHING: RefCell<ContinueWatchingState> =
        RefCell::new(ContinueWatchingState::default());
    static PERSON_LAZY: RefCell<PersonLazyState> = RefCell::new(PersonLazyState::default());
}
static NEXT_IMG_TOKEN: AtomicU64 = AtomicU64::new(1);
static IMAGE_GEN: AtomicU64 = AtomicU64::new(1);

fn clear_pending_images_for_scope(scope: ImageScope) {
    PENDING_IMAGES.with(|map| map.borrow_mut().retain(|_, (s, _)| *s != scope));
}

fn clear_pending_director_images_for_scope(scope: ImageScope) {
    PENDING_DIRECTOR_IMAGES.with(|map| map.borrow_mut().retain(|_, (s, _)| *s != scope));
}

fn clear_all_non_player_pending_images() {
    PENDING_IMAGES.with(|map| map.borrow_mut().retain(|_, (s, _)| *s == ImageScope::Player));
    PENDING_DIRECTOR_IMAGES.with(|map| map.borrow_mut().retain(|_, (s, _)| *s == ImageScope::Player));
}

#[derive(Default)]
struct PlayerUiCache {
    playing: bool,
    buffering: bool,
    buffering_slow: bool,
    position: f32,
    pos_sec: i64,
    dur_sec: i64,
    timecode: String,
    buffered_pct: i32,
    buffering_meta: String,
    buffering_status: String,
    stats_text: String,
    error: String,
    stats_tick_counter: u32,
}

impl PlayerUiCache {
    fn reset(&mut self, buffering: bool) {
        *self = Self {
            buffering,
            timecode: "00:00".to_string(),
            ..Self::default()
        };
    }
}

struct LibraryUiCache {
    cache_enabled: bool,
    can_clear: bool,
    storage_summary: String,
    seed_summary: String,
    seed_kind: String,
}

impl Default for LibraryUiCache {
    fn default() -> Self {
        Self {
            cache_enabled: false,
            can_clear: false,
            storage_summary: "RAM only".to_string(),
            seed_summary: String::new(),
            seed_kind: "muted".to_string(),
        }
    }
}

#[derive(Default)]
struct ContinueWatchingState {
    model: Option<Rc<VecModel<MediaCardItem>>>,
    hashes: Vec<String>,
    images: HashMap<String, Image>,
}

#[derive(Default)]
struct PersonLazyState {
    generation: u64,
    pending: Vec<(Rc<VecModel<MediaCardItem>>, Vec<(usize, String)>)>,
}

#[derive(Default)]
struct CastLazyState {
    model: Option<Rc<VecModel<CastItem>>>,
    urls: Vec<String>,
    rest_hydrated: bool,
}

#[derive(Default)]
struct MovieSimilarLazyState {
    model: Option<Rc<VecModel<MediaCardItem>>>,
    urls: Vec<String>,
    hydrated: bool,
}

struct LazyShelf {
    model: Rc<VecModel<MediaCardItem>>,
    items: Vec<(String, u32)>,
    landscape: bool,
    hydrated: bool,
}

#[derive(Default)]
struct HomeLazyState {
    generation: u64,
    hero_model: Option<Rc<VecModel<HeroItem>>>,
    hero_urls: Vec<String>,
    hero_hydrated: Vec<bool>,
    shelves: Vec<LazyShelf>,
    dir_model: Option<Rc<VecModel<DirectorItem>>>,
    dir_urls: Vec<String>,
    dir_hydrated: bool,
    has_cw: bool,
}

#[cfg(target_os = "linux")]
fn trim_process_memory() {
    unsafe extern "C" {
        fn malloc_trim(pad: usize) -> std::ffi::c_int;
    }
    unsafe {
        let _ = malloc_trim(0);
    }
}

#[cfg(not(target_os = "linux"))]
fn trim_process_memory() {}

#[derive(Debug, Clone, PartialEq, Eq)]
enum Route {
    Home,
    Movie(i32),
    Tv(i32),
    Person { id: i32, director: bool },
    Shelf { slug: String, title: String, page: i32 },
    Search { query: String, tab: String, page: i32 },
    Directors,
    Library,
    Player,
}

impl Route {
    fn screen_name(&self) -> &'static str {
        match self {
            Route::Home => "home",
            Route::Movie(_) => "movie",
            Route::Tv(_) => "tv",
            Route::Person { .. } => "person",
            Route::Shelf { .. } => "shelf",
            Route::Search { .. } => "search",
            Route::Directors => "directors",
            Route::Library => "library",
            Route::Player => "player",
        }
    }
}

#[derive(Default)]
struct AppState {
    route: Option<Route>,
    history: Vec<Route>,
    home: Option<HomeCatalogResponse>,
    continue_watching: Vec<CacheMeta>,
    movie: Option<MovieDetails>,
    movie_magnets: Vec<MagnetResult>,
    tv: Option<TVDetails>,
    selected_season: i32,
    season: Option<SeasonDetails>,
    season_loading: bool,
    season_error: String,
    person: Option<PersonResponse>,
    director_resp: Option<DirectorResponse>,
    shelf: Option<ShelfPayload>,
    search_resp: Option<MultiSearchResponse>,
    search_resp_key: Option<(String, String, i32)>,
    directors: Vec<DirectorCard>,
    directors_era: String,
    directors_page: i32,
    directors_has_more: bool,
    library_filter: String,

    // Playback state
    title_progress: HashMap<String, f64>,
    player_key: String,
    player_kind: String,
    player_media_id: i32,
    player_season: i32,
    player_episode: i32,
    player_title: String,
    player_poster_path: String,
    player_info_hash: String,
    player_batch_mode: bool,
    player_episodes: Vec<Episode>,
    player_batch_episodes: Vec<BatchEpisode>,
    sources: Option<SourcePlan>,
    active_quality: String,
    active_cand: Option<SourceCandidate>,
    subtitles: Vec<SubtitleItem>,
    active_sub_idx: i32,
    custom_sub_path: String,
    custom_sub_name: String,
    speed: f64,
    volume: f64,
    muted: bool,
    stats_visible: bool,
    preferred_quality: String,
    sub_enabled: bool,
    sub_language: String,
    sub_offset: f64,
    sub_size: f32,
    sub_bottom: f32,
    sub_applied_file_gen: u64,
    last_resume_saved: f64,
    notice_until: Option<Instant>,
    buffering_since: Option<Instant>,
    last_batch_sync: Option<Instant>,
    prefetched_ep: Option<i32>,
    episode_marked_watched: bool,
}

pub struct Controller {
    ui: Weak<AppWindow>,
    rt: tokio::runtime::Handle,
    cfg: RwLock<AppConfig>,
    api: ApiClient,
    images: ImageCache,
    img_sem: Arc<Semaphore>,
    watched: WatchedStore,
    player_state: PlayerStateStore,
    streamer: RwLock<Option<Arc<StreamerEngine>>>,
    mpv: Option<Arc<MpvPlayer>>,
    state: RwLock<AppState>,
    player_ui: RwLock<PlayerUiCache>,
    library_tick_counter: AtomicU64,
    trim_tick_counter: AtomicU64,
    last_cast_modal_open: AtomicBool,
    detail_gen: AtomicU64,
    search_gen: AtomicU64,
    preview_gen: AtomicU64,
    shelf_gen: AtomicU64,
    stream_gen: AtomicU64,
    sub_gen: AtomicU64,
}

impl Controller {
    pub fn init(ui: &AppWindow, rt: tokio::runtime::Handle) -> Arc<Self> {
        let cfg = config::load_config();
        let api = ApiClient::new(cfg.base_url.clone());
        let images = ImageCache::new();
        let watched = WatchedStore::load();
        let player_state = PlayerStateStore::load();
        let ps = player_state.snapshot();

        let mut initial_progress = HashMap::new();
        for (k, ts) in &ps.titles {
            if ts.resume_seconds > 0.0 {
                initial_progress.insert(k.clone(), ts.resume_seconds);
            }
        }

        let mpv_player = match MpvPlayer::new(cfg.hardware_decode) {
            Ok(p) => {
                p.set_speed(ps.speed);
                p.set_volume((ps.volume * 100.0).clamp(0.0, 100.0));
                p.set_muted(ps.muted);
                p.set_sub_scale(sub_size_to_mpv_scale(ps.sub_size));
                p.set_sub_pos(sub_bottom_to_mpv_pos(ps.sub_bottom));
                Some(p)
            }
            Err(err) => {
                eprintln!("warning: libmpv initialization failed: {err}");
                None
            }
        };

        if let Some(ref player) = mpv_player {
            let ui_weak = ui.as_weak();
            if let Err(err) = mpv::attach_slint_renderer(Arc::clone(player), ui.window(), move |img| {
                if let Some(app) = ui_weak.upgrade() {
                    app.set_player_frame(img);
                }
            }) {
                eprintln!("warning: zero-copy GL renderer notifier unavailable: {err:?}");
            }
        }

        let ctrl = Arc::new(Self {
            ui: ui.as_weak(),
            rt: rt.clone(),
            cfg: RwLock::new(cfg.clone()),
            api,
            images,
            img_sem: Arc::new(Semaphore::new(4)),
            watched,
            player_state,
            streamer: RwLock::new(None),
            mpv: mpv_player,
            state: RwLock::new(AppState {
                route: Some(Route::Home),
                directors_era: "all".to_string(),
                directors_page: 1,
                directors_has_more: true,
                library_filter: "all".to_string(),
                title_progress: initial_progress,
                active_sub_idx: -1,
                speed: ps.speed,
                volume: ps.volume,
                muted: ps.muted,
                stats_visible: ps.stats_visible,
                preferred_quality: ps.preferred_quality.clone(),
                sub_enabled: ps.sub_enabled,
                sub_language: ps.sub_language.clone(),
                sub_size: ps.sub_size,
                sub_bottom: ps.sub_bottom,
                ..Default::default()
            }),
            player_ui: RwLock::new(PlayerUiCache::default()),
            library_tick_counter: AtomicU64::new(0),
            trim_tick_counter: AtomicU64::new(0),
            last_cast_modal_open: AtomicBool::new(false),
            detail_gen: AtomicU64::new(0),
            search_gen: AtomicU64::new(0),
            preview_gen: AtomicU64::new(0),
            shelf_gen: AtomicU64::new(0),
            stream_gen: AtomicU64::new(0),
            sub_gen: AtomicU64::new(0),
        });

        ui.set_player_speed(ps.speed as f32);
        ui.set_player_speed_label(SharedString::from(format_rate_label(ps.speed)));
        ui.set_player_volume(ps.volume as f32);
        ui.set_player_muted(ps.muted);
        ui.set_player_stats_visible(ps.stats_visible);
        ui.set_player_subtitle_size(ps.sub_size);
        ui.set_player_subtitle_bottom(ps.sub_bottom);

        let stamp = if diag::is_enabled() {
            concat!("v", env!("CARGO_PKG_VERSION"), " · slint + mpv · DEBUG")
        } else {
            concat!("v", env!("CARGO_PKG_VERSION"), " · slint + mpv")
        };
        ui.set_settings_stamp(SharedString::from(stamp));
        ctrl.register_debug_providers();
        ctrl.sync_settings_to_ui(ui);
        ctrl.bind_callbacks(ui);
        ctrl.start_streamer_async(cfg);
        ctrl.load_home();
        ctrl
    }

    fn register_debug_providers(self: &Arc<Self>) {
        if !diag::is_enabled() {
            return;
        }
        let c_app = Arc::clone(self);
        diag::register_provider("app", move || {
            let st = c_app.state.read();
            let cfg = c_app.cfg.read();
            let sources_counts: serde_json::Map<String, serde_json::Value> = st
                .sources
                .as_ref()
                .map(|plan| {
                    plan.available_qualities()
                        .into_iter()
                        .map(|q| {
                            let n = plan.candidates_for_quality(&q).len();
                            (q, serde_json::json!(n))
                        })
                        .collect()
                })
                .unwrap_or_default();
            serde_json::json!({
                "route": format!("{:?}", st.route),
                "history_len": st.history.len(),
                "base_url": cfg.base_url,
                "hardware_decode": cfg.hardware_decode,
                "prefetch_next_episode": cfg.prefetch_next_episode,
                "active_quality": st.active_quality,
                "sources_counts": sources_counts,
                "player_kind": st.player_kind,
                "player_title": st.player_title,
                "player_batch_mode": st.player_batch_mode,
                "subtitles_count": st.subtitles.len(),
                "active_sub_idx": st.active_sub_idx,
                "sub_enabled": st.sub_enabled,
                "sub_language": st.sub_language,
                "sub_offset": st.sub_offset,
                "sub_size": st.sub_size,
                "sub_bottom": st.sub_bottom,
                "speed": st.speed,
                "volume": st.volume,
                "muted": st.muted,
                "stats_visible": st.stats_visible,
                "preferred_quality": st.preferred_quality,
            })
        });

        let c_mpv = Arc::clone(self);
        diag::register_provider("mpv", move || {
            let Some(ref p) = c_mpv.mpv else {
                return serde_json::json!({"available": false});
            };
            let s = p.poll_state();
            serde_json::json!({
                "available": true,
                "playing": s.playing,
                "paused": s.paused,
                "buffering": s.buffering,
                "ready": s.ready,
                "eof": s.eof,
                "position_sec": s.position_sec,
                "duration_sec": s.duration_sec,
                "video_w": s.video_w,
                "video_h": s.video_h,
                "volume": s.volume,
                "muted": s.muted,
                "speed": s.speed,
                "error": s.error,
            })
        });

        let c_stream = Arc::clone(self);
        diag::register_provider("streamer", move || {
            let Some(eng) = c_stream.streamer.read().clone() else {
                return serde_json::json!({"ready": false});
            };
            serde_json::json!({
                "ready": true,
                "cache": eng.cache_summary(),
                "seed": eng.seed_summary(),
                "active": eng.active_stats(),
                "downloads": eng.active_downloads(),
            })
        });

        let c_img = Arc::clone(self);
        diag::register_provider("image_cache", move || {
            serde_json::json!({
                "memory_bytes": c_img.images.memory_bytes(),
                "disk_dir": c_img.images.disk_dir().to_string_lossy(),
            })
        });
    }

    pub fn install_timers(self: &Arc<Self>) -> Vec<Timer> {
        let mut timers = Vec::new();

        // 250ms player telemetry & resume ticker (active only on player screen)
        let ctrl_player = Arc::clone(self);
        let player_timer = Timer::default();
        player_timer.start(TimerMode::Repeated, Duration::from_millis(250), move || {
            ctrl_player.tick_player();
        });
        timers.push(player_timer);

        // 1s library & movie download progress ticker (active only on library / movie screens)
        let ctrl_lib = Arc::clone(self);
        let lib_timer = Timer::default();
        lib_timer.start(TimerMode::Repeated, Duration::from_secs(1), move || {
            ctrl_lib.tick_background_views();
        });
        timers.push(lib_timer);

        timers
    }

    pub fn shutdown(&self) {
        let pos = self.mpv.as_ref().map(|p| p.poll_state().position_sec).unwrap_or(0.0);
        let (key, ih) = {
            let st = self.state.read();
            (st.player_key.clone(), st.player_info_hash.clone())
        };
        if pos > 5.0 && !key.is_empty() {
            self.player_state.update_title(&key, |ts| {
                ts.resume_seconds = pos;
            });
        }
        if let Some(ref player) = self.mpv {
            player.stop();
        }
        if let Some(eng) = self.streamer.read().clone() {
            if pos > 5.0 && !ih.is_empty() {
                eng.save_resume(&ih, pos);
            }
            let _ = self.rt.block_on(async {
                let _ = tokio::time::timeout(Duration::from_millis(800), eng.stop_active()).await;
            });
        }
        self.player_state.flush();
    }

    fn start_streamer_async(self: &Arc<Self>, cfg: AppConfig) {
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let cache_dir = if cfg.cache_dir.trim().is_empty() {
                PathBuf::from(config::default_cache_dir())
            } else {
                PathBuf::from(cfg.cache_dir.trim())
            };
            let cap = if cfg.cache_max_gb > 0 {
                (cfg.cache_max_gb as u64) * 1024 * 1024 * 1024
            } else {
                0
            };
            let opts = StreamerOptions {
                cache_dir,
                cache_max_bytes: cap,
                seed: SeedConfig {
                    enabled: cfg.seed_enabled,
                    max_upload_kbps: cfg.max_upload_kbps,
                    max_seed_ratio: cfg.max_seed_ratio,
                    max_active_seeds: cfg.max_active_seeds.max(1),
                },
            };
            match StreamerEngine::new(opts).await {
                Ok(engine) => {
                    // Hydrate saved resume positions from disk cache
                    let cached = engine.list_cache();
                    {
                        let mut st = ctrl.state.write();
                        for it in &cached {
                            if it.resume_seconds > 0.0 && it.media_id > 0 {
                                let kind = item_kind(it);
                                let key = title_progress_key(&kind, it.media_id as i32, it.season, it.episode);
                                let entry = st.title_progress.entry(key).or_insert(0.0);
                                if it.resume_seconds > *entry {
                                    *entry = it.resume_seconds;
                                }
                            }
                        }
                    }
                    *ctrl.streamer.write() = Some(engine);
                    let ctrl_ui = Arc::clone(&ctrl);
                    let _ = slint::invoke_from_event_loop(move || {
                        ctrl_ui.refresh_continue_watching();
                        ctrl_ui.refresh_library();
                    });
                }
                Err(err) => {
                    eprintln!("warning: streamer engine init failed: {err}");
                }
            }
        });
    }

    fn bind_callbacks(self: &Arc<Self>, ui: &AppWindow) {
        // Navigation
        {
            let c = Arc::clone(self);
            ui.on_back_clicked(move || c.go_back());
        }
        {
            let c = Arc::clone(self);
            ui.on_home_clicked(move || c.navigate(Route::Home));
        }
        {
            let c = Arc::clone(self);
            ui.on_catalog_clicked(move || c.navigate(Route::Home));
        }
        {
            let c = Arc::clone(self);
            ui.on_directors_nav_clicked(move || c.navigate(Route::Directors));
        }
        {
            let c = Arc::clone(self);
            ui.on_library_nav_clicked(move || c.navigate(Route::Library));
        }
        {
            let c = Arc::clone(self);
            ui.on_settings_clicked(move || c.open_settings());
        }

        // Search & Preview
        {
            let c = Arc::clone(self);
            ui.on_search_changed(move |q| c.on_search_changed(q.to_string()));
        }
        {
            let c = Arc::clone(self);
            ui.on_search_submitted(move |q| c.open_search(q.to_string(), "all".to_string(), 1));
        }
        {
            let c = Arc::clone(self);
            ui.on_search_preview_item_clicked(move |id, mt| {
                c.close_search_preview();
                c.open_media(id, mt.as_str());
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_search_preview_see_all_clicked(move || {
                if let Some(app) = c.ui.upgrade() {
                    let q = app.get_search_text().to_string();
                    c.open_search(q, "all".to_string(), 1);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_search_preview_dismissed(move || c.close_search_preview());
        }

        // Home
        {
            let c = Arc::clone(self);
            ui.on_home_retry_clicked(move || c.load_home());
        }
        {
            let c = Arc::clone(self);
            ui.on_home_settings_clicked(move || c.open_settings());
        }
        {
            let c = Arc::clone(self);
            ui.on_hero_slide_clicked(move |idx| {
                if let Some(app) = c.ui.upgrade() {
                    app.set_hero_index(idx);
                }
                if idx >= 0 {
                    c.hydrate_hero_slide(idx as usize);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_hero_play_clicked(move |id| {
                let spot = c.state.read().home.as_ref().and_then(|h| {
                    h.spotlight.iter().find(|s| s.id == id).cloned()
                });
                if let Some(s) = spot {
                    if s.media_type == "tv" {
                        c.navigate(Route::Tv(s.id));
                    } else {
                        c.play_movie(s.id, s.title, String::new(), None);
                    }
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_hero_details_clicked(move |id| {
                let is_tv = c
                    .state
                    .read()
                    .home
                    .as_ref()
                    .and_then(|h| h.spotlight.iter().find(|s| s.id == id))
                    .map(|s| s.media_type == "tv")
                    .unwrap_or(false);
                if is_tv {
                    c.navigate(Route::Tv(id));
                } else {
                    c.navigate(Route::Movie(id));
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_continue_watching_clicked(move |idx| {
                let item = c.state.read().continue_watching.get(idx as usize).cloned();
                if let Some(it) = item {
                    c.play_cached_item(it);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_continue_watching_see_all_clicked(move || c.navigate(Route::Library));
        }
        {
            let c = Arc::clone(self);
            ui.on_media_clicked(move |id, mt| c.open_media(id, mt.as_str()));
        }
        {
            let c = Arc::clone(self);
            ui.on_shelf_see_all_clicked(move |slug| {
                let slug_s = slug.to_string();
                let title = c
                    .state
                    .read()
                    .home
                    .as_ref()
                    .and_then(|h| h.shelves.iter().find(|s| s.slug == slug_s).map(|s| s.title.clone()))
                    .unwrap_or_else(|| slug_s.clone());
                c.navigate(Route::Shelf { slug: slug_s, title, page: 1 });
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_director_clicked(move |id| c.navigate(Route::Person { id, director: true }));
        }
        {
            let c = Arc::clone(self);
            ui.on_directors_see_all_clicked(move || c.navigate(Route::Directors));
        }
        {
            let c = Arc::clone(self);
            ui.on_home_scroll_changed(move |sy, vh| c.hydrate_home_visible(sy, vh));
        }

        // Detail / Browse / Search / Directors
        {
            let c = Arc::clone(self);
            ui.on_detail_retry_clicked(move || {
                let cur = c.state.read().route.clone();
                if let Some(r) = cur {
                    c.load_route(&r);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_movie_play_clicked(move || {
                let (m, mags) = {
                    let st = c.state.read();
                    (st.movie.clone(), st.movie_magnets.clone())
                };
                if let Some(mv) = m {
                    let pre = if mags.is_empty() { None } else { Some(mags) };
                    c.play_movie(mv.id, mv.title, mv.poster_path, pre);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_movie_download_clicked(move || c.on_movie_download_clicked());
        }
        {
            let c = Arc::clone(self);
            ui.on_movie_director_clicked(move |id| c.navigate(Route::Person { id, director: true }));
        }
        {
            let c = Arc::clone(self);
            ui.on_movie_cast_clicked(move |id| c.navigate(Route::Person { id, director: false }));
        }
        {
            let c = Arc::clone(self);
            ui.on_movie_similar_clicked(move |id| c.navigate(Route::Movie(id)));
        }
        {
            let c = Arc::clone(self);
            ui.on_movie_scroll_changed(move |sy, vh| c.hydrate_movie_similar_if_visible(sy, vh));
        }
        {
            let c = Arc::clone(self);
            ui.on_tv_play_season_clicked(move || c.play_selected_season());
        }
        {
            let c = Arc::clone(self);
            ui.on_tv_season_clicked(move |season| {
                if let Some(tv_id) = c.state.read().tv.as_ref().map(|t| t.id) {
                    c.load_season(tv_id, season);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_tv_season_retry_clicked(move || {
                let (tv_id, season) = {
                    let st = c.state.read();
                    (st.tv.as_ref().map(|t| t.id), st.selected_season)
                };
                if let Some(id) = tv_id {
                    c.load_season(id, season);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_tv_episode_play_clicked(move |season, ep| c.play_tv_episode(season, ep));
        }
        {
            let c = Arc::clone(self);
            ui.on_tv_cast_clicked(move |id| c.navigate(Route::Person { id, director: false }));
        }
        {
            let c = Arc::clone(self);
            ui.on_person_tab_changed(move |tab| {
                if let Some(app) = c.ui.upgrade() {
                    app.set_person_tab(tab);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_person_credit_clicked(move |id, mt| c.open_media(id, mt.as_str()));
        }
        {
            let c = Arc::clone(self);
            ui.on_shelf_page_prev_clicked(move || c.step_shelf_page(-1));
        }
        {
            let c = Arc::clone(self);
            ui.on_shelf_page_next_clicked(move || c.step_shelf_page(1));
        }
        {
            let c = Arc::clone(self);
            ui.on_search_tab_changed(move |tab| {
                let q = match c.state.read().route.clone() {
                    Some(Route::Search { query, .. }) => query,
                    _ => return,
                };
                c.open_search(q, tab.to_string(), 1);
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_search_result_clicked(move |id, mt| c.open_media(id, mt.as_str()));
        }
        {
            let c = Arc::clone(self);
            ui.on_search_page_prev_clicked(move || c.step_search_page(-1));
        }
        {
            let c = Arc::clone(self);
            ui.on_search_page_next_clicked(move || c.step_search_page(1));
        }
        {
            let c = Arc::clone(self);
            ui.on_directors_era_changed(move |era| {
                c.load_directors(era.as_str(), 1, false);
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_directors_load_more_clicked(move || {
                let (era, next_page) = {
                    let st = c.state.read();
                    (st.directors_era.clone(), st.directors_page + 1)
                };
                c.load_directors(&era, next_page, true);
            });
        }

        // Library
        {
            let c = Arc::clone(self);
            ui.on_library_filter_changed(move |f| {
                c.state.write().library_filter = f.to_string();
                c.refresh_library();
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_library_play_clicked(move |ih| {
                let eng = c.streamer.read().clone();
                if let Some(eng) = eng {
                    let hash = ih.to_string();
                    if let Some(it) = eng.list_cache().into_iter().find(|m| m.info_hash == hash) {
                        c.play_cached_item(it);
                    }
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_library_resume_download_clicked(move |ih| {
                let hash = ih.to_string();
                let eng = c.streamer.read().clone();
                let ctrl = Arc::clone(&c);
                if let Some(eng) = eng {
                    c.rt.spawn(async move {
                        if let Some(it) = eng.list_cache().into_iter().find(|m| m.info_hash == hash) {
                            let magnet = it.magnet_uri.clone();
                            if !magnet.trim().is_empty() {
                                let _ = eng.start_download(&magnet, it).await;
                            }
                        }
                        let _ = slint::invoke_from_event_loop(move || ctrl.refresh_library());
                    });
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_library_cancel_download_clicked(move |ih| {
                let hash = ih.to_string();
                let eng = c.streamer.read().clone();
                let ctrl = Arc::clone(&c);
                if let Some(eng) = eng {
                    c.rt.spawn(async move {
                        eng.cancel_download(&hash).await;
                        let _ = slint::invoke_from_event_loop(move || ctrl.refresh_library());
                    });
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_library_seed_toggle_clicked(move |ih| {
                let hash = ih.to_string();
                let eng = c.streamer.read().clone();
                let ctrl = Arc::clone(&c);
                if let Some(eng) = eng {
                    c.rt.spawn(async move {
                        eng.toggle_item_seed(&hash);
                        let _ = slint::invoke_from_event_loop(move || ctrl.refresh_library());
                    });
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_library_pin_toggle_clicked(move |ih| {
                let hash = ih.to_string();
                let eng = c.streamer.read().clone();
                let ctrl = Arc::clone(&c);
                if let Some(eng) = eng {
                    c.rt.spawn(async move {
                        if let Some(it) = eng.list_cache().into_iter().find(|m| m.info_hash == hash) {
                            eng.set_pinned(&hash, !it.pinned);
                        }
                        let _ = slint::invoke_from_event_loop(move || ctrl.refresh_library());
                    });
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_library_clear_cache_clicked(move || c.clear_unpinned_cache());
        }
        {
            let c = Arc::clone(self);
            ui.on_library_settings_clicked(move || c.open_settings());
        }

        // Modals
        {
            let c = Arc::clone(self);
            ui.on_settings_save_requested(move || c.save_settings());
        }
        {
            let c = Arc::clone(self);
            ui.on_settings_cancelled(move || {
                if let Some(app) = c.ui.upgrade() {
                    app.set_settings_open(false);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_settings_clear_cache_clicked(move || c.clear_unpinned_cache());
        }
        {
            let c = Arc::clone(self);
            ui.on_download_quality_selected(move |q| c.start_movie_download(q.to_string()));
        }
        {
            let c = Arc::clone(self);
            ui.on_download_picker_cancelled(move || {
                if let Some(app) = c.ui.upgrade() {
                    app.set_download_picker_open(false);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_download_retry_clicked(move || {
                if let Some(id) = c.state.read().movie.as_ref().map(|m| m.id) {
                    c.fetch_movie_magnets_for_download(id);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_delete_confirmed(move |ih| {
                let hash = ih.to_string();
                let eng = c.streamer.read().clone();
                let ctrl = Arc::clone(&c);
                if let Some(eng) = eng {
                    c.rt.spawn(async move {
                        let _ = eng.delete_cache_item(&hash).await;
                        let _ = slint::invoke_from_event_loop(move || {
                            ctrl.refresh_library();
                            ctrl.refresh_continue_watching();
                        });
                    });
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_delete_cancelled(move || {
                if let Some(app) = c.ui.upgrade() {
                    app.set_delete_modal_open(false);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_cast_modal_opened(move || {
                c.last_cast_modal_open.store(true, Ordering::Release);
                c.hydrate_remaining_cast();
            });
        }

        // Player callbacks
        {
            let c = Arc::clone(self);
            ui.on_player_back_clicked(move || c.go_back());
        }
        {
            ui.on_player_pointer_activity(|| {});
        }
        {
            let c = Arc::clone(self);
            ui.on_player_play_pause_clicked(move || {
                if let Some(ref p) = c.mpv {
                    p.toggle_pause();
                    if let Some(app) = c.ui.upgrade() {
                        let next_playing = !app.get_player_playing();
                        app.set_player_playing(next_playing);
                        c.player_ui.write().playing = next_playing;
                    }
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_seek_back_clicked(move || {
                if let Some(ref p) = c.mpv {
                    p.seek_relative(-10.0);
                }
                if let Some(app) = c.ui.upgrade() {
                    let target = app.get_player_position() as f64 - 10.0;
                    let dur = app.get_player_duration() as f64;
                    update_player_seek_ui(&app, target, dur);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_seek_forward_clicked(move || {
                if let Some(ref p) = c.mpv {
                    p.seek_relative(10.0);
                }
                if let Some(app) = c.ui.upgrade() {
                    let target = app.get_player_position() as f64 + 10.0;
                    let dur = app.get_player_duration() as f64;
                    update_player_seek_ui(&app, target, dur);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_seek_requested(move |sec| {
                if let Some(ref p) = c.mpv {
                    p.seek_absolute(sec as f64);
                }
                if let Some(app) = c.ui.upgrade() {
                    let dur = app.get_player_duration() as f64;
                    update_player_seek_ui(&app, sec as f64, dur);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_volume_changed(move |v| {
                let vol = (v as f64).clamp(0.0, 1.0);
                let unmute = vol > 0.0;
                {
                    let mut st = c.state.write();
                    st.volume = vol;
                    if unmute {
                        st.muted = false;
                    }
                }
                c.player_state.update(|ps| {
                    ps.volume = vol;
                    if unmute {
                        ps.muted = false;
                    }
                });
                if let Some(ref p) = c.mpv {
                    p.set_volume(vol * 100.0);
                    if unmute {
                        p.set_muted(false);
                        if let Some(app) = c.ui.upgrade() {
                            app.set_player_muted(false);
                        }
                    }
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_mute_toggled(move |muted| {
                c.state.write().muted = muted;
                c.player_state.update(|ps| ps.muted = muted);
                if let Some(ref p) = c.mpv {
                    p.set_muted(muted);
                }
                if let Some(app) = c.ui.upgrade() {
                    app.set_player_muted(muted);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_fullscreen_toggled(move |fs| {
                if let Some(app) = c.ui.upgrade() {
                    app.window().set_fullscreen(fs);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_stats_toggled(move |visible| {
                c.state.write().stats_visible = visible;
                c.player_state.update(|ps| ps.stats_visible = visible);
                if visible {
                    c.player_ui.write().stats_text.clear();
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_subtitle_selected(move |idx| c.select_subtitle(idx));
        }
        {
            let c = Arc::clone(self);
            ui.on_player_subtitle_load_file_clicked(move || c.pick_local_subtitle());
        }
        {
            let c = Arc::clone(self);
            ui.on_player_subtitle_offset_changed(move |off| {
                let off_f = off as f64;
                let key = {
                    let mut st = c.state.write();
                    st.sub_offset = off_f;
                    st.player_key.clone()
                };
                if !key.is_empty() {
                    c.player_state.update_title(&key, |ts| ts.sub_offset = off_f);
                }
                if let Some(ref p) = c.mpv {
                    p.set_sub_delay(off_f);
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_subtitle_size_changed(move |sz| {
                c.state.write().sub_size = sz;
                c.player_state.update(|ps| ps.sub_size = sz);
                if let Some(ref p) = c.mpv {
                    p.set_sub_scale(sub_size_to_mpv_scale(sz));
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_subtitle_position_changed(move |bot| {
                c.state.write().sub_bottom = bot;
                c.player_state.update(|ps| ps.sub_bottom = bot);
                if let Some(ref p) = c.mpv {
                    p.set_sub_pos(sub_bottom_to_mpv_pos(bot));
                }
            });
        }
        {
            let c = Arc::clone(self);
            ui.on_player_speed_selected(move |rate| c.set_speed(rate as f64));
        }
        {
            let c = Arc::clone(self);
            ui.on_player_speed_step_requested(move |dir| c.step_speed(dir));
        }
        {
            let c = Arc::clone(self);
            ui.on_player_server_selected(move |idx| c.switch_server_by_index(idx as usize));
        }
        {
            let c = Arc::clone(self);
            ui.on_player_quality_selected(move |q| c.switch_quality(q.to_string()));
        }
        {
            let c = Arc::clone(self);
            ui.on_player_episode_selected(move |season, ep| c.select_player_episode(season, ep));
        }
        {
            let c = Arc::clone(self);
            ui.on_player_error_next_server_clicked(move || c.switch_next_server());
        }
        {
            let c = Arc::clone(self);
            ui.on_player_error_retry_clicked(move || c.retry_current_stream());
        }
        {
            let c = Arc::clone(self);
            ui.on_player_error_back_clicked(move || c.go_back());
        }
        {
            let c = Arc::clone(self);
            ui.on_player_buffering_retry_clicked(move || c.retry_current_stream());
        }
    }

    // -----------------------------------------------------------------------
    // Navigation & routing
    // -----------------------------------------------------------------------

    fn navigate(self: &Arc<Self>, next: Route) {
        self.close_search_preview();
        let (prev_route, leaving_player, entering_player) = {
            let mut st = self.state.write();
            if st.route.as_ref() == Some(&next) {
                return;
            }
            let was_player = matches!(st.route, Some(Route::Player));
            let is_player = matches!(next, Route::Player);
            let prev = st.route.take();
            if let Some(ref p) = prev {
                st.history.push(p.clone());
                if st.history.len() > 40 {
                    st.history.remove(0);
                }
            }
            st.route = Some(next.clone());
            (prev, was_player && !is_player, !was_player && is_player)
        };
        if leaving_player {
            self.stop_playback_keep_progress();
        }
        diag::info("ui", "navigate", serde_json::json!({"route": format!("{next:?}")}));
        self.sync_route_ui(&next);
        if let Some(app) = self.ui.upgrade() {
            if entering_player {
                self.release_background_images_for_player(&app);
            } else if let Some(ref prev) = prev_route {
                self.evict_route_images(prev, &app);
            }
        }
        self.load_route(&next);
    }

    fn go_back(self: &Arc<Self>) {
        self.close_search_preview();
        let (prev_route, next_route, leaving_player) = {
            let mut st = self.state.write();
            let was_route = st.route.clone();
            let was_player = matches!(was_route, Some(Route::Player));
            let next = st.history.pop().unwrap_or(Route::Home);
            st.route = Some(next.clone());
            let leaving = was_player && !matches!(next, Route::Player);
            (was_route, next, leaving)
        };
        if leaving_player {
            self.stop_playback_keep_progress();
        }
        self.sync_route_ui(&next_route);
        if let Some(app) = self.ui.upgrade() {
            if matches!(next_route, Route::Player) {
                self.release_background_images_for_player(&app);
            } else if let Some(ref prev) = prev_route {
                if prev != &next_route {
                    self.evict_route_images(prev, &app);
                }
            }
        }
        self.rehydrate_or_load_route(&next_route);
    }

    fn sync_route_ui(&self, route: &Route) {
        if let Some(app) = self.ui.upgrade() {
            if app.get_cast_modal_open() {
                app.set_cast_modal_open(false);
                self.clear_cast_modal_images(&app);
            }
            app.set_screen(SharedString::from(route.screen_name()));
            app.set_can_go_back(!self.state.read().history.is_empty());
            if !matches!(route, Route::Player) && app.get_player_fullscreen() {
                app.set_player_fullscreen(false);
                app.window().set_fullscreen(false);
            }
        }
    }

    fn load_route(self: &Arc<Self>, route: &Route) {
        match route {
            Route::Home => self.rehydrate_home_if_needed(),
            Route::Movie(id) => self.load_movie(*id),
            Route::Tv(id) => self.load_tv(*id),
            Route::Person { id, director } => self.load_person(*id, *director),
            Route::Shelf { slug, title, page } => self.load_shelf(slug.clone(), title.clone(), *page),
            Route::Search { query, tab, page } => self.load_search(query.clone(), tab.clone(), *page),
            Route::Directors => self.rehydrate_directors_if_needed(),
            Route::Library => self.refresh_library(),
            Route::Player => {}
        }
    }

    fn rehydrate_or_load_route(self: &Arc<Self>, route: &Route) {
        match route {
            Route::Home => self.rehydrate_home_if_needed(),
            Route::Movie(id) => {
                let cached = self.state.read().movie.clone().filter(|m| m.id == *id);
                if let Some(mv) = cached {
                    if let Some(app) = self.ui.upgrade() {
                        if app.get_movie_detail().id != mv.id {
                            self.apply_movie_to_ui(&app, &mv);
                        } else {
                            self.refresh_movie_download_badge();
                        }
                    }
                } else {
                    self.load_movie(*id);
                }
            }
            Route::Tv(id) => {
                let (cached_tv, cached_season, season_num, season_loading, season_err) = {
                    let st = self.state.read();
                    (
                        st.tv.clone().filter(|t| t.id == *id),
                        st.season.clone(),
                        st.selected_season,
                        st.season_loading,
                        st.season_error.is_empty(),
                    )
                };
                if let Some(tv) = cached_tv {
                    if let Some(app) = self.ui.upgrade() {
                        if app.get_tv_detail().id != tv.id {
                            self.apply_tv_to_ui(&app, &tv, cached_season.as_ref());
                        }
                    }
                    if cached_season.is_none() && !season_loading && season_err {
                        self.load_season(tv.id, season_num.max(1));
                    }
                } else {
                    self.load_tv(*id);
                }
            }
            Route::Person { id, director } => {
                if *director {
                    let cached = self
                        .state
                        .read()
                        .director_resp
                        .clone()
                        .filter(|d| d.person.as_ref().is_some_and(|p| p.id == *id));
                    if let Some(dr) = cached {
                        if let Some(app) = self.ui.upgrade() {
                            let cur = app.get_person_detail();
                            if cur.id != *id || !cur.is_director {
                                self.apply_director_to_ui(&app, &dr);
                            }
                        }
                    } else {
                        self.load_person(*id, true);
                    }
                } else {
                    let cached = self
                        .state
                        .read()
                        .person
                        .clone()
                        .filter(|p| p.person.as_ref().is_some_and(|x| x.id == *id));
                    if let Some(pr) = cached {
                        if let Some(app) = self.ui.upgrade() {
                            let cur = app.get_person_detail();
                            if cur.id != *id || cur.is_director {
                                self.apply_person_to_ui(&app, &pr);
                            }
                        }
                    } else {
                        self.load_person(*id, false);
                    }
                }
            }
            Route::Shelf { slug, title, page } => {
                let cached = self
                    .state
                    .read()
                    .shelf
                    .clone()
                    .filter(|sh| sh.slug == *slug && sh.page == *page);
                if let Some(sh) = cached {
                    if let Some(app) = self.ui.upgrade() {
                        if app.get_shelf_detail().items.row_count() == 0 {
                            self.apply_shelf_to_ui(&app, &sh, title);
                        }
                    }
                } else {
                    self.load_shelf(slug.clone(), title.clone(), *page);
                }
            }
            Route::Search { query, tab, page } => {
                if let Some(app) = self.ui.upgrade() {
                    app.set_search_text(SharedString::from(query.as_str()));
                    app.set_search_query(SharedString::from(query.as_str()));
                    app.set_search_tab(SharedString::from(tab.as_str()));
                }
                let cached = {
                    let st = self.state.read();
                    let matches = st
                        .search_resp_key
                        .as_ref()
                        .is_some_and(|(q, t, p)| q == query && t == tab && p == page);
                    if matches { st.search_resp.clone() } else { None }
                };
                if let Some(resp) = cached {
                    if let Some(app) = self.ui.upgrade() {
                        if app.get_search_results().row_count() == 0 {
                            self.apply_search_to_ui(&app, &resp, tab);
                        }
                    }
                } else {
                    self.load_search(query.clone(), tab.clone(), *page);
                }
            }
            Route::Directors => self.rehydrate_directors_if_needed(),
            Route::Library => self.refresh_library(),
            Route::Player => {}
        }
    }

    fn rehydrate_home_if_needed(self: &Arc<Self>) {
        let has_home = self.state.read().home.is_some();
        if !has_home {
            self.load_home();
            return;
        }
        let hero_idx = self
            .ui
            .upgrade()
            .map(|app| app.get_hero_index().max(0) as usize)
            .unwrap_or(0);
        let needs_rehydrate = HOME_LAZY.with(|cell| {
            let st = cell.borrow();
            let hero_cleared = st.hero_model.is_some()
                && !st.hero_hydrated.get(hero_idx).copied().unwrap_or(true);
            let shelf_cleared = st.shelves.first().is_some_and(|s| !s.hydrated);
            hero_cleared || shelf_cleared
        });
        if needs_rehydrate {
            self.hydrate_hero_slide(hero_idx);
            self.hydrate_home_visible(0.0, 900.0);
        }
        self.refresh_continue_watching();
    }

    fn rehydrate_directors_if_needed(self: &Arc<Self>) {
        let (dirs, era, has_more) = {
            let st = self.state.read();
            (st.directors.clone(), st.directors_era.clone(), st.directors_has_more)
        };
        if dirs.is_empty() {
            self.load_directors(if era.is_empty() { "all" } else { &era }, 1, false);
            return;
        }
        let needs_rehydrate = DIRECTORS_MODEL.with(|cell| cell.borrow().is_none());
        if needs_rehydrate {
            if let Some(app) = self.ui.upgrade() {
                self.apply_directors_to_ui(&app, &dirs, &era, has_more);
            }
        }
    }

    fn evict_route_images(&self, prev: &Route, app: &AppWindow) {
        match prev {
            Route::Person { .. } => {
                clear_pending_images_for_scope(ImageScope::Person);
                PERSON_LAZY.with(|cell| {
                    let mut st = cell.borrow_mut();
                    st.generation = st.generation.wrapping_add(1);
                    st.pending.clear();
                });
                app.set_person_detail(PersonDetail::default());
            }
            Route::Search { .. } => {
                clear_pending_images_for_scope(ImageScope::Search);
                app.set_search_results(ModelRc::default());
            }
            Route::Shelf { .. } => {
                clear_pending_images_for_scope(ImageScope::Shelf);
                app.set_shelf_detail(ShelfDetail::default());
            }
            Route::Directors => {
                clear_pending_director_images_for_scope(ImageScope::Directors);
                DIRECTORS_MODEL.with(|cell| *cell.borrow_mut() = None);
                app.set_directors(ModelRc::default());
            }
            _ => {}
        }
    }

    fn clear_cast_modal_images(&self, app: &AppWindow) {
        self.last_cast_modal_open.store(false, Ordering::Release);
        clear_pending_images_for_scope(ImageScope::CastModal);
        app.set_cast_modal_items(ModelRc::default());
        CAST_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.rest_hydrated = false;
            if let Some(ref model) = st.model {
                for i in 5..model.row_count() {
                    if let Some(mut row) = model.row_data(i) {
                        if row.image.size().width > 0 {
                            row.image = Image::default();
                            model.set_row_data(i, row);
                        }
                    }
                }
            }
        });
    }

    /// Evict all off-screen image buffers when entering `Route::Player`.
    /// Metadata stays intact in `self.state`, and resized `.rgba` files remain
    /// cached on local disk so returning to any screen re-hydrates instantly.
    fn release_background_images_for_player(&self, app: &AppWindow) {
        IMAGE_GEN.fetch_add(1, Ordering::AcqRel);
        clear_all_non_player_pending_images();
        self.images.clear_memory();

        // Home hero, shelves, directors strip
        HOME_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.generation = st.generation.wrapping_add(1);
            if let Some(ref model) = st.hero_model {
                for i in 0..model.row_count() {
                    if let Some(mut row) = model.row_data(i) {
                        if row.image.size().width > 0 {
                            row.image = Image::default();
                            model.set_row_data(i, row);
                        }
                    }
                }
            }
            for flag in &mut st.hero_hydrated {
                *flag = false;
            }
            for shelf in &mut st.shelves {
                shelf.hydrated = false;
                for i in 0..shelf.model.row_count() {
                    if let Some(mut row) = shelf.model.row_data(i) {
                        if row.image.size().width > 0 {
                            row.image = Image::default();
                            shelf.model.set_row_data(i, row);
                        }
                    }
                }
            }
            if let Some(ref model) = st.dir_model {
                for i in 0..model.row_count() {
                    if let Some(mut row) = model.row_data(i) {
                        if row.image.size().width > 0 || row.gray_image.size().width > 0 {
                            row.image = Image::default();
                            row.gray_image = Image::default();
                            model.set_row_data(i, row);
                        }
                    }
                }
            }
            st.dir_hydrated = false;
        });

        // Continue watching
        CONTINUE_WATCHING.with(|cell| {
            let mut st = cell.borrow_mut();
            st.model = None;
            st.hashes.clear();
            st.images.clear();
        });
        app.set_continue_watching(ModelRc::default());

        // Search preview & results
        app.set_search_preview_results(ModelRc::default());
        app.set_search_results(ModelRc::default());

        // Movie & TV detail + cast modal + lazy trackers (reset id = 0 so return re-hydrates)
        MOVIE_SIMILAR_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.model = None;
            st.urls.clear();
            st.hydrated = false;
        });
        CAST_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.model = None;
            st.urls.clear();
            st.rest_hydrated = false;
        });
        self.last_cast_modal_open.store(false, Ordering::Release);
        app.set_cast_modal_items(ModelRc::default());
        app.set_movie_detail(MovieDetail::default());
        app.set_tv_detail(TVDetail::default());

        // Person detail & lazy chunk state
        PERSON_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.generation = st.generation.wrapping_add(1);
            st.pending.clear();
        });
        app.set_person_detail(PersonDetail::default());

        // Shelf detail
        app.set_shelf_detail(ShelfDetail::default());

        // Directors directory
        DIRECTORS_MODEL.with(|cell| *cell.borrow_mut() = None);
        app.set_directors(ModelRc::default());

        // Library
        LIBRARY_MODEL.with(|cell| *cell.borrow_mut() = None);
        LIBRARY_IMAGES.with(|cell| cell.borrow_mut().clear());
        app.set_library_items(ModelRc::default());

        let _ = self.rt.spawn_blocking(trim_process_memory);
    }

    fn open_media(self: &Arc<Self>, id: i32, media_type: &str) {
        match media_type {
            "tv" => self.navigate(Route::Tv(id)),
            "person" => self.navigate(Route::Person { id, director: false }),
            "director" => self.navigate(Route::Person { id, director: true }),
            _ => self.navigate(Route::Movie(id)),
        }
    }

    // -----------------------------------------------------------------------
    // Home catalog
    // -----------------------------------------------------------------------

    fn load_home(self: &Arc<Self>) {
        if let Some(app) = self.ui.upgrade() {
            app.set_home_loading(true);
            app.set_home_error(SharedString::new());
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_home().await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_home_loading(false);
                match res {
                    Ok(home) => {
                        ctrl_ui.state.write().home = Some(home.clone());
                        if !matches!(ctrl_ui.state.read().route, Some(Route::Player)) {
                            ctrl_ui.apply_home_to_ui(&app, &home);
                            ctrl_ui.refresh_continue_watching();
                        }
                    }
                    Err(err) => {
                        app.set_home_error(SharedString::from(err.to_string()));
                    }
                }
            });
        });
    }

    fn apply_home_to_ui(self: &Arc<Self>, app: &AppWindow, home: &HomeCatalogResponse) {
        // Spotlight hero items
        let hero_model = Rc::new(VecModel::default());
        let mut hero_urls = Vec::new();
        for s in home.spotlight.iter().take(6) {
            hero_model.push(HeroItem {
                id: s.id,
                media_type: SharedString::from(s.media_type.as_str()),
                title: SharedString::from(s.title.as_str()),
                year: SharedString::from(year_of(&s.release_date)),
                rating: SharedString::from(format_rating(s.vote_average)),
                overview: SharedString::from(s.overview.as_str()),
                image: Image::default(),
            });
            hero_urls.push(api::backdrop_url(&s.backdrop_path, "w1280"));
        }
        app.set_hero_items(ModelRc::from(hero_model.clone()));
        app.set_hero_index(0);

        // Shelves (Now Playing preferred first)
        let mut ordered: Vec<&ShelfPayload> = home.shelves.iter().filter(|s| !s.items.is_empty()).collect();
        if let Some(pos) = ordered.iter().position(|s| {
            let slug = s.slug.to_lowercase();
            slug.contains("now-playing") || s.title.eq_ignore_ascii_case("now playing")
        }) {
            let lead = ordered.remove(pos);
            ordered.insert(0, lead);
        }

        let shelves_model = Rc::new(VecModel::default());
        let mut lazy_shelves = Vec::with_capacity(ordered.len());
        for shelf in ordered {
            let landscape = is_landscape_shelf(&shelf.slug);
            let items_model = Rc::new(VecModel::default());
            let mut img_tasks = Vec::new();
            for item in shelf.items.iter().take(20) {
                let (url, max_side) = if landscape && !item.backdrop_path.is_empty() {
                    (api::backdrop_url(&item.backdrop_path, "w780"), 560)
                } else {
                    (api::poster_url(&item.poster_path, "w500"), 480)
                };
                items_model.push(search_result_to_card(item));
                img_tasks.push((url, max_side));
            }
            shelves_model.push(ShelfSection {
                slug: SharedString::from(shelf.slug.as_str()),
                title: SharedString::from(shelf.title.as_str()),
                landscape,
                items: ModelRc::from(items_model.clone()),
            });
            lazy_shelves.push(LazyShelf {
                model: items_model,
                items: img_tasks,
                landscape,
                hydrated: false,
            });
        }
        app.set_shelves(ModelRc::from(shelves_model));

        // Directors strip (hydrated lazily when scrolled into view)
        let dir_model = Rc::new(VecModel::default());
        let mut dir_urls = Vec::new();
        for d in home.directors.iter().take(18) {
            dir_model.push(DirectorItem {
                id: d.id,
                name: SharedString::from(d.name.as_str()),
                known_for: SharedString::from(d.known_for.as_str()),
                image: Image::default(),
                gray_image: Image::default(),
            });
            dir_urls.push(api::profile_url(&d.profile_path, "w342"));
        }
        app.set_home_directors(ModelRc::from(dir_model.clone()));

        let hero_len = hero_urls.len();
        HOME_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.generation = st.generation.wrapping_add(1);
            st.hero_model = Some(hero_model);
            st.hero_urls = hero_urls;
            st.hero_hydrated = vec![false; hero_len];
            st.shelves = lazy_shelves;
            st.dir_model = Some(dir_model);
            st.dir_urls = dir_urls;
            st.dir_hydrated = false;
        });

        // Hydrate only the active hero slide and the initially visible shelves.
        self.hydrate_hero_slide(0);
        self.hydrate_home_visible(0.0, 900.0);
    }

    fn hydrate_hero_slide(self: &Arc<Self>, idx: usize) {
        let task = HOME_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            if idx >= st.hero_urls.len() || st.hero_hydrated.get(idx).copied().unwrap_or(true) {
                return None;
            }
            st.hero_hydrated[idx] = true;
            let url = st.hero_urls[idx].clone();
            let model = st.hero_model.as_ref().map(Rc::clone)?;
            (!url.is_empty()).then_some((url, model))
        });
        if let Some((url, model)) = task {
            self.hydrate_image(ImageScope::Home, url, 1280, move |img| {
                if let Some(mut row) = model.row_data(idx) {
                    row.image = img;
                    model.set_row_data(idx, row);
                }
            });
        }
    }

    fn hydrate_home_visible(self: &Arc<Self>, scroll_y: f32, viewport_h: f32) {
        let vp = viewport_h.max(540.0);
        let cutoff = scroll_y.max(0.0) + vp + 450.0;
        let (shelf_jobs, stagger_jobs, dir_job) = HOME_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            let generation = st.generation;
            let mut y: f32 = vp; // full-viewport hero band
            if st.has_cw {
                y += 360.0;
            }
            let mut shelf_jobs: Vec<(Rc<VecModel<MediaCardItem>>, Vec<(String, u32)>)> = Vec::new();
            let mut stagger_jobs: Vec<(u64, usize)> = Vec::new();
            for (idx, shelf) in st.shelves.iter_mut().enumerate() {
                let band_h = if shelf.landscape { 290.0 } else { 365.0 };
                // Always hydrate first shelf eagerly (and any shelf within viewport + lookahead).
                if !shelf.hydrated && (idx == 0 || y <= cutoff) {
                    shelf.hydrated = true;
                    let eager = shelf.items.len().min(8);
                    shelf_jobs.push((Rc::clone(&shelf.model), shelf.items[..eager].to_vec()));
                    if shelf.items.len() > eager {
                        stagger_jobs.push((generation, idx));
                    }
                }
                y += band_h;
            }
            let mut dir_job = None;
            if !st.dir_hydrated && y <= cutoff {
                st.dir_hydrated = true;
                if let Some(m) = st.dir_model.as_ref() {
                    dir_job = Some((Rc::clone(m), st.dir_urls.clone()));
                }
            }
            (shelf_jobs, stagger_jobs, dir_job)
        });

        for (model, items) in shelf_jobs {
            self.hydrate_shelf_items(&model, &items, 0);
        }
        for (generation, shelf_idx) in stagger_jobs {
            self.hydrate_home_shelf_rest(generation, shelf_idx, 8, 300);
        }
        if let Some((model, urls)) = dir_job {
            for (i, url) in urls.into_iter().enumerate() {
                if !url.is_empty() {
                    self.hydrate_director_portrait(ImageScope::Home, url, 380, Rc::clone(&model), i);
                }
            }
        }
    }

    fn hydrate_shelf_items(
        self: &Arc<Self>,
        model: &Rc<VecModel<MediaCardItem>>,
        items: &[(String, u32)],
        offset: usize,
    ) {
        for (j, (url, max_side)) in items.iter().enumerate() {
            if !url.is_empty() {
                let idx = offset + j;
                let m = Rc::clone(model);
                self.hydrate_image(ImageScope::Home, url.clone(), *max_side, move |img| {
                    if let Some(mut row) = m.row_data(idx) {
                        row.image = img;
                        m.set_row_data(idx, row);
                    }
                });
            }
        }
    }

    fn hydrate_home_shelf_rest(
        self: &Arc<Self>,
        generation: u64,
        shelf_idx: usize,
        start: usize,
        delay_ms: u64,
    ) {
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            tokio::time::sleep(Duration::from_millis(delay_ms)).await;
            let _ = slint::invoke_from_event_loop(move || {
                let job = HOME_LAZY.with(|cell| {
                    let st = cell.borrow();
                    if st.generation != generation {
                        return None;
                    }
                    let shelf = st.shelves.get(shelf_idx)?;
                    if start >= shelf.items.len() {
                        return None;
                    }
                    let end = (start + 8).min(shelf.items.len());
                    Some((
                        Rc::clone(&shelf.model),
                        shelf.items[start..end].to_vec(),
                        end,
                        shelf.items.len(),
                    ))
                });
                if let Some((model, batch, end, total)) = job {
                    ctrl.hydrate_shelf_items(&model, &batch, start);
                    if end < total {
                        ctrl.hydrate_home_shelf_rest(generation, shelf_idx, end, 200);
                    }
                }
            });
        });
    }

    fn refresh_continue_watching(self: &Arc<Self>) {
        if matches!(self.state.read().route, Some(Route::Player)) {
            return;
        }
        let Some(app) = self.ui.upgrade() else { return };
        let Some(eng) = self.streamer.read().clone() else { return };
        let items = eng.list_cache();
        let mut seen = HashSet::new();
        let mut filtered = Vec::new();
        for it in items {
            if it.resume_seconds <= 0.0 && it.bytes_completed == 0 && it.disk_bytes == 0 {
                continue;
            }
            let key = if it.media_id > 0 {
                title_progress_key(&item_kind(&it), it.media_id as i32, it.season, it.episode)
            } else {
                it.info_hash.clone()
            };
            if seen.insert(key) {
                filtered.push(it);
                if filtered.len() >= 12 {
                    break;
                }
            }
        }
        self.state.write().continue_watching = filtered.clone();
        HOME_LAZY.with(|cell| {
            cell.borrow_mut().has_cw = !filtered.is_empty();
        });

        let mut rows: Vec<(String, MediaCardItem, String)> = Vec::with_capacity(filtered.len());
        for it in &filtered {
            let sub = if it.resume_seconds >= 5.0 {
                format!("Resume · {}", format_clock(it.resume_seconds))
            } else if it.complete() {
                "Ready".to_string()
            } else {
                format!("{:.0}% cached", it.percent())
            };
            let hash = it.info_hash.clone();
            let url = api::poster_url(&it.poster_path, "w500");
            rows.push((
                hash,
                MediaCardItem {
                    id: it.media_id as i32,
                    media_type: SharedString::from(item_kind(it)),
                    title: SharedString::from(display_cache_title(it)),
                    year: SharedString::new(),
                    rating: SharedString::new(),
                    badge: SharedString::new(),
                    image: Image::default(),
                    progress: (it.percent() / 100.0) as f32,
                    subtitle: SharedString::from(sub),
                },
                url,
            ));
        }

        let to_hydrate = CONTINUE_WATCHING.with(|cell| {
            let mut st = cell.borrow_mut();
            let same_order = st
                .model
                .as_ref()
                .is_some_and(|m| m.row_count() == rows.len())
                && st.hashes.len() == rows.len()
                && rows
                    .iter()
                    .enumerate()
                    .all(|(i, (hash, _, _))| st.hashes.get(i) == Some(hash));
            if same_order {
                let model = Rc::clone(st.model.as_ref().unwrap());
                let mut missing = Vec::new();
                let mut live_hashes = Vec::with_capacity(rows.len());
                for (i, (hash, mut item, url)) in rows.into_iter().enumerate() {
                    live_hashes.push(hash.clone());
                    if item.image.size().width == 0 {
                        if let Some(img) = st.images.get(&hash) {
                            item.image = img.clone();
                        }
                    }
                    if let Some(cur) = model.row_data(i) {
                        if item.image.size().width == 0 && cur.image.size().width > 0 {
                            item.image = cur.image.clone();
                            st.images.insert(hash.clone(), item.image.clone());
                        }
                        if !media_card_meta_eq(&cur, &item) {
                            model.set_row_data(i, item.clone());
                        }
                        if item.image.size().width == 0 && !url.is_empty() {
                            missing.push((i, hash, url));
                        }
                    } else if !url.is_empty() {
                        missing.push((i, hash, url));
                    }
                }
                let keep: HashSet<String> = live_hashes.iter().cloned().collect();
                st.images.retain(|k, _| keep.contains(k));
                st.hashes = live_hashes;
                missing
            } else {
                let model = Rc::new(VecModel::default());
                let mut hashes = Vec::with_capacity(rows.len());
                let mut missing = Vec::new();
                for (i, (hash, mut item, url)) in rows.into_iter().enumerate() {
                    if item.image.size().width == 0 {
                        if let Some(img) = st.images.get(&hash) {
                            item.image = img.clone();
                        }
                    }
                    if item.image.size().width == 0 && !url.is_empty() {
                        missing.push((i, hash.clone(), url));
                    }
                    hashes.push(hash);
                    model.push(item);
                }
                let keep: HashSet<String> = hashes.iter().cloned().collect();
                st.images.retain(|k, _| keep.contains(k));
                st.model = Some(model.clone());
                st.hashes = hashes;
                app.set_continue_watching(ModelRc::from(model));
                missing
            }
        });

        for (i, info_hash, url) in to_hydrate {
            self.hydrate_image(ImageScope::Home, url, 480, move |img| {
                CONTINUE_WATCHING.with(|cell| {
                    let mut st = cell.borrow_mut();
                    st.images.insert(info_hash.clone(), img.clone());
                    if let Some(model) = st.model.as_ref() {
                        if st.hashes.get(i).map(|h| h == &info_hash).unwrap_or(false) {
                            if let Some(mut row) = model.row_data(i) {
                                row.image = img;
                                model.set_row_data(i, row);
                            }
                        }
                    }
                });
            });
        }
    }

    // -----------------------------------------------------------------------
    // Movie / TV / Person / Shelf / Search / Directors
    // -----------------------------------------------------------------------

    fn load_movie(self: &Arc<Self>, id: i32) {
        let epoch = self.detail_gen.fetch_add(1, Ordering::AcqRel) + 1;
        {
            let mut st = self.state.write();
            st.movie = None;
            st.movie_magnets.clear();
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_detail_loading(true);
            app.set_detail_error(SharedString::new());
            app.set_download_picker_open(false);
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_movie(id).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.detail_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_detail_loading(false);
                match res {
                    Ok(mv) => {
                        ctrl_ui.state.write().movie = Some(mv.clone());
                        ctrl_ui.apply_movie_to_ui(&app, &mv);
                    }
                    Err(err) => app.set_detail_error(SharedString::from(err.to_string())),
                }
            });
        });

        // Pre-warm movie magnets quietly in background
        let ctrl_m = Arc::clone(self);
        self.rt.spawn(async move {
            if let Ok(mags) = ctrl_m.api.get_movie_magnets(id, false).await {
                if ctrl_m.detail_gen.load(Ordering::Acquire) == epoch {
                    ctrl_m.state.write().movie_magnets = mags;
                }
            }
        });
    }

    fn apply_movie_to_ui(self: &Arc<Self>, app: &AppWindow, mv: &MovieDetails) {
        let saved = self
            .state
            .read()
            .title_progress
            .get(&title_progress_key("movie", mv.id, 0, 0))
            .copied()
            .unwrap_or(0.0);
        let runtime_sec = (mv.runtime.max(0) as f64) * 60.0;
        let ratio = if saved > 5.0 && runtime_sec > 0.0 {
            (saved / runtime_sec).clamp(0.0, 1.0) as f32
        } else {
            0.0
        };
        let play_label = if saved > 5.0 && ratio == 0.0 {
            format!("Resume · {}", format_clock(saved))
        } else if saved > 5.0 {
            "Resume".to_string()
        } else {
            "Play".to_string()
        };
        let watched_text = if ratio >= 0.95 {
            "WATCHED".to_string()
        } else if ratio > 0.0 {
            format!("{} / {}", format_clock(saved), format_clock(runtime_sec))
        } else {
            String::new()
        };

        let (dl_label, dl_kind) = self.movie_download_badge(mv.id);
        let genres: Vec<SharedString> = mv.genres.iter().map(|g| SharedString::from(g.name.as_str())).collect();
        let cast_model = self.build_and_hydrate_cast(
            mv.credits.as_ref().map(|cr| cr.cast.as_slice()).unwrap_or(&[]),
            ImageScope::Movie,
        );
        let (dir_id, dir_name) = mv
            .director()
            .map(|d| (d.id, d.name.clone()))
            .unwrap_or((0, String::new()));

        let related = mv.related_movies(18);
        let similar_model = Rc::new(VecModel::default());
        let mut similar_urls = Vec::with_capacity(related.len());
        for item in &related {
            similar_model.push(search_result_to_card(item));
            similar_urls.push(api::poster_url(&item.poster_path, "w500"));
        }

        app.set_movie_detail(MovieDetail {
            id: mv.id,
            title: SharedString::from(mv.title.as_str()),
            year: SharedString::from(year_of(&mv.release_date)),
            runtime: SharedString::from(format_runtime(mv.runtime)),
            rating: SharedString::from(format_rating(mv.vote_average)),
            overview: SharedString::from(mv.overview.as_str()),
            tagline: SharedString::from(mv.tagline.as_str()),
            genres: ModelRc::new(VecModel::from(genres)),
            director_id: dir_id,
            director_name: SharedString::from(dir_name),
            backdrop: Image::default(),
            poster: Image::default(),
            play_label: SharedString::from(play_label),
            watched_ratio: ratio,
            watched_text: SharedString::from(watched_text),
            download_label: SharedString::from(dl_label),
            download_kind: SharedString::from(dl_kind),
            cast: cast_model,
            similar: ModelRc::from(similar_model.clone()),
        });

        let mv_id = mv.id;
        MOVIE_SIMILAR_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.model = Some(similar_model);
            st.urls = similar_urls;
            st.hydrated = false;
        });

        let url = api::backdrop_url(&mv.backdrop_path, "w1280");
        if !url.is_empty() {
            let ui_weak = self.ui.clone();
            self.hydrate_image(ImageScope::Movie, url, 1280, move |img| {
                if let Some(app) = ui_weak.upgrade() {
                    let mut d = app.get_movie_detail();
                    if d.id == mv_id {
                        d.backdrop = img;
                        app.set_movie_detail(d);
                    }
                }
            });
        }
        let url = api::poster_url(&mv.poster_path, "w500");
        if !url.is_empty() {
            let ui_weak = self.ui.clone();
            self.hydrate_image(ImageScope::Movie, url, 520, move |img| {
                if let Some(app) = ui_weak.upgrade() {
                    let mut d = app.get_movie_detail();
                    if d.id == mv_id {
                        d.poster = img;
                        app.set_movie_detail(d);
                    }
                }
            });
        }
        // Hydrate similar-movie posters immediately if already near viewport on tall displays;
        // otherwise they hydrate lazily as the user scrolls down.
        self.hydrate_movie_similar_if_visible(0.0, 800.0);
    }

    fn hydrate_movie_similar_if_visible(self: &Arc<Self>, scroll_y: f32, viewport_h: f32) {
        // Hero (~560-640px) + Cast (~130px) puts the similar shelf around ~740px.
        let cutoff = scroll_y.max(0.0) + viewport_h.max(600.0) + 220.0;
        if cutoff < 720.0 {
            return;
        }
        let job = MOVIE_SIMILAR_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            if st.hydrated || st.urls.is_empty() {
                return None;
            }
            st.hydrated = true;
            let model = st.model.as_ref().map(Rc::clone)?;
            Some((model, st.urls.clone()))
        });
        if let Some((model, urls)) = job {
            for (i, url) in urls.into_iter().enumerate() {
                if !url.is_empty() {
                    self.hydrate_image(ImageScope::Movie, url, 480, {
                        let m = Rc::clone(&model);
                        move |img| {
                            if let Some(mut row) = m.row_data(i) {
                                row.image = img;
                                m.set_row_data(i, row);
                            }
                        }
                    });
                }
            }
        }
    }

    fn movie_download_badge(&self, movie_id: i32) -> (String, String) {
        let Some(eng) = self.streamer.read().clone() else {
            return ("DOWNLOAD".to_string(), "idle".to_string());
        };
        match eng.download_for_media("movie", movie_id as i64) {
            Some(st) => match st.state.as_str() {
                "metadata" | "queued" => ("STARTING".to_string(), "starting".to_string()),
                "downloading" => (format!("{:.0}%", st.percent.clamp(0.0, 100.0)), "downloading".to_string()),
                "completed" => ("DOWNLOADED".to_string(), "completed".to_string()),
                _ => ("DOWNLOAD".to_string(), "idle".to_string()),
            },
            None => ("DOWNLOAD".to_string(), "idle".to_string()),
        }
    }

    fn refresh_movie_download_badge(&self) {
        let Some(app) = self.ui.upgrade() else { return };
        let Some(mv_id) = self.state.read().movie.as_ref().map(|m| m.id) else { return };
        let (lbl, kind) = self.movie_download_badge(mv_id);
        let mut d = app.get_movie_detail();
        if d.id == mv_id && (d.download_label.as_str() != lbl || d.download_kind.as_str() != kind) {
            d.download_label = SharedString::from(lbl);
            d.download_kind = SharedString::from(kind);
            app.set_movie_detail(d);
        }
    }

    fn on_movie_download_clicked(self: &Arc<Self>) {
        let Some(mv) = self.state.read().movie.clone() else { return };
        let (_, kind) = self.movie_download_badge(mv.id);
        if matches!(kind.as_str(), "starting" | "downloading" | "completed") {
            self.state.write().library_filter = "downloaded".to_string();
            if let Some(app) = self.ui.upgrade() {
                app.set_library_filter(SharedString::from("downloaded"));
            }
            self.navigate(Route::Library);
            return;
        }
        let cache_on = self
            .streamer
            .read()
            .as_ref()
            .map(|e| e.cache_summary().enabled)
            .unwrap_or(false);
        let Some(app) = self.ui.upgrade() else { return };
        app.set_download_cache_enabled(cache_on);
        app.set_download_error(SharedString::new());
        app.set_download_unavailable(false);
        app.set_download_picker_open(true);
        if !cache_on {
            return;
        }
        let mags = self.state.read().movie_magnets.clone();
        if mags.is_empty() {
            self.fetch_movie_magnets_for_download(mv.id);
        } else {
            self.populate_download_qualities(&app, &mags);
        }
    }

    fn fetch_movie_magnets_for_download(self: &Arc<Self>, movie_id: i32) {
        if let Some(app) = self.ui.upgrade() {
            app.set_download_loading(true);
            app.set_download_unavailable(false);
            app.set_download_error(SharedString::new());
        }
        let epoch = self.detail_gen.load(Ordering::Acquire);
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_movie_magnets(movie_id, false).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.detail_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_download_loading(false);
                match res {
                    Ok(mags) if !mags.is_empty() => {
                        ctrl_ui.state.write().movie_magnets = mags.clone();
                        ctrl_ui.populate_download_qualities(&app, &mags);
                    }
                    Ok(_) => app.set_download_unavailable(true),
                    Err(err) => {
                        app.set_download_unavailable(true);
                        app.set_download_error(SharedString::from(err.to_string()));
                    }
                }
            });
        });
    }

    fn populate_download_qualities(&self, app: &AppWindow, mags: &[MagnetResult]) {
        let plan = sources::build_source_plan(mags);
        let quals = plan.available_qualities();
        if quals.is_empty() {
            app.set_download_unavailable(true);
            return;
        }
        let opts: Vec<QualityOption> = quals
            .into_iter()
            .filter_map(|q| {
                let best = plan.candidates_for_quality(&q).into_iter().next()?;
                Some(QualityOption {
                    quality: SharedString::from(q),
                    size_text: SharedString::from(best.magnet.format_size()),
                })
            })
            .collect();
        app.set_download_qualities(ModelRc::new(VecModel::from(opts)));
    }

    fn start_movie_download(self: &Arc<Self>, quality: String) {
        let (mv, mags, eng) = {
            let st = self.state.read();
            (st.movie.clone(), st.movie_magnets.clone(), self.streamer.read().clone())
        };
        let (Some(mv), Some(eng)) = (mv, eng) else { return };
        let plan = sources::build_source_plan(&mags);
        let Some(best) = plan.candidates_for_quality(&quality).into_iter().next() else {
            return;
        };
        if let Some(app) = self.ui.upgrade() {
            app.set_download_picker_open(false);
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let raw = if !best.magnet.magnet_uri.trim().is_empty() {
                best.magnet.magnet_uri.clone()
            } else {
                best.magnet.link.clone()
            };
            let uri = if raw.to_lowercase().starts_with("magnet:?") {
                raw
            } else {
                ctrl.api.resolve_magnet(&raw).await.unwrap_or(raw)
            };
            let meta = CacheMeta {
                title: mv.title,
                kind: "movie".to_string(),
                media_id: mv.id as i64,
                poster_path: mv.poster_path,
                quality,
                pinned: true,
                ..Default::default()
            };
            let res = eng.start_download(&uri, meta).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if let Err(err) = res {
                    if let Some(app) = ctrl_ui.ui.upgrade() {
                        app.set_download_error(SharedString::from(err.to_string()));
                        app.set_download_picker_open(true);
                    }
                } else {
                    ctrl_ui.refresh_movie_download_badge();
                }
            });
        });
    }

    fn load_tv(self: &Arc<Self>, id: i32) {
        let epoch = self.detail_gen.fetch_add(1, Ordering::AcqRel) + 1;
        {
            let mut st = self.state.write();
            st.tv = None;
            st.season = None;
            st.selected_season = 1;
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_detail_loading(true);
            app.set_detail_error(SharedString::new());
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_tv(id).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.detail_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_detail_loading(false);
                match res {
                    Ok(tv) => {
                        let first_season = tv
                            .seasons
                            .iter()
                            .find(|s| s.season_number > 0)
                            .map(|s| s.season_number)
                            .unwrap_or(1);
                        {
                            let mut st = ctrl_ui.state.write();
                            st.tv = Some(tv.clone());
                            st.selected_season = first_season;
                            st.season = None;
                            st.season_loading = true;
                            st.season_error.clear();
                        }
                        ctrl_ui.apply_tv_to_ui(&app, &tv, None);
                        ctrl_ui.load_season(tv.id, first_season);
                    }
                    Err(err) => app.set_detail_error(SharedString::from(err.to_string())),
                }
            });
        });
    }

    fn load_season(self: &Arc<Self>, tv_id: i32, season: i32) {
        {
            let mut st = self.state.write();
            st.selected_season = season;
            st.season = None;
            st.season_loading = true;
            st.season_error.clear();
        }
        if let Some(app) = self.ui.upgrade() {
            if let Some(tv) = self.state.read().tv.clone() {
                self.apply_tv_to_ui(&app, &tv, None);
            }
        }
        let epoch = self.detail_gen.load(Ordering::Acquire);
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_season(tv_id, season).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.detail_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                if ctrl_ui.state.read().selected_season != season {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                match res {
                    Ok(sd) => {
                        {
                            let mut st = ctrl_ui.state.write();
                            st.season = Some(sd.clone());
                            st.season_loading = false;
                            st.season_error.clear();
                        }
                        if let Some(tv) = ctrl_ui.state.read().tv.clone() {
                            ctrl_ui.apply_tv_to_ui(&app, &tv, Some(&sd));
                        }
                    }
                    Err(err) => {
                        {
                            let mut st = ctrl_ui.state.write();
                            st.season = None;
                            st.season_loading = false;
                            st.season_error = err.to_string();
                        }
                        if let Some(tv) = ctrl_ui.state.read().tv.clone() {
                            ctrl_ui.apply_tv_to_ui(&app, &tv, None);
                        }
                    }
                }
            });
        });
    }

    fn apply_tv_to_ui(self: &Arc<Self>, app: &AppWindow, tv: &TVDetails, season: Option<&SeasonDetails>) {
        let (selected, season_loading, season_error) = {
            let st = self.state.read();
            (
                st.selected_season.max(0),
                st.season_loading,
                st.season_error.clone(),
            )
        };
        let mut seasons: Vec<_> = tv.seasons.iter().filter(|s| s.season_number > 0).collect();
        seasons.extend(tv.seasons.iter().filter(|s| s.season_number == 0));
        let season_tabs: Vec<SeasonTab> = seasons
            .into_iter()
            .map(|s| SeasonTab {
                season: s.season_number,
                label: SharedString::from(if s.season_number == 0 {
                    "Specials".to_string()
                } else {
                    format!("S{:02}", s.season_number)
                }),
            })
            .collect();

        let ep_model = Rc::new(VecModel::default());
        let mut still_urls = Vec::new();
        if let Some(sd) = season {
            let progress_map = self.state.read().title_progress.clone();
            for ep in &sd.episodes {
                let key = title_progress_key("episode", tv.id, selected, ep.episode_number);
                let saved = progress_map.get(&key).copied().unwrap_or(0.0);
                let total = (ep.runtime.max(0) as f64) * 60.0;
                let ratio = if saved > 5.0 && total > 0.0 {
                    (saved / total).clamp(0.0, 1.0) as f32
                } else {
                    0.0
                };
                let watched = self.watched.is_episode_watched(tv.id, selected, ep.episode_number);
                let plabel = if ratio > 0.0 && !watched {
                    format!("{} / {}", format_clock(saved), format_clock(total))
                } else {
                    String::new()
                };
                ep_model.push(EpisodeItem {
                    season: selected,
                    episode: ep.episode_number,
                    title: SharedString::from(ep.name.as_str()),
                    overview: SharedString::from(ep.overview.as_str()),
                    runtime: SharedString::from(format_runtime(ep.runtime)),
                    image: Image::default(),
                    watched,
                    progress: ratio,
                    progress_label: SharedString::from(plabel),
                    batch_file_index: -1,
                    batch_percent: 0.0,
                    batch_label: SharedString::new(),
                    active: false,
                });
                still_urls.push(api::backdrop_url(&ep.still_path, "w500"));
            }
        }

        let genres: Vec<SharedString> = tv.genres.iter().map(|g| SharedString::from(g.name.as_str())).collect();
        let existing = app.get_tv_detail();
        let same_tv = existing.id == tv.id;
        let cast_model = if same_tv {
            existing.cast
        } else {
            self.build_and_hydrate_cast(
                tv.credits.as_ref().map(|cr| cr.cast.as_slice()).unwrap_or(&[]),
                ImageScope::Tv,
            )
        };
        let season_heading = if selected == 0 {
            "Specials".to_string()
        } else {
            format!("Season {selected}")
        };

        app.set_tv_detail(TVDetail {
            id: tv.id,
            title: SharedString::from(tv.name.as_str()),
            year: SharedString::from(year_of(&tv.first_air_date)),
            seasons_label: SharedString::from(if tv.number_of_seasons > 0 {
                format!("{} Seasons", tv.number_of_seasons)
            } else {
                String::new()
            }),
            rating: SharedString::from(format_rating(tv.vote_average)),
            overview: SharedString::from(tv.overview.as_str()),
            tagline: SharedString::from(tv.tagline.as_str()),
            genres: ModelRc::new(VecModel::from(genres)),
            backdrop: if same_tv { existing.backdrop } else { Image::default() },
            poster: if same_tv { existing.poster } else { Image::default() },
            seasons: ModelRc::new(VecModel::from(season_tabs)),
            selected_season: selected,
            season_heading: SharedString::from(season_heading),
            season_loading,
            season_error: SharedString::from(season_error),
            episodes: ModelRc::from(ep_model.clone()),
            cast: cast_model,
        });

        if !same_tv {
            let tv_id = tv.id;
            let url = api::backdrop_url(&tv.backdrop_path, "w1280");
            if !url.is_empty() {
                let ui_weak = self.ui.clone();
                self.hydrate_image(ImageScope::Tv, url, 1280, move |img| {
                    if let Some(app) = ui_weak.upgrade() {
                        let mut d = app.get_tv_detail();
                        if d.id == tv_id {
                            d.backdrop = img;
                            app.set_tv_detail(d);
                        }
                    }
                });
            }
            let url = api::poster_url(&tv.poster_path, "w500");
            if !url.is_empty() {
                let ui_weak = self.ui.clone();
                self.hydrate_image(ImageScope::Tv, url, 520, move |img| {
                    if let Some(app) = ui_weak.upgrade() {
                        let mut d = app.get_tv_detail();
                        if d.id == tv_id {
                            d.poster = img;
                            app.set_tv_detail(d);
                        }
                    }
                });
            }
        }
        for (i, url) in still_urls.into_iter().enumerate() {
            if !url.is_empty() {
                self.hydrate_image(ImageScope::Tv, url, 360, {
                    let m = Rc::clone(&ep_model);
                    move |img| {
                        if let Some(mut row) = m.row_data(i) {
                            row.image = img;
                            m.set_row_data(i, row);
                        }
                    }
                });
            }
        }
    }

    fn load_person(self: &Arc<Self>, id: i32, director: bool) {
        let epoch = self.detail_gen.fetch_add(1, Ordering::AcqRel) + 1;
        {
            let mut st = self.state.write();
            st.person = None;
            st.director_resp = None;
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_detail_loading(true);
            app.set_detail_error(SharedString::new());
            app.set_person_tab(SharedString::from("films"));
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            if director {
                let res = ctrl.api.get_director(id).await;
                let ctrl_ui = Arc::clone(&ctrl);
                let _ = slint::invoke_from_event_loop(move || {
                    if ctrl_ui.detail_gen.load(Ordering::Acquire) != epoch {
                        return;
                    }
                    let Some(app) = ctrl_ui.ui.upgrade() else { return };
                    app.set_detail_loading(false);
                    match res {
                        Ok(dr) => {
                            ctrl_ui.state.write().director_resp = Some(dr.clone());
                            ctrl_ui.apply_director_to_ui(&app, &dr);
                        }
                        Err(err) => app.set_detail_error(SharedString::from(err.to_string())),
                    }
                });
            } else {
                let res = ctrl.api.get_person(id).await;
                let ctrl_ui = Arc::clone(&ctrl);
                let _ = slint::invoke_from_event_loop(move || {
                    if ctrl_ui.detail_gen.load(Ordering::Acquire) != epoch {
                        return;
                    }
                    let Some(app) = ctrl_ui.ui.upgrade() else { return };
                    app.set_detail_loading(false);
                    match res {
                        Ok(pr) => {
                            ctrl_ui.state.write().person = Some(pr.clone());
                            ctrl_ui.apply_person_to_ui(&app, &pr);
                        }
                        Err(err) => app.set_detail_error(SharedString::from(err.to_string())),
                    }
                });
            }
        });
    }

    fn apply_director_to_ui(self: &Arc<Self>, app: &AppWindow, dr: &DirectorResponse) {
        let Some(p) = dr.person.as_ref() else { return };
        let films_model = Rc::new(VecModel::default());
        let mut urls = Vec::new();
        for f in &dr.films {
            films_model.push(search_result_to_card(f));
            urls.push(api::poster_url(&f.poster_path, "w500"));
        }
        app.set_person_detail(PersonDetail {
            id: p.id,
            name: SharedString::from(p.name.as_str()),
            meta: SharedString::from(person_meta(p)),
            biography: SharedString::from(p.biography.as_str()),
            image: Image::default(),
            is_director: true,
            films_label: SharedString::from(format!("Films ({})", dr.films.len())),
            series_label: SharedString::new(),
            directing_label: SharedString::new(),
            films: ModelRc::from(films_model.clone()),
            series: ModelRc::default(),
            directing: ModelRc::default(),
        });
        let pid = p.id;
        let url = api::profile_url(&p.profile_path, "w342");
        if !url.is_empty() {
            let ui_weak = self.ui.clone();
            self.hydrate_image(ImageScope::Person, url, 420, move |img| {
                if let Some(app) = ui_weak.upgrade() {
                    let mut d = app.get_person_detail();
                    if d.id == pid {
                        d.image = img;
                        app.set_person_detail(d);
                    }
                }
            });
        }
        for (i, url) in urls.into_iter().enumerate() {
            if !url.is_empty() {
                self.hydrate_image(ImageScope::Person, url, 480, {
                    let m = Rc::clone(&films_model);
                    move |img| {
                        if let Some(mut row) = m.row_data(i) {
                            row.image = img;
                            m.set_row_data(i, row);
                        }
                    }
                });
            }
        }
    }

    fn apply_person_to_ui(self: &Arc<Self>, app: &AppWindow, pr: &PersonResponse) {
        let Some(p) = pr.person.as_ref() else { return };
        let mut films = Vec::new();
        let mut series = Vec::new();
        let mut seen_movie = HashSet::new();
        let mut seen_tv = HashSet::new();
        for cr in &pr.acting {
            if cr.media_type == "tv" {
                if seen_tv.insert(cr.id) {
                    series.push(cr.clone());
                }
            } else if seen_movie.insert(cr.id) {
                films.push(cr.clone());
            }
        }
        let mut directing = Vec::new();
        let mut seen_dir = HashSet::new();
        for cr in &pr.directing {
            if seen_dir.insert((cr.media_type.clone(), cr.id)) {
                directing.push(cr.clone());
            }
        }
        let is_actor = p.known_for_department.to_lowercase().contains("act") && !pr.acting.is_empty();
        let show_directing = !is_actor && !directing.is_empty();

        let default_tab = if !films.is_empty() {
            "films"
        } else if !series.is_empty() {
            "series"
        } else if show_directing {
            "directing"
        } else {
            "films"
        };
        app.set_person_tab(SharedString::from(default_tab));

        let lazy_generation = PERSON_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.generation = st.generation.wrapping_add(1);
            st.pending.clear();
            st.generation
        });
        let films_model = self.credit_vec_model(&films, 24);
        let series_model = self.credit_vec_model(&series, 24);
        let dir_model = if show_directing {
            self.credit_vec_model(&directing, 24)
        } else {
            Rc::new(VecModel::default())
        };
        if PERSON_LAZY.with(|cell| !cell.borrow().pending.is_empty()) {
            self.spawn_person_lazy_chunk(lazy_generation, 450);
        }
        app.set_person_detail(PersonDetail {
            id: p.id,
            name: SharedString::from(p.name.as_str()),
            meta: SharedString::from(person_meta(p)),
            biography: SharedString::from(p.biography.as_str()),
            image: Image::default(),
            is_director: false,
            films_label: SharedString::from(format!("Films ({})", films.len())),
            series_label: SharedString::from(format!("Series ({})", series.len())),
            directing_label: if show_directing {
                SharedString::from(format!("Directing ({})", directing.len()))
            } else {
                SharedString::new()
            },
            films: ModelRc::from(films_model),
            series: ModelRc::from(series_model),
            directing: ModelRc::from(dir_model),
        });
        let pid = p.id;
        let url = api::profile_url(&p.profile_path, "w342");
        if !url.is_empty() {
            let ui_weak = self.ui.clone();
            self.hydrate_image(ImageScope::Person, url, 420, move |img| {
                if let Some(app) = ui_weak.upgrade() {
                    let mut d = app.get_person_detail();
                    if d.id == pid {
                        d.image = img;
                        app.set_person_detail(d);
                    }
                }
            });
        }
    }

    fn credit_vec_model(
        self: &Arc<Self>,
        credits: &[PersonCredit],
        eager_limit: usize,
    ) -> Rc<VecModel<MediaCardItem>> {
        let model = Rc::new(VecModel::default());
        let mut urls = Vec::new();
        for cr in credits.iter().take(120) {
            model.push(MediaCardItem {
                id: cr.id,
                media_type: SharedString::from(if cr.media_type.is_empty() { "movie" } else { &cr.media_type }),
                title: SharedString::from(cr.display_title()),
                year: SharedString::from(cr.display_year()),
                rating: SharedString::from(format_rating(cr.vote_average)),
                badge: SharedString::from(if cr.media_type == "tv" { "SERIES" } else { "" }),
                image: Image::default(),
                progress: 0.0,
                subtitle: SharedString::new(),
            });
            urls.push(api::poster_url(&cr.poster_path, "w500"));
        }
        let eager = eager_limit.min(urls.len());
        for (i, url) in urls[..eager].iter().enumerate() {
            if !url.is_empty() {
                let m = Rc::clone(&model);
                self.hydrate_image(ImageScope::Person, url.clone(), 480, move |img| {
                    if let Some(mut row) = m.row_data(i) {
                        row.image = img;
                        m.set_row_data(i, row);
                    }
                });
            }
        }
        if urls.len() > eager {
            let remaining: Vec<(usize, String)> = urls
                .into_iter()
                .enumerate()
                .skip(eager)
                .collect();
            PERSON_LAZY.with(|cell| {
                cell.borrow_mut().pending.push((Rc::clone(&model), remaining));
            });
        }
        model
    }

    fn spawn_person_lazy_chunk(self: &Arc<Self>, generation: u64, delay_ms: u64) {
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            tokio::time::sleep(Duration::from_millis(delay_ms)).await;
            let _ = slint::invoke_from_event_loop(move || {
                ctrl.hydrate_person_lazy_chunk(generation);
            });
        });
    }

    fn hydrate_person_lazy_chunk(self: &Arc<Self>, generation: u64) {
        let (jobs, has_more) = PERSON_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            if st.generation != generation {
                return (Vec::new(), false);
            }
            let mut jobs = Vec::new();
            for (model, items) in st.pending.iter_mut() {
                if items.is_empty() {
                    continue;
                }
                let take = items.len().min(8);
                let batch: Vec<(usize, String)> = items.drain(..take).collect();
                jobs.push((Rc::clone(model), batch));
            }
            st.pending.retain(|(_, items)| !items.is_empty());
            let has_more = !st.pending.is_empty();
            (jobs, has_more)
        });
        for (model, batch) in jobs {
            for (idx, url) in batch {
                if url.is_empty() {
                    continue;
                }
                let m = Rc::clone(&model);
                self.hydrate_image(ImageScope::Person, url, 480, move |img| {
                    if let Some(mut row) = m.row_data(idx) {
                        row.image = img;
                        m.set_row_data(idx, row);
                    }
                });
            }
        }
        if has_more {
            self.spawn_person_lazy_chunk(generation, 200);
        }
    }

    fn load_shelf(self: &Arc<Self>, slug: String, title: String, page: i32) {
        let epoch = self.shelf_gen.fetch_add(1, Ordering::AcqRel) + 1;
        if let Some(app) = self.ui.upgrade() {
            app.set_detail_loading(true);
            app.set_detail_error(SharedString::new());
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_shelf(&slug, page).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.shelf_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_detail_loading(false);
                match res {
                    Ok(sh) => {
                        ctrl_ui.state.write().shelf = Some(sh.clone());
                        ctrl_ui.apply_shelf_to_ui(&app, &sh, &title);
                    }
                    Err(err) => app.set_detail_error(SharedString::from(err.to_string())),
                }
            });
        });
    }

    fn apply_shelf_to_ui(self: &Arc<Self>, app: &AppWindow, sh: &ShelfPayload, fallback_title: &str) {
        let model = Rc::new(VecModel::default());
        let mut urls = Vec::new();
        for it in &sh.items {
            model.push(search_result_to_card(it));
            urls.push(api::poster_url(&it.poster_path, "w500"));
        }
        let heading = if sh.title.is_empty() {
            fallback_title.to_string()
        } else {
            sh.title.clone()
        };
        let page_label = if sh.total_pages > 1 {
            format!("{} / {}", sh.page.max(1), sh.total_pages)
        } else {
            format!("Page {}", sh.page.max(1))
        };
        app.set_shelf_detail(ShelfDetail {
            slug: SharedString::from(sh.slug.as_str()),
            title: SharedString::from(heading),
            page_text: SharedString::from(page_label),
            items: ModelRc::from(model.clone()),
        });
        app.set_shelf_has_prev(sh.page > 1);
        app.set_shelf_has_next(sh.page < sh.total_pages);
        for (i, url) in urls.into_iter().enumerate() {
            if !url.is_empty() {
                self.hydrate_image(ImageScope::Shelf, url, 480, {
                    let m = Rc::clone(&model);
                    move |img| {
                        if let Some(mut row) = m.row_data(i) {
                            row.image = img;
                            m.set_row_data(i, row);
                        }
                    }
                });
            }
        }
    }

    fn step_shelf_page(self: &Arc<Self>, delta: i32) {
        let cur = self.state.read().route.clone();
        if let Some(Route::Shelf { slug, title, page }) = cur {
            let next_p = (page + delta).max(1);
            self.navigate(Route::Shelf { slug, title, page: next_p });
        }
    }

    // -----------------------------------------------------------------------
    // Search & live debounced preview
    // -----------------------------------------------------------------------

    fn close_search_preview(&self) {
        self.preview_gen.fetch_add(1, Ordering::AcqRel);
        if let Some(app) = self.ui.upgrade() {
            app.set_search_preview_open(false);
            app.set_search_preview_loading(false);
        }
    }

    fn on_search_changed(self: &Arc<Self>, raw: String) {
        let q = raw.trim().to_string();
        if q.chars().count() < 2 {
            self.close_search_preview();
            return;
        }
        if let Some(Route::Search { query, .. }) = self.state.read().route.as_ref() {
            if query.eq_ignore_ascii_case(&q) {
                self.close_search_preview();
                return;
            }
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_search_preview_open(true);
            app.set_search_preview_loading(true);
        }
        let epoch = self.preview_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            tokio::time::sleep(Duration::from_millis(240)).await;
            if ctrl.preview_gen.load(Ordering::Acquire) != epoch {
                return;
            }
            let res = ctrl.api.search(&q, "", 1).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.preview_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_search_preview_loading(false);
                let model = Rc::new(VecModel::default());
                let mut urls = Vec::new();
                match res {
                    Ok(resp) => {
                        for r in resp.results.iter().take(6) {
                            model.push(search_result_to_preview(r));
                            let u = if r.media_type == "person" {
                                api::profile_url(&r.profile_path, "w185")
                            } else {
                                api::poster_url(&r.poster_path, "w92")
                            };
                            urls.push(u);
                        }
                    }
                    Err(err) => {
                        diag::warn("ui", "search preview failed", serde_json::json!({"query": q, "error": err.to_string()}));
                    }
                }
                app.set_search_preview_results(ModelRc::from(model.clone()));
                for (i, url) in urls.into_iter().enumerate() {
                    if !url.is_empty() {
                        ctrl_ui.hydrate_image(ImageScope::SearchPreview, url, 120, {
                            let m = Rc::clone(&model);
                            move |img| {
                                if let Some(mut row) = m.row_data(i) {
                                    row.image = img;
                                    m.set_row_data(i, row);
                                }
                            }
                        });
                    }
                }
            });
        });
    }

    fn open_search(self: &Arc<Self>, query: String, tab: String, page: i32) {
        let q = query.trim().to_string();
        if q.is_empty() {
            return;
        }
        self.close_search_preview();
        if let Some(app) = self.ui.upgrade() {
            app.set_search_text(SharedString::from(q.as_str()));
            app.set_search_query(SharedString::from(q.as_str()));
            app.set_search_tab(SharedString::from(tab.as_str()));
        }
        self.navigate(Route::Search { query: q, tab, page: page.max(1) });
    }

    fn load_search(self: &Arc<Self>, query: String, tab: String, page: i32) {
        let epoch = self.search_gen.fetch_add(1, Ordering::AcqRel) + 1;
        if let Some(app) = self.ui.upgrade() {
            app.set_search_loading(true);
            app.set_search_error(SharedString::new());
            app.set_search_query(SharedString::from(query.as_str()));
            app.set_search_tab(SharedString::from(tab.as_str()));
        }
        let media_type = match tab.as_str() {
            "films" | "movie" => "movie",
            "series" | "tv" => "tv",
            "actors" | "directors" | "artists" | "people" | "person" => "person",
            _ => "",
        }
        .to_string();
        let tab_filter = tab.clone();
        let query_key = query.clone();
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.search(&query, &media_type, page).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                if ctrl_ui.search_gen.load(Ordering::Acquire) != epoch {
                    return;
                }
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_search_loading(false);
                match res {
                    Ok(resp) => {
                        {
                            let mut st = ctrl_ui.state.write();
                            st.search_resp = Some(resp.clone());
                            st.search_resp_key = Some((query_key, tab_filter.clone(), page));
                        }
                        ctrl_ui.apply_search_to_ui(&app, &resp, &tab_filter);
                    }
                    Err(err) => app.set_search_error(SharedString::from(err.to_string())),
                }
            });
        });
    }

    fn apply_search_to_ui(self: &Arc<Self>, app: &AppWindow, resp: &MultiSearchResponse, tab_filter: &str) {
        let model = Rc::new(VecModel::default());
        let mut urls = Vec::new();
        for r in &resp.results {
            let dept = r.known_for_department.to_lowercase();
            let keep = match tab_filter {
                "films" | "movie" => r.media_type == "movie",
                "series" | "tv" => r.media_type == "tv",
                "actors" => r.media_type == "person" && dept.contains("act"),
                "directors" => r.media_type == "person" && dept.contains("direct"),
                "artists" | "people" | "person" => r.media_type == "person",
                _ => true,
            };
            if !keep {
                continue;
            }
            model.push(search_result_to_preview(r));
            let u = if r.media_type == "person" {
                api::profile_url(&r.profile_path, "w342")
            } else {
                api::poster_url(&r.poster_path, "w500")
            };
            urls.push(u);
        }
        app.set_search_results(ModelRc::from(model.clone()));
        let page_label = if resp.total_pages > 1 {
            format!("{} / {}", resp.page.max(1), resp.total_pages)
        } else {
            format!("Page {}", resp.page.max(1))
        };
        app.set_search_page_text(SharedString::from(page_label));
        app.set_search_has_prev(resp.page > 1);
        app.set_search_has_next(resp.page < resp.total_pages);
        for (i, url) in urls.into_iter().enumerate() {
            if !url.is_empty() {
                self.hydrate_image(ImageScope::Search, url, 480, {
                    let m = Rc::clone(&model);
                    move |img| {
                        if let Some(mut row) = m.row_data(i) {
                            row.image = img;
                            m.set_row_data(i, row);
                        }
                    }
                });
            }
        }
    }

    fn step_search_page(self: &Arc<Self>, delta: i32) {
        if let Some(Route::Search { query, tab, page }) = self.state.read().route.clone() {
            self.open_search(query, tab, (page + delta).max(1));
        }
    }

    // -----------------------------------------------------------------------
    // Directors directory
    // -----------------------------------------------------------------------

    fn load_directors(self: &Arc<Self>, era: &str, page: i32, append: bool) {
        let era_s = era.to_string();
        if let Some(app) = self.ui.upgrade() {
            app.set_directors_era(SharedString::from(era_s.as_str()));
            if append {
                app.set_directors_loading_more(true);
            } else {
                app.set_directors_loading(true);
            }
        }
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = ctrl.api.get_directors(&era_s, page).await;
            let ctrl_ui = Arc::clone(&ctrl);
            let _ = slint::invoke_from_event_loop(move || {
                let Some(app) = ctrl_ui.ui.upgrade() else { return };
                app.set_directors_loading(false);
                app.set_directors_loading_more(false);
                let Ok(list) = res else { return };
                let has_more = !list.is_empty();
                if append {
                    let (start, new_items, total_len, existing_model) = {
                        let mut st = ctrl_ui.state.write();
                        st.directors_era = era_s;
                        st.directors_page = page;
                        st.directors_has_more = has_more;
                        let mut seen: HashSet<i32> = st.directors.iter().map(|d| d.id).collect();
                        let start = st.directors.len();
                        for d in list {
                            if seen.insert(d.id) {
                                st.directors.push(d);
                            }
                        }
                        let new_items = st.directors[start..].to_vec();
                        let total_len = st.directors.len();
                        let existing_model = DIRECTORS_MODEL.with(|cell| cell.borrow().clone());
                        (start, new_items, total_len, existing_model)
                    };
                    let on_directors = matches!(ctrl_ui.state.read().route, Some(Route::Directors));
                    if !on_directors {
                        return;
                    }
                    app.set_directors_count(SharedString::from(total_len.to_string()));
                    app.set_directors_has_more(has_more);
                    if let Some(model) = existing_model.filter(|m| m.row_count() == start) {
                        for d in &new_items {
                            model.push(director_card_to_item(d));
                        }
                        for (offset, d) in new_items.iter().enumerate() {
                            let url = api::profile_url(&d.profile_path, "w342");
                            if !url.is_empty() {
                                ctrl_ui.hydrate_director_portrait(
                                    ImageScope::Directors,
                                    url,
                                    380,
                                    Rc::clone(&model),
                                    start + offset,
                                );
                            }
                        }
                    } else {
                        // Existing model missing/stale: rebuild once from full state.
                        let (all_dirs, era_cur) = {
                            let st = ctrl_ui.state.read();
                            (st.directors.clone(), st.directors_era.clone())
                        };
                        ctrl_ui.apply_directors_to_ui(&app, &all_dirs, &era_cur, has_more);
                    }
                } else {
                    let all_dirs = {
                        let mut st = ctrl_ui.state.write();
                        st.directors_era = era_s.clone();
                        st.directors_page = page;
                        st.directors_has_more = has_more;
                        st.directors = list;
                        st.directors.clone()
                    };
                    if matches!(ctrl_ui.state.read().route, Some(Route::Directors)) {
                        ctrl_ui.apply_directors_to_ui(&app, &all_dirs, &era_s, has_more);
                    }
                }
            });
        });
    }

    fn apply_directors_to_ui(
        self: &Arc<Self>,
        app: &AppWindow,
        all_dirs: &[DirectorCard],
        era: &str,
        has_more: bool,
    ) {
        let model = Rc::new(VecModel::default());
        for d in all_dirs {
            model.push(director_card_to_item(d));
        }
        DIRECTORS_MODEL.with(|cell| *cell.borrow_mut() = Some(Rc::clone(&model)));
        app.set_directors_era(SharedString::from(era));
        app.set_directors_count(SharedString::from(all_dirs.len().to_string()));
        app.set_directors_has_more(has_more);
        app.set_directors(ModelRc::from(model.clone()));
        for (i, d) in all_dirs.iter().enumerate() {
            let url = api::profile_url(&d.profile_path, "w342");
            if !url.is_empty() {
                self.hydrate_director_portrait(ImageScope::Directors, url, 380, Rc::clone(&model), i);
            }
        }
    }

    // -----------------------------------------------------------------------
    // Library
    // -----------------------------------------------------------------------

    fn refresh_library(self: &Arc<Self>) {
        if matches!(self.state.read().route, Some(Route::Player)) {
            return;
        }
        let Some(app) = self.ui.upgrade() else { return };
        let Some(eng) = self.streamer.read().clone() else {
            let (set_enabled, set_storage) = LIBRARY_UI.with(|cell| {
                let mut c = cell.borrow_mut();
                let set_enabled = c.cache_enabled;
                let set_storage = c.storage_summary != "RAM only";
                c.cache_enabled = false;
                c.storage_summary = "RAM only".to_string();
                (set_enabled, set_storage)
            });
            if set_enabled {
                app.set_library_cache_enabled(false);
            }
            if set_storage {
                app.set_library_storage_summary(SharedString::from("RAM only"));
            }
            return;
        };
        let sum = eng.cache_summary();
        let all_items = eng.list_cache();
        let seed_sum = eng.seed_summary();
        let active_dls = eng.active_downloads();

        let can_clear = !all_items.is_empty() || sum.used_bytes > 0;
        let storage_summary = if sum.enabled {
            format!(
                "{} / {}",
                format_bytes(sum.used_bytes),
                format_bytes(sum.cap_bytes)
            )
        } else {
            "RAM only".to_string()
        };
        let (set_enabled, set_can_clear, set_storage) = LIBRARY_UI.with(|cell| {
            let mut c = cell.borrow_mut();
            let set_enabled = c.cache_enabled != sum.enabled;
            let set_can_clear = c.can_clear != can_clear;
            let set_storage = c.storage_summary != storage_summary;
            c.cache_enabled = sum.enabled;
            c.can_clear = can_clear;
            c.storage_summary = storage_summary.clone();
            (set_enabled, set_can_clear, set_storage)
        });
        if set_enabled {
            app.set_library_cache_enabled(sum.enabled);
        }
        if set_can_clear {
            app.set_library_can_clear(can_clear);
        }
        if set_storage {
            app.set_library_storage_summary(SharedString::from(storage_summary));
        }

        let (seed_txt, seed_kind) = if seed_sum.paused_for_leech {
            ("Seeding paused".to_string(), "muted")
        } else if seed_sum.active_count > 0 {
            if seed_sum.upload_rate > 0.0 {
                (
                    format!("↑ {} · {} seeding", format_rate(seed_sum.upload_rate), seed_sum.active_count),
                    "gold",
                )
            } else {
                (format!("{} seeding", seed_sum.active_count), "secondary")
            }
        } else if seed_sum.total_uploaded > 0 {
            (format!("↑ {}", format_bytes(seed_sum.total_uploaded)), "muted")
        } else {
            (String::new(), "muted")
        };
        let (set_seed_txt, set_seed_kind) = LIBRARY_UI.with(|cell| {
            let mut c = cell.borrow_mut();
            let set_txt = c.seed_summary != seed_txt;
            let set_kind = c.seed_kind != seed_kind;
            c.seed_summary = seed_txt.clone();
            c.seed_kind = seed_kind.to_string();
            (set_txt, set_kind)
        });
        if set_seed_txt {
            app.set_library_seed_summary(SharedString::from(seed_txt));
        }
        if set_seed_kind {
            app.set_library_seed_kind(SharedString::from(seed_kind));
        }

        let dl_by_hash: HashMap<String, DownloadStatus> =
            active_dls.iter().map(|d| (d.info_hash.clone(), d.clone())).collect();

        let filter = self.state.read().library_filter.clone();
        let mut rows_meta: Vec<CacheMeta> = all_items
            .into_iter()
            .filter(|it| match filter.as_str() {
                "saved" | "downloaded" => it.pinned,
                "cached" => !it.pinned,
                "seeding" => {
                    let st = eng.seed_status(&it.info_hash);
                    matches!(st.state.as_str(), "seeding" | "paused_leech" | "queued")
                        || it.seed_forced
                        || (seed_sum.enabled
                            && it.complete()
                            && !it.seed_paused
                            && st.state != "ratio_reached")
                }
                _ => true,
            })
            .collect();

        if filter == "downloaded" {
            let existing: HashSet<String> = rows_meta.iter().map(|m| m.info_hash.clone()).collect();
            for dl in &active_dls {
                if !matches!(dl.state.as_str(), "metadata" | "downloading" | "queued" | "failed") {
                    continue;
                }
                if !existing.contains(&dl.info_hash) {
                    rows_meta.insert(
                        0,
                        CacheMeta {
                            info_hash: dl.info_hash.clone(),
                            title: dl.title.clone(),
                            kind: dl.kind.clone(),
                            media_id: dl.media_id,
                            poster_path: dl.poster_path.clone(),
                            quality: dl.quality.clone(),
                            file_length: dl.file_length,
                            bytes_completed: dl.downloaded_bytes,
                            pinned: true,
                            ..Default::default()
                        },
                    );
                }
            }
        }

        let mut new_rows: Vec<(LibraryItem, String)> = Vec::with_capacity(rows_meta.len());
        for it in &rows_meta {
            let live_dl = dl_by_hash.get(&it.info_hash);
            let seed_st = eng.seed_status(&it.info_hash);
            let complete = it.complete();
            let is_failed = live_dl.map(|d| d.state == "failed").unwrap_or(false);
            let is_dl = live_dl
                .map(|d| matches!(d.state.as_str(), "metadata" | "downloading" | "queued"))
                .unwrap_or(false);
            let pct = live_dl.map(|d| d.percent).unwrap_or_else(|| it.percent()).clamp(0.0, 100.0);
            let (status_text, status_kind) = if let Some(d) = live_dl {
                match d.state.as_str() {
                    "queued" => ("Queued".to_string(), "muted"),
                    "metadata" => ("Starting…".to_string(), "secondary"),
                    "failed" => ("Failed".to_string(), "red"),
                    "downloading" => {
                        let s = if d.download_rate > 0.0 {
                            format!("{:.0}% · {}", pct, format_rate(d.download_rate))
                        } else {
                            format!("{:.0}%", pct)
                        };
                        (s, "gold")
                    }
                    _ => ("Ready".to_string(), "primary"),
                }
            } else if complete {
                ("Ready".to_string(), "primary")
            } else {
                (format!("{:.0}%", pct), "muted")
            };

            let seed_active = matches!(seed_st.state.as_str(), "seeding" | "paused_leech" | "queued");
            let mut seed_parts: Vec<String> = Vec::new();
            match seed_st.state.as_str() {
                "seeding" if seed_st.upload_rate > 0.0 => {
                    seed_parts.push(format!("Seeding · ↑ {}", format_rate(seed_st.upload_rate)));
                }
                "seeding" => seed_parts.push("Seeding".to_string()),
                "paused_leech" => seed_parts.push("Paused".to_string()),
                "queued" => seed_parts.push("Queued".to_string()),
                "ratio_reached" => seed_parts.push("Ratio reached".to_string()),
                _ => {}
            }
            if seed_st.uploaded_bytes > 0 {
                seed_parts.push(format!("R {:.2}", seed_st.ratio));
            }
            let seed_text = seed_parts.join(" · ");

            let size_bytes = if it.disk_bytes > 0 { it.disk_bytes } else { it.bytes_completed };
            let can_resume_dl = !complete && !is_dl && it.pinned && !it.magnet_uri.trim().is_empty();

            let cached_img = LIBRARY_IMAGES.with(|map| map.borrow().get(&it.info_hash).cloned());

            new_rows.push((
                LibraryItem {
                    info_hash: SharedString::from(it.info_hash.as_str()),
                    title: SharedString::from(display_cache_title(it)),
                    quality: SharedString::from(it.quality.to_uppercase()),
                    size_text: SharedString::from(if size_bytes > 0 {
                        format_bytes(size_bytes)
                    } else {
                        String::new()
                    }),
                    status_text: SharedString::from(status_text),
                    status_kind: SharedString::from(status_kind),
                    progress: (pct / 100.0) as f32,
                    pinned: it.pinned,
                    complete,
                    resume_text: SharedString::from(if it.resume_seconds > 5.0 { "Resume" } else { "Play" }),
                    can_resume_download: can_resume_dl,
                    is_downloading: is_dl,
                    is_failed,
                    seed_active,
                    seed_text: SharedString::from(seed_text),
                    image: cached_img.unwrap_or_default(),
                },
                api::poster_url(&it.poster_path, "w185"),
            ));
        }

        // Reuse the existing VecModel in-place when the ordered info_hash list is
        // unchanged so the 1s background tick never tears down rows or flickers posters.
        let (model, to_hydrate) = LIBRARY_MODEL.with(|cell| {
            let existing = cell.borrow().clone();
            let same_order = existing.as_ref().is_some_and(|m| {
                m.row_count() == new_rows.len()
                    && new_rows.iter().enumerate().all(|(i, (item, _))| {
                        m.row_data(i)
                            .is_some_and(|cur| cur.info_hash == item.info_hash)
                    })
            });

            if same_order {
                let m = existing.unwrap();
                let mut missing = Vec::new();
                for (i, (mut item, url)) in new_rows.into_iter().enumerate() {
                    if let Some(cur) = m.row_data(i) {
                        if item.image.size().width == 0 && cur.image.size().width > 0 {
                            item.image = cur.image.clone();
                        }
                        if !library_item_meta_eq(&cur, &item) {
                            m.set_row_data(i, item.clone());
                        }
                        if item.image.size().width == 0 && !url.is_empty() {
                            missing.push((i, item.info_hash.to_string(), url));
                        }
                    }
                }
                (m, missing)
            } else {
                let m = Rc::new(VecModel::default());
                let mut missing = Vec::new();
                for (i, (item, url)) in new_rows.into_iter().enumerate() {
                    if item.image.size().width == 0 && !url.is_empty() {
                        missing.push((i, item.info_hash.to_string(), url));
                    }
                    m.push(item);
                }
                *cell.borrow_mut() = Some(Rc::clone(&m));
                app.set_library_items(ModelRc::from(m.clone()));
                (m, missing)
            }
        });

        // Evict cached images for items that no longer exist in the library at all.
        let live_hashes: HashSet<String> = rows_meta.iter().map(|r| r.info_hash.clone()).collect();
        if filter == "all" {
            LIBRARY_IMAGES.with(|map| map.borrow_mut().retain(|k, _| live_hashes.contains(k)));
        }

        for (i, info_hash, url) in to_hydrate {
            self.hydrate_image(ImageScope::Library, url, 160, {
                let m = Rc::clone(&model);
                move |img| {
                    LIBRARY_IMAGES.with(|map| {
                        map.borrow_mut().insert(info_hash.clone(), img.clone());
                    });
                    if let Some(mut row) = m.row_data(i) {
                        if row.info_hash.as_str() == info_hash {
                            row.image = img;
                            m.set_row_data(i, row);
                        }
                    }
                }
            });
        }
    }

    fn clear_unpinned_cache(self: &Arc<Self>) {
        let eng = self.streamer.read().clone();
        let ctrl = Arc::clone(self);
        if let Some(eng) = eng {
            self.rt.spawn(async move {
                let _ = eng.clear_unpinned().await;
                let _ = slint::invoke_from_event_loop(move || {
                    ctrl.refresh_library();
                    ctrl.refresh_continue_watching();
                    if let Some(app) = ctrl.ui.upgrade() {
                        ctrl.sync_settings_to_ui(&app);
                    }
                });
            });
        }
    }

    // -----------------------------------------------------------------------
    // Settings
    // -----------------------------------------------------------------------

    fn sync_settings_to_ui(&self, app: &AppWindow) {
        let cfg = self.cfg.read().clone();
        app.set_settings_url(SharedString::from(cfg.base_url.as_str()));
        app.set_settings_cache_gb(cfg.cache_max_gb);
        app.set_settings_cache_enabled(cfg.cache_max_gb > 0);
        app.set_settings_cache_ram_original(cfg.cache_max_gb == 0);
        app.set_settings_prefetch_next(cfg.prefetch_next_episode);
        app.set_settings_hardware_decode(cfg.hardware_decode);
        app.set_settings_hardware_decode_original(cfg.hardware_decode);
        app.set_settings_seed_enabled(cfg.seed_enabled);
        app.set_settings_upload_kbps(cfg.max_upload_kbps);
        app.set_settings_seed_ratio(cfg.max_seed_ratio as f32);
        app.set_settings_max_seeds(cfg.max_active_seeds.max(1));
        if let Some(eng) = self.streamer.read().as_ref() {
            let sum = eng.cache_summary();
            if sum.enabled {
                app.set_settings_usage_text(SharedString::from(format!(
                    "{} / {}",
                    format_bytes(sum.used_bytes),
                    format_bytes(sum.cap_bytes)
                )));
            } else {
                app.set_settings_usage_text(SharedString::from("RAM only"));
            }
        }
    }

    fn open_settings(&self) {
        self.close_search_preview();
        if let Some(app) = self.ui.upgrade() {
            self.sync_settings_to_ui(&app);
            app.set_settings_status(SharedString::new());
            app.set_settings_status_kind(SharedString::new());
            app.set_settings_open(true);
        }
    }

    fn save_settings(self: &Arc<Self>) {
        let Some(app) = self.ui.upgrade() else { return };
        let url_str = app.get_settings_url().trim().trim_end_matches('/').to_string();
        if url_str.is_empty() {
            app.set_settings_status(SharedString::from("Enter a valid server URL."));
            app.set_settings_status_kind(SharedString::from("red"));
            return;
        }

        let prev_cfg = self.cfg.read().clone();
        let prev_url = prev_cfg.base_url.clone();
        let prev_ram_only = prev_cfg.cache_max_gb == 0;

        let mut cfg = prev_cfg;
        cfg.base_url = url_str.clone();
        cfg.cache_max_gb = app.get_settings_cache_gb().max(0);
        cfg.prefetch_next_episode = app.get_settings_prefetch_next();
        cfg.hardware_decode = app.get_settings_hardware_decode();
        cfg.seed_enabled = app.get_settings_seed_enabled();
        cfg.max_upload_kbps = app.get_settings_upload_kbps().max(0);
        cfg.max_seed_ratio = app.get_settings_seed_ratio() as f64;
        cfg.max_active_seeds = app.get_settings_max_seeds().max(1);

        if let Err(err) = config::save_config(&cfg) {
            app.set_settings_status(SharedString::from(format!("Save failed: {err}")));
            app.set_settings_status_kind(SharedString::from("red"));
            return;
        }
        *self.cfg.write() = cfg.clone();
        self.api.set_base_url(cfg.base_url.clone());
        if let Some(ref mpv) = self.mpv {
            mpv.set_hwdec(cfg.hardware_decode);
        }
        let prefetch_enabled = cfg.prefetch_next_episode;
        if let Some(eng) = self.streamer.read().clone() {
            let cap = (cfg.cache_max_gb as u64) * 1024 * 1024 * 1024;
            let seed_cfg = SeedConfig {
                enabled: cfg.seed_enabled,
                max_upload_kbps: cfg.max_upload_kbps,
                max_seed_ratio: cfg.max_seed_ratio,
                max_active_seeds: cfg.max_active_seeds,
            };
            self.rt.spawn(async move {
                eng.set_cache_cap_bytes(cap);
                eng.set_seed_config(seed_cfg);
                if !prefetch_enabled {
                    eng.clear_prefetch().await;
                }
            });
        }
        if !prefetch_enabled {
            self.state.write().prefetched_ep = None;
        }
        if prev_url != cfg.base_url {
            self.load_home();
        }
        self.refresh_library();

        let cache_mode_changed = prev_ram_only != (cfg.cache_max_gb == 0);
        if cache_mode_changed {
            app.set_settings_status(SharedString::from("Saved · Restart to apply cache mode"));
            app.set_settings_status_kind(SharedString::from("gold"));
        } else {
            app.set_settings_status(SharedString::new());
            app.set_settings_status_kind(SharedString::new());
            app.set_settings_open(false);
        }
    }

    // -----------------------------------------------------------------------
    // Playback & streaming
    // -----------------------------------------------------------------------

    fn play_movie(
        self: &Arc<Self>,
        id: i32,
        title: String,
        poster_path: String,
        prefetched: Option<Vec<MagnetResult>>,
    ) {
        self.prepare_player_state("movie", id, 0, 0, title, poster_path, false);
        self.navigate(Route::Player);
        self.load_subtitles("movie", id, 0, 0);

        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let mags = match prefetched {
                Some(m) if !m.is_empty() => Ok(m),
                _ => ctrl.api.get_movie_magnets(id, false).await,
            };
            match mags {
                Ok(mags) if !mags.is_empty() => ctrl.start_from_magnets(epoch, mags).await,
                Ok(_) => ctrl.set_player_error(epoch, "No sources found for this title."),
                Err(err) => ctrl.set_player_error(epoch, &err.to_string()),
            }
        });
    }

    fn play_selected_season(self: &Arc<Self>) {
        let (tv, season, sd) = {
            let st = self.state.read();
            (st.tv.clone(), st.selected_season.max(1), st.season.clone())
        };
        let (Some(tv), Some(sd)) = (tv, sd) else { return };
        let start_ep = sd
            .episodes
            .iter()
            .find(|e| !self.watched.is_episode_watched(tv.id, season, e.episode_number))
            .or_else(|| sd.episodes.first())
            .map(|e| e.episode_number)
            .unwrap_or(1);
        let ep_name = sd
            .episodes
            .iter()
            .find(|e| e.episode_number == start_ep)
            .map(|e| e.name.clone())
            .unwrap_or_default();
        let title = if ep_name.is_empty() {
            format!("{} · S{:02}E{:02}", tv.name, season, start_ep)
        } else {
            format!("{} · S{:02}E{:02} — {}", tv.name, season, start_ep, ep_name)
        };
        self.state.write().player_episodes = sd.episodes.clone();
        self.prepare_player_state("episode", tv.id, season, start_ep, title, tv.poster_path, true);
        self.navigate(Route::Player);
        self.load_subtitles("episode", tv.id, season, start_ep);
        self.sync_player_episodes_ui();

        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let pack = ctrl.api.get_season_pack_magnets(tv.id, season, false).await;
            let mags = match pack {
                Ok(m) if !m.is_empty() => Ok(m),
                _ => ctrl.api.get_episode_magnets(tv.id, season, start_ep, false).await,
            };
            match mags {
                Ok(m) if !m.is_empty() => ctrl.start_from_magnets(epoch, m).await,
                Ok(_) => ctrl.set_player_error(epoch, "No sources found for this season."),
                Err(err) => ctrl.set_player_error(epoch, &err.to_string()),
            }
        });
    }

    fn play_tv_episode(self: &Arc<Self>, season: i32, ep: i32) {
        let (tv, sd) = {
            let st = self.state.read();
            (st.tv.clone(), st.season.clone())
        };
        let Some(tv) = tv else { return };
        let ep_name = sd
            .as_ref()
            .and_then(|s| s.episodes.iter().find(|e| e.episode_number == ep))
            .map(|e| e.name.clone())
            .unwrap_or_default();
        let title = if ep_name.is_empty() {
            format!("{} · S{:02}E{:02}", tv.name, season, ep)
        } else {
            format!("{} · S{:02}E{:02} — {}", tv.name, season, ep, ep_name)
        };
        if let Some(s) = sd {
            self.state.write().player_episodes = s.episodes;
        }
        self.prepare_player_state("episode", tv.id, season, ep, title, tv.poster_path, false);
        self.navigate(Route::Player);
        self.load_subtitles("episode", tv.id, season, ep);
        self.sync_player_episodes_ui();

        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            match ctrl.api.get_episode_magnets(tv.id, season, ep, false).await {
                Ok(m) if !m.is_empty() => ctrl.start_from_magnets(epoch, m).await,
                Ok(_) => ctrl.set_player_error(epoch, "No sources found for this episode."),
                Err(err) => ctrl.set_player_error(epoch, &err.to_string()),
            }
        });
    }

    fn play_cached_item(self: &Arc<Self>, item: CacheMeta) {
        let kind = item_kind(&item);
        let title = display_cache_title(&item);
        self.prepare_player_state(
            &kind,
            item.media_id as i32,
            item.season,
            item.episode,
            title,
            item.poster_path.clone(),
            false,
        );
        {
            let mut st = self.state.write();
            st.active_quality = item.quality.clone();
            st.player_info_hash = item.info_hash.clone();
        }
        self.navigate(Route::Player);
        if item.media_id > 0 {
            self.load_subtitles(&kind, item.media_id as i32, item.season, item.episode);
            if kind == "episode" && self.state.read().player_episodes.is_empty() {
                let tv_id = item.media_id as i32;
                let season_num = item.season;
                let ctrl_ep = Arc::clone(self);
                self.rt.spawn(async move {
                    if let Ok(sd) = ctrl_ep.api.get_season(tv_id, season_num).await {
                        {
                            let mut st = ctrl_ep.state.write();
                            if st.player_media_id == tv_id && st.player_season == season_num {
                                st.player_episodes = sd.episodes;
                            }
                        }
                        ctrl_ep.sync_player_episodes_ui();
                    }
                });
            }
        }
        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        let ih = item.info_hash.clone();
        let start_sec = item.resume_seconds;
        let quality = item.quality.clone();
        let media_id = item.media_id as i32;
        let season = item.season;
        let episode = item.episode;
        let ih_local = ih.clone();
        self.rt.spawn(async move {
            let Some(eng) = ctrl.streamer.read().clone() else {
                ctrl.set_player_error(epoch, "Streamer engine unavailable.");
                return;
            };
            match eng.start_local_file(&ih_local).await {
                Ok(target) => {
                    if ctrl.stream_gen.load(Ordering::Acquire) != epoch {
                        return;
                    }
                    ctrl.open_mpv_url(epoch, target.url, start_sec);
                }
                Err(err) => ctrl.set_player_error(epoch, &err.to_string()),
            }
        });
        if media_id > 0 {
            let ctrl_src = Arc::clone(self);
            self.rt.spawn(async move {
                ctrl_src
                    .load_sources_for_cached_item(epoch, kind, media_id, season, episode, ih, quality)
                    .await;
            });
        }
    }

    async fn load_sources_for_cached_item(
        self: &Arc<Self>,
        epoch: u64,
        kind: String,
        media_id: i32,
        season: i32,
        episode: i32,
        info_hash: String,
        cached_quality: String,
    ) {
        let mags_res = if kind == "episode" {
            self.api.get_episode_magnets(media_id, season, episode, false).await
        } else {
            self.api.get_movie_magnets(media_id, false).await
        };
        let Ok(mags) = mags_res else { return };
        if mags.is_empty() || self.stream_gen.load(Ordering::Acquire) != epoch {
            return;
        }
        let mut plan = sources::build_source_plan(&mags);
        let want_ih = info_hash.trim().to_ascii_lowercase();
        let mut matched_q = String::new();
        let mut matched_cand = None;
        if !want_ih.is_empty() {
            for q in plan.available_qualities() {
                for cand in plan.candidates_for_quality(&q) {
                    let ih = cand.magnet.info_hash.trim().to_ascii_lowercase();
                    let mag = cand.magnet.magnet_uri.to_ascii_lowercase();
                    let lnk = cand.magnet.link.to_ascii_lowercase();
                    if ih == want_ih || mag.contains(&want_ih) || lnk.contains(&want_ih) {
                        plan.mark_working(&cand);
                        matched_q = q;
                        matched_cand = Some(cand);
                        break;
                    }
                }
                if matched_cand.is_some() {
                    break;
                }
            }
        }
        let active_q = if !matched_q.is_empty() {
            matched_q
        } else if !cached_quality.is_empty()
            && plan.available_qualities().iter().any(|q| q == &cached_quality)
        {
            cached_quality
        } else {
            plan.default_quality()
        };
        let counts: serde_json::Map<String, serde_json::Value> = plan
            .available_qualities()
            .into_iter()
            .map(|q| {
                let n = plan.candidates_for_quality(&q).len();
                (q, serde_json::json!(n))
            })
            .collect();
        diag::info(
            "sources",
            "loaded sources for cached item",
            serde_json::json!({
                "raw": mags.len(),
                "active_quality": active_q,
                "matched": matched_cand.is_some(),
                "counts": counts,
            }),
        );
        {
            let mut st = self.state.write();
            if self.stream_gen.load(Ordering::Acquire) != epoch {
                return;
            }
            st.sources = Some(plan);
            st.active_quality = active_q;
            if let Some(c) = matched_cand {
                st.active_cand = Some(c);
            }
        }
        self.sync_sources_ui();
    }

    fn prepare_player_state(
        &self,
        kind: &str,
        media_id: i32,
        season: i32,
        episode: i32,
        title: String,
        poster_path: String,
        batch: bool,
    ) {
        self.stop_playback_keep_progress();
        self.sub_gen.fetch_add(1, Ordering::AcqRel);
        let key = title_progress_key(kind, media_id, season, episode);
        let saved_title = self.player_state.title_state(&key);
        let (speed, volume, muted, stats_visible, sub_offset, sub_size, sub_bottom, custom_name, custom_active) = {
            let mut st = self.state.write();
            st.player_key = key;
            st.player_kind = kind.to_string();
            st.player_media_id = media_id;
            st.player_season = season;
            st.player_episode = episode;
            st.player_title = title.clone();
            st.player_poster_path = poster_path;
            st.player_info_hash.clear();
            st.player_batch_mode = batch;
            st.player_batch_episodes.clear();
            st.sources = None;
            st.active_cand = None;
            st.subtitles.clear();
            st.sub_offset = saved_title.as_ref().map(|t| t.sub_offset).unwrap_or(0.0);
            st.sub_applied_file_gen = 0;

            let restored_custom = if st.sub_enabled {
                saved_title.as_ref().and_then(|t| {
                    if !t.custom_sub_path.is_empty() && std::path::Path::new(&t.custom_sub_path).is_file() {
                        let name = if !t.custom_sub_name.is_empty() {
                            t.custom_sub_name.clone()
                        } else {
                            std::path::Path::new(&t.custom_sub_path)
                                .file_name()
                                .map(|n| n.to_string_lossy().to_string())
                                .unwrap_or_else(|| "Custom subtitle".to_string())
                        };
                        Some((t.custom_sub_path.clone(), name))
                    } else {
                        None
                    }
                })
            } else {
                None
            };

            if let Some((path, name)) = restored_custom {
                st.custom_sub_path = path;
                st.custom_sub_name = name;
                st.active_sub_idx = -2;
            } else {
                st.custom_sub_path.clear();
                st.custom_sub_name.clear();
                st.active_sub_idx = -1;
            }

            st.last_resume_saved = 0.0;
            st.notice_until = None;
            st.buffering_since = Some(Instant::now());
            st.last_batch_sync = None;
            st.prefetched_ep = None;
            st.episode_marked_watched = false;
            (
                st.speed,
                st.volume,
                st.muted,
                st.stats_visible,
                st.sub_offset,
                st.sub_size,
                st.sub_bottom,
                st.custom_sub_name.clone(),
                st.active_sub_idx == -2,
            )
        };
        if let Some(ref p) = self.mpv {
            p.set_speed(speed);
            p.set_volume((volume * 100.0).clamp(0.0, 100.0));
            p.set_muted(muted);
            p.set_sub_delay(sub_offset);
            p.set_sub_scale(sub_size_to_mpv_scale(sub_size));
            p.set_sub_pos(sub_bottom_to_mpv_pos(sub_bottom));
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_player_title(SharedString::from(title));
            app.set_player_error(SharedString::new());
            app.set_player_buffering(true);
            app.set_player_buffering_slow(false);
            app.set_player_buffering_status(SharedString::from("Finding source…"));
            app.set_player_buffering_meta(SharedString::new());
            app.set_player_buffering_progress(0.0);
            app.set_player_notice_text(SharedString::new());
            app.set_player_playing(false);
            app.set_player_position(0.0);
            app.set_player_duration(0.0);
            app.set_player_timecode(SharedString::from("00:00"));
            app.set_player_speed(speed as f32);
            app.set_player_speed_label(SharedString::from(format_rate_label(speed)));
            app.set_player_volume(volume as f32);
            app.set_player_muted(muted);
            app.set_player_stats_visible(stats_visible);
            app.set_player_subtitle_offset(sub_offset as f32);
            app.set_player_subtitle_size(sub_size);
            app.set_player_subtitle_bottom(sub_bottom);
            app.set_player_is_episode(kind == "episode");
            app.set_player_is_batch(batch);
            app.set_player_season_label(SharedString::from(if season == 0 {
                "Specials".to_string()
            } else {
                format!("Season {}", season)
            }));
            app.set_player_subtitle_off(!custom_active);
            app.set_player_subtitle_loading(false);
            app.set_player_custom_subtitle_name(SharedString::from(custom_name));
            app.set_player_custom_subtitle_active(custom_active);
            app.set_player_cc_label(SharedString::from(if custom_active { "CC · FILE" } else { "CC" }));
            app.set_player_server_label(SharedString::new());
            app.set_player_servers(ModelRc::new(VecModel::default()));
            app.set_player_quality_label(SharedString::new());
            app.set_player_qualities(ModelRc::new(VecModel::default()));
            app.set_player_has_next_server(false);
        }
        self.player_ui.write().reset(true);
    }

    async fn start_from_magnets(self: &Arc<Self>, epoch: u64, mags: Vec<MagnetResult>) {
        let plan = sources::build_source_plan(&mags);
        let pref_q = self.state.read().preferred_quality.clone();
        let default_q = if !pref_q.is_empty()
            && plan.available_qualities().iter().any(|q| q == &pref_q)
        {
            pref_q
        } else {
            plan.default_quality()
        };
        if default_q.is_empty() {
            self.set_player_error(epoch, "No playable sources found.");
            return;
        }
        let counts: serde_json::Map<String, serde_json::Value> = plan
            .available_qualities()
            .into_iter()
            .map(|q| {
                let n = plan.candidates_for_quality(&q).len();
                (q, serde_json::json!(n))
            })
            .collect();
        diag::info(
            "sources",
            "built source plan",
            serde_json::json!({
                "raw": mags.len(),
                "default_quality": default_q,
                "counts": counts,
            }),
        );
        let queue = plan.queue(&default_q, true);
        {
            let mut st = self.state.write();
            st.sources = Some(plan);
            st.active_quality = default_q;
        }
        self.sync_sources_ui();
        self.try_candidate_queue(epoch, queue).await;
    }

    async fn try_candidate_queue(self: &Arc<Self>, epoch: u64, queue: Vec<SourceCandidate>) {
        let Some(eng) = self.streamer.read().clone() else {
            self.set_player_error(epoch, "Streamer engine unavailable.");
            return;
        };
        let total = queue.len();
        for (i, cand) in queue.into_iter().enumerate() {
            if self.stream_gen.load(Ordering::Acquire) != epoch {
                return;
            }
            {
                let mut st = self.state.write();
                st.active_quality = cand.quality.clone();
                st.active_cand = Some(cand.clone());
            }
            let status = format!("Connecting · {}/{}", i + 1, total);
            let q = cand.quality.clone();
            let ui_weak = self.ui.clone();
            let _ = slint::invoke_from_event_loop(move || {
                if let Some(app) = ui_weak.upgrade() {
                    app.set_player_buffering(true);
                    app.set_player_buffering_status(SharedString::from(status));
                    app.set_player_quality_label(SharedString::from(q));
                }
            });
            self.sync_sources_ui();

            let raw = if !cand.magnet.magnet_uri.trim().is_empty() {
                cand.magnet.magnet_uri.clone()
            } else {
                cand.magnet.link.clone()
            };
            let uri = if raw.to_lowercase().starts_with("magnet:?") {
                raw
            } else {
                match self.api.resolve_magnet(&raw).await {
                    Ok(u) => u,
                    Err(_) => {
                        if let Some(plan) = self.state.write().sources.as_mut() {
                            plan.mark_failed(&cand);
                        }
                        continue;
                    }
                }
            };

            let (meta, resume_sec) = {
                let st = self.state.read();
                let r = st.title_progress.get(&st.player_key).copied().unwrap_or(0.0);
                (
                    CacheMeta {
                        title: st.player_title.clone(),
                        kind: st.player_kind.clone(),
                        media_id: st.player_media_id as i64,
                        season: st.player_season,
                        episode: st.player_episode,
                        poster_path: st.player_poster_path.clone(),
                        quality: cand.quality.clone(),
                        ..Default::default()
                    },
                    r,
                )
            };

            match tokio::time::timeout(Duration::from_secs(28), eng.start_magnet_with_meta(&uri, meta)).await {
                Ok(Ok(target)) => {
                    if self.stream_gen.load(Ordering::Acquire) != epoch {
                        return;
                    }
                    {
                        let mut st = self.state.write();
                        st.player_info_hash = target.info_hash.clone();
                        if target.is_batch {
                            st.player_batch_mode = true;
                            st.player_batch_episodes = eng.batch_episodes(st.player_season);
                        }
                        if let Some(plan) = st.sources.as_mut() {
                            plan.mark_working(&cand);
                        }
                    }
                    self.sync_sources_ui();
                    self.sync_player_episodes_ui();
                    self.open_mpv_url(epoch, target.url, resume_sec);
                    return;
                }
                _ => {
                    if let Some(plan) = self.state.write().sources.as_mut() {
                        plan.mark_failed(&cand);
                    }
                }
            }
        }
        self.set_player_error(epoch, "Cannot play this title.");
    }

    fn open_mpv_url(&self, epoch: u64, url: String, start_sec: f64) {
        if self.stream_gen.load(Ordering::Acquire) != epoch {
            return;
        }
        if let Some(ref player) = self.mpv {
            self.state.write().sub_applied_file_gen = 0;
            if let Err(err) = player.load_url(&url, start_sec) {
                self.set_player_error(epoch, &err.to_string());
            } else {
                let (speed, volume, muted, sub_offset, sub_size, sub_bottom) = {
                    let st = self.state.read();
                    (st.speed, st.volume, st.muted, st.sub_offset, st.sub_size, st.sub_bottom)
                };
                player.set_speed(speed);
                player.set_volume((volume * 100.0).clamp(0.0, 100.0));
                player.set_muted(muted);
                player.set_sub_delay(sub_offset);
                player.set_sub_scale(sub_size_to_mpv_scale(sub_size));
                player.set_sub_pos(sub_bottom_to_mpv_pos(sub_bottom));
            }
        } else {
            self.set_player_error(epoch, "libmpv player is unavailable.");
        }
    }

    fn set_player_error(&self, epoch: u64, msg: &str) {
        if self.stream_gen.load(Ordering::Acquire) != epoch {
            return;
        }
        diag::error("player", "playback error", serde_json::json!({"message": msg}));
        let m = msg.to_string();
        let has_next = {
            let st = self.state.read();
            st.sources
                .as_ref()
                .map(|p| {
                    let cur = st.active_cand.as_ref().map(|c| c.key.as_str()).unwrap_or("");
                    p.next_candidate(&st.active_quality, cur).is_some()
                })
                .unwrap_or(false)
        };
        let ui_weak = self.ui.clone();
        let _ = slint::invoke_from_event_loop(move || {
            if let Some(app) = ui_weak.upgrade() {
                app.set_player_buffering(false);
                app.set_player_error(SharedString::from(m));
                app.set_player_has_next_server(has_next);
            }
        });
    }

    fn stop_playback_keep_progress(&self) {
        self.stream_gen.fetch_add(1, Ordering::AcqRel);
        clear_pending_images_for_scope(ImageScope::Player);
        let pos = self.mpv.as_ref().map(|p| p.poll_state().position_sec).unwrap_or(0.0);
        let (key, ih) = {
            let mut st = self.state.write();
            if pos > 0.0 && !st.player_key.is_empty() {
                let k = st.player_key.clone();
                st.title_progress.insert(k, pos);
            }
            st.sub_applied_file_gen = 0;
            (st.player_key.clone(), st.player_info_hash.clone())
        };
        if pos > 5.0 && !key.is_empty() {
            self.player_state.update_title(&key, |ts| {
                ts.resume_seconds = pos;
            });
        }
        if let Some(ref p) = self.mpv {
            p.clear_subtitles();
            p.stop();
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_player_frame(Image::default());
            app.set_player_episodes(ModelRc::new(VecModel::default()));
            app.set_player_error(SharedString::new());
            app.set_player_buffering(false);
        }
        if let Some(eng) = self.streamer.read().clone() {
            if pos > 0.0 && !ih.is_empty() {
                eng.save_resume(&ih, pos);
            }
            self.rt.spawn(async move {
                eng.stop_active().await;
                let _ = tokio::task::spawn_blocking(trim_process_memory).await;
            });
        }
        self.player_ui.write().reset(false);
    }

    fn switch_quality(self: &Arc<Self>, quality: String) {
        let queue = {
            let mut st = self.state.write();
            st.preferred_quality = quality.clone();
            st.sources.as_ref().map(|p| p.queue(&quality, false)).unwrap_or_default()
        };
        self.player_state.update(|ps| {
            ps.preferred_quality = quality.clone();
        });
        if queue.is_empty() {
            return;
        }
        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            ctrl.try_candidate_queue(epoch, queue).await;
        });
    }

    fn switch_server_by_index(self: &Arc<Self>, index: usize) {
        let queue = {
            let mut st = self.state.write();
            let q = st.active_quality.clone();
            let Some(plan) = st.sources.as_mut() else { return };
            let target_key = {
                let cands = plan.candidates_for_quality(&q);
                match cands.get(index) {
                    Some(target) => target.key.clone(),
                    None => return,
                }
            };
            plan.queue_from_candidate(&q, &target_key)
        };
        if queue.is_empty() {
            return;
        }
        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            ctrl.try_candidate_queue(epoch, queue).await;
        });
    }

    fn switch_next_server(self: &Arc<Self>) {
        let queue = {
            let mut st = self.state.write();
            let q = st.active_quality.clone();
            let cur = st.active_cand.as_ref().map(|c| c.key.clone()).unwrap_or_default();
            let Some(plan) = st.sources.as_mut() else { return };
            let Some(next) = plan.next_candidate(&q, &cur) else { return };
            plan.queue_from_candidate(&q, &next.key)
        };
        let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            ctrl.try_candidate_queue(epoch, queue).await;
        });
    }

    fn retry_current_stream(self: &Arc<Self>) {
        let cand = self.state.read().active_cand.clone();
        if let Some(c) = cand {
            let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
            let ctrl = Arc::clone(self);
            self.rt.spawn(async move {
                ctrl.try_candidate_queue(epoch, vec![c]).await;
            });
        }
    }

    fn select_player_episode(self: &Arc<Self>, season: i32, ep: i32) {
        let batch_file = {
            let st = self.state.read();
            st.player_batch_episodes
                .iter()
                .find(|b| b.episode == ep)
                .map(|b| b.file_index)
        };
        if let Some(file_idx) = batch_file {
            if let Some(eng) = self.streamer.read().clone() {
                // Save outgoing episode resume before switching (use cached position; avoid blocking mpv on the UI thread)
                let out_pos = self.player_ui.read().position as f64;
                let (out_key, out_ih, media_id, new_title) = {
                    let mut st = self.state.write();
                    if out_pos > 5.0 && !st.player_key.is_empty() {
                        let k = st.player_key.clone();
                        st.title_progress.insert(k, out_pos);
                    }
                    let show_name = st
                        .tv
                        .as_ref()
                        .map(|t| t.name.clone())
                        .unwrap_or_else(|| {
                            st.player_title
                                .split(" · ")
                                .next()
                                .unwrap_or(&st.player_title)
                                .to_string()
                        });
                    let ep_name = st
                        .player_episodes
                        .iter()
                        .find(|e| e.episode_number == ep)
                        .map(|e| e.name.clone())
                        .unwrap_or_default();
                    let title = if ep_name.is_empty() {
                        format!("{show_name} · S{season:02}E{ep:02}")
                    } else {
                        format!("{show_name} · S{season:02}E{ep:02} · {ep_name}")
                    };
                    (st.player_key.clone(), st.player_info_hash.clone(), st.player_media_id, title)
                };
                if out_pos > 5.0 && !out_key.is_empty() {
                    self.player_state.update_title(&out_key, |ts| {
                        ts.resume_seconds = out_pos;
                    });
                }
                if out_pos > 5.0 && !out_ih.is_empty() {
                    eng.save_resume(&out_ih, out_pos);
                }

                let epoch = self.stream_gen.fetch_add(1, Ordering::AcqRel) + 1;
                self.sub_gen.fetch_add(1, Ordering::AcqRel);
                let ctrl = Arc::clone(self);
                self.rt.spawn(async move {
                    match eng.switch_batch_file(file_idx).await {
                        Ok(target) => {
                            let new_key = title_progress_key("episode", media_id, season, ep);
                            let saved_title = ctrl.player_state.title_state(&new_key);
                            let (resume_sec, sub_offset, custom_name, custom_active) = {
                                let mut st = ctrl.state.write();
                                st.player_season = season;
                                st.player_episode = ep;
                                st.player_title = new_title.clone();
                                st.player_key = new_key;
                                st.last_resume_saved = 0.0;
                                st.prefetched_ep = None;
                                st.buffering_since = Some(Instant::now());
                                st.episode_marked_watched = false;
                                st.subtitles.clear();
                                st.sub_offset = saved_title.as_ref().map(|t| t.sub_offset).unwrap_or(0.0);
                                st.sub_applied_file_gen = 0;
                                let restored_custom = if st.sub_enabled {
                                    saved_title.as_ref().and_then(|t| {
                                        if !t.custom_sub_path.is_empty()
                                            && std::path::Path::new(&t.custom_sub_path).is_file()
                                        {
                                            let name = if !t.custom_sub_name.is_empty() {
                                                t.custom_sub_name.clone()
                                            } else {
                                                std::path::Path::new(&t.custom_sub_path)
                                                    .file_name()
                                                    .map(|n| n.to_string_lossy().to_string())
                                                    .unwrap_or_else(|| "Custom subtitle".to_string())
                                            };
                                            Some((t.custom_sub_path.clone(), name))
                                        } else {
                                            None
                                        }
                                    })
                                } else {
                                    None
                                };
                                if let Some((path, name)) = restored_custom {
                                    st.custom_sub_path = path;
                                    st.custom_sub_name = name;
                                    st.active_sub_idx = -2;
                                } else {
                                    st.active_sub_idx = -1;
                                    st.custom_sub_path.clear();
                                    st.custom_sub_name.clear();
                                }
                                st.player_batch_episodes = eng.batch_episodes(season);
                                let res = st.title_progress.get(&st.player_key).copied().unwrap_or(0.0);
                                (res, st.sub_offset, st.custom_sub_name.clone(), st.active_sub_idx == -2)
                            };
                            if let Some(ref p) = ctrl.mpv {
                                p.clear_subtitles();
                                p.set_sub_delay(sub_offset);
                            }
                            let ui_weak = ctrl.ui.clone();
                            let t_ui = new_title.clone();
                            let _ = slint::invoke_from_event_loop(move || {
                                if let Some(app) = ui_weak.upgrade() {
                                    app.set_player_title(SharedString::from(t_ui));
                                    app.set_player_subtitle_offset(sub_offset as f32);
                                    app.set_player_subtitle_off(!custom_active);
                                    app.set_player_custom_subtitle_name(SharedString::from(custom_name));
                                    app.set_player_custom_subtitle_active(custom_active);
                                    app.set_player_cc_label(SharedString::from(if custom_active {
                                        "CC · FILE"
                                    } else {
                                        "CC"
                                    }));
                                    app.set_player_buffering_slow(false);
                                }
                            });
                            ctrl.show_player_notice(format!("S{season:02}E{ep:02}"));
                            ctrl.sync_player_episodes_ui();
                            ctrl.load_subtitles("episode", media_id, season, ep);
                            ctrl.open_mpv_url(epoch, target.url, resume_sec);
                        }
                        Err(err) => {
                            ctrl.show_player_notice(format!("Episode switch failed: {err}"));
                        }
                    }
                });
                return;
            }
        }
        self.play_tv_episode(season, ep);
    }

    fn sync_sources_ui(&self) {
        let snapshot = {
            let st = self.state.read();
            let Some(plan) = st.sources.as_ref() else { return };
            let quals: Vec<SharedString> = plan
                .available_qualities()
                .into_iter()
                .map(SharedString::from)
                .collect();
            let cur_key = st.active_cand.as_ref().map(|c| c.key.as_str()).unwrap_or("");
            let (num, tot) = plan.server_number(&st.active_quality, cur_key);
            let srvs: Vec<ServerOption> = plan
                .candidates_for_quality(&st.active_quality)
                .into_iter()
                .enumerate()
                .map(|(i, cand)| ServerOption {
                    index: i as i32,
                    label: SharedString::from(format!("Server {}", i + 1)),
                    size_text: SharedString::from(cand.magnet.format_size()),
                    active: cand.key == cur_key,
                    failed: plan.is_failed(&cand.key),
                })
                .collect();
            (
                quals,
                srvs,
                st.active_quality.clone(),
                format!("Server {}/{}", num.max(1), tot.max(1)),
            )
        };
        let ui_weak = self.ui.clone();
        let _ = slint::invoke_from_event_loop(move || {
            if let Some(app) = ui_weak.upgrade() {
                app.set_player_qualities(ModelRc::new(VecModel::from(snapshot.0)));
                app.set_player_servers(ModelRc::new(VecModel::from(snapshot.1)));
                app.set_player_quality_label(SharedString::from(snapshot.2));
                app.set_player_server_label(SharedString::from(snapshot.3));
            }
        });
    }

    fn sync_player_episodes_ui(self: &Arc<Self>) {
        let (tv_id, season, active_ep, is_batch, eps, batch_eps) = {
            let st = self.state.read();
            (
                st.player_media_id,
                st.player_season,
                st.player_episode,
                st.player_batch_mode || !st.player_batch_episodes.is_empty(),
                st.player_episodes.clone(),
                st.player_batch_episodes.clone(),
            )
        };
        let ctrl = Arc::clone(self);
        let _ = slint::invoke_from_event_loop(move || {
            let Some(app) = ctrl.ui.upgrade() else { return };
            app.set_player_is_batch(is_batch);
            let model = Rc::new(VecModel::default());
            let mut urls = Vec::new();
            for ep in &eps {
                let batch = batch_eps.iter().find(|b| b.episode == ep.episode_number);
                let bp = batch.map(|b| (b.percent / 100.0).clamp(0.0, 1.0) as f32).unwrap_or(0.0);
                let blabel = match batch {
                    Some(b) if b.percent >= 99.0 => "Ready".to_string(),
                    Some(b) if b.percent > 0.5 => format!("{:.0}%", b.percent),
                    _ => String::new(),
                };
                model.push(EpisodeItem {
                    season,
                    episode: ep.episode_number,
                    title: SharedString::from(ep.name.as_str()),
                    overview: SharedString::new(),
                    runtime: SharedString::from(format_runtime(ep.runtime)),
                    image: Image::default(),
                    watched: ctrl.watched.is_episode_watched(tv_id, season, ep.episode_number),
                    progress: 0.0,
                    progress_label: SharedString::new(),
                    batch_file_index: batch.map(|b| b.file_index as i32).unwrap_or(-1),
                    batch_percent: bp,
                    batch_label: SharedString::from(blabel),
                    active: ep.episode_number == active_ep,
                });
                urls.push(api::backdrop_url(&ep.still_path, "w300"));
            }
            app.set_player_episodes(ModelRc::from(model.clone()));
            for (i, url) in urls.into_iter().enumerate() {
                if !url.is_empty() {
                    ctrl.hydrate_image(ImageScope::Player, url, 200, {
                        let m = Rc::clone(&model);
                        move |img| {
                            if let Some(mut row) = m.row_data(i) {
                                row.image = img;
                                m.set_row_data(i, row);
                            }
                        }
                    });
                }
            }
        });
    }

    fn show_player_notice(&self, msg: impl Into<String>) {
        let text = msg.into();
        self.state.write().notice_until = Some(Instant::now() + Duration::from_secs(3));
        let ui_weak = self.ui.clone();
        let _ = slint::invoke_from_event_loop(move || {
            if let Some(app) = ui_weak.upgrade() {
                app.set_player_notice_text(SharedString::from(text));
            }
        });
    }

    fn pick_local_subtitle(self: &Arc<Self>) {
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let picked = rfd::AsyncFileDialog::new()
                .set_title("Load Subtitle File")
                .add_filter("Subtitles", &["srt", "vtt", "ass", "ssa"])
                .pick_file()
                .await;
            let Some(file) = picked else { return };
            let path = file.path().to_path_buf();
            let path_str = path.to_string_lossy().to_string();
            let name = path
                .file_name()
                .map(|n| n.to_string_lossy().to_string())
                .unwrap_or_else(|| "Custom subtitle".to_string());
            let key = {
                let mut st = ctrl.state.write();
                st.custom_sub_path = path_str.clone();
                st.custom_sub_name = name.clone();
                st.active_sub_idx = -2;
                st.sub_enabled = true;
                st.sub_applied_file_gen = 0;
                st.player_key.clone()
            };
            ctrl.player_state.update(|ps| {
                ps.sub_enabled = true;
            });
            if !key.is_empty() {
                let p_save = path_str.clone();
                let n_save = name.clone();
                ctrl.player_state.update_title(&key, |ts| {
                    ts.sub_enabled = Some(true);
                    ts.custom_sub_path = p_save;
                    ts.custom_sub_name = n_save;
                });
            }
            ctrl.sync_active_subtitle_to_mpv();
            let subs = ctrl.state.read().subtitles.clone();
            let ui_weak = ctrl.ui.clone();
            let notice_name = name.clone();
            let _ = slint::invoke_from_event_loop(move || {
                if let Some(app) = ui_weak.upgrade() {
                    app.set_player_subtitle_off(false);
                    app.set_player_custom_subtitle_name(SharedString::from(name));
                    app.set_player_custom_subtitle_active(true);
                    app.set_player_cc_label(SharedString::from("CC · FILE"));
                    let items: Vec<SubtitleOption> = subs
                        .iter()
                        .enumerate()
                        .map(|(i, s)| SubtitleOption {
                            index: i as i32,
                            label: SharedString::from(if !s.label.is_empty() {
                                s.label.as_str()
                            } else {
                                s.display.as_str()
                            }),
                            active: false,
                        })
                        .collect();
                    app.set_player_subtitles(ModelRc::new(VecModel::from(items)));
                }
            });
            ctrl.show_player_notice(format!("Loaded {notice_name}"));
        });
    }

    fn load_subtitles(self: &Arc<Self>, kind: &str, id: i32, season: i32, ep: i32) {
        if id <= 0 {
            return;
        }
        let sub_epoch = self.sub_gen.fetch_add(1, Ordering::AcqRel) + 1;
        let ui_start = self.ui.clone();
        let _ = slint::invoke_from_event_loop(move || {
            if let Some(app) = ui_start.upgrade() {
                app.set_player_subtitle_loading(true);
                app.set_player_subtitles(ModelRc::new(VecModel::default()));
            }
        });
        let kind_s = kind.to_string();
        let ctrl = Arc::clone(self);
        self.rt.spawn(async move {
            let res = if kind_s == "episode" {
                ctrl.api.get_episode_subtitles(id, season, ep).await
            } else {
                ctrl.api.get_movie_subtitles(id).await
            };
            if ctrl.sub_gen.load(Ordering::Acquire) != sub_epoch {
                return;
            }
            let ui_weak = ctrl.ui.clone();
            match res {
                Ok(resp) => {
                    let (restored_idx, custom_active, cc_label) = {
                        let mut st = ctrl.state.write();
                        st.subtitles = resp.subtitles.clone();
                        if st.active_sub_idx == -2 {
                            (None, true, "CC · FILE".to_string())
                        } else {
                            let saved_title = ctrl.player_state.title_state(&st.player_key);
                            let picked = pick_restored_subtitle_index(
                                &resp.subtitles,
                                st.sub_enabled,
                                saved_title.as_ref(),
                                &st.sub_language,
                            );
                            if let Some(idx) = picked {
                                st.active_sub_idx = idx as i32;
                                st.sub_applied_file_gen = 0;
                                let lang = resp.subtitles[idx].language.to_uppercase();
                                (
                                    Some(idx),
                                    false,
                                    if lang.is_empty() {
                                        "CC · ON".to_string()
                                    } else {
                                        format!("CC · {lang}")
                                    },
                                )
                            } else {
                                (None, false, "CC".to_string())
                            }
                        }
                    };
                    if restored_idx.is_some() || custom_active {
                        ctrl.sync_active_subtitle_to_mpv();
                    }
                    let _ = slint::invoke_from_event_loop(move || {
                        if let Some(app) = ui_weak.upgrade() {
                            app.set_player_subtitle_loading(false);
                            app.set_player_subtitle_off(restored_idx.is_none() && !custom_active);
                            app.set_player_custom_subtitle_active(custom_active);
                            app.set_player_cc_label(SharedString::from(cc_label));
                            let items: Vec<SubtitleOption> = resp
                                .subtitles
                                .iter()
                                .enumerate()
                                .map(|(i, s)| {
                                    let lbl = if !s.label.is_empty() {
                                        s.label.clone()
                                    } else if !s.display.is_empty() {
                                        s.display.clone()
                                    } else {
                                        s.language.to_uppercase()
                                    };
                                    SubtitleOption {
                                        index: i as i32,
                                        label: SharedString::from(lbl),
                                        active: restored_idx == Some(i),
                                    }
                                })
                                .collect();
                            app.set_player_subtitles(ModelRc::new(VecModel::from(items)));
                        }
                    });
                }
                Err(_) => {
                    let _ = slint::invoke_from_event_loop(move || {
                        if let Some(app) = ui_weak.upgrade() {
                            app.set_player_subtitle_loading(false);
                        }
                    });
                }
            }
        });
    }

    fn sync_active_subtitle_to_mpv(&self) {
        let Some(ref p) = self.mpv else { return };
        let ms = p.poll_state();
        if !ms.ready || ms.file_loaded_gen == 0 {
            return;
        }
        let (src, speed, volume, muted, sub_offset, sub_size, sub_bottom) = {
            let mut st = self.state.write();
            if st.sub_applied_file_gen == ms.file_loaded_gen {
                return;
            }
            st.sub_applied_file_gen = ms.file_loaded_gen;
            let src = if st.active_sub_idx == -2 {
                if st.custom_sub_path.is_empty() {
                    None
                } else {
                    Some(st.custom_sub_path.clone())
                }
            } else if st.active_sub_idx >= 0 {
                st.subtitles.get(st.active_sub_idx as usize).map(|sub| {
                    if sub.vtt_url.starts_with("http://") || sub.vtt_url.starts_with("https://") {
                        sub.vtt_url.clone()
                    } else {
                        format!("{}{}", self.api.base_url(), sub.vtt_url)
                    }
                })
            } else {
                None
            };
            (src, st.speed, st.volume, st.muted, st.sub_offset, st.sub_size, st.sub_bottom)
        };
        p.set_speed(speed);
        p.set_volume((volume * 100.0).clamp(0.0, 100.0));
        p.set_muted(muted);
        p.set_sub_delay(sub_offset);
        p.set_sub_scale(sub_size_to_mpv_scale(sub_size));
        p.set_sub_pos(sub_bottom_to_mpv_pos(sub_bottom));
        if let Some(sub_src) = src {
            p.clear_subtitles();
            p.load_subtitle(&sub_src);
            diag::info(
                "player",
                "applied subtitle",
                serde_json::json!({"file_loaded_gen": ms.file_loaded_gen}),
            );
        }
    }

    fn select_subtitle(self: &Arc<Self>, idx: i32) {
        if idx == -2 {
            let (key, path, name, subs) = {
                let mut st = self.state.write();
                st.active_sub_idx = -2;
                st.sub_enabled = true;
                st.sub_applied_file_gen = 0;
                (
                    st.player_key.clone(),
                    st.custom_sub_path.clone(),
                    st.custom_sub_name.clone(),
                    st.subtitles.clone(),
                )
            };
            if path.is_empty() {
                return;
            }
            self.player_state.update(|ps| {
                ps.sub_enabled = true;
            });
            if !key.is_empty() {
                let p_save = path.clone();
                let n_save = name.clone();
                self.player_state.update_title(&key, |ts| {
                    ts.sub_enabled = Some(true);
                    ts.custom_sub_path = p_save;
                    ts.custom_sub_name = n_save;
                });
            }
            self.sync_active_subtitle_to_mpv();
            if let Some(app) = self.ui.upgrade() {
                app.set_player_subtitle_off(false);
                app.set_player_custom_subtitle_active(true);
                app.set_player_cc_label(SharedString::from("CC · FILE"));
                let items: Vec<SubtitleOption> = subs
                    .iter()
                    .enumerate()
                    .map(|(i, s)| SubtitleOption {
                        index: i as i32,
                        label: SharedString::from(if !s.label.is_empty() {
                            s.label.as_str()
                        } else {
                            s.display.as_str()
                        }),
                        active: false,
                    })
                    .collect();
                app.set_player_subtitles(ModelRc::new(VecModel::from(items)));
            }
            self.show_player_notice(format!("Subtitles · {name}"));
            return;
        }
        if idx < 0 {
            let key = {
                let mut st = self.state.write();
                st.active_sub_idx = -1;
                st.sub_enabled = false;
                st.player_key.clone()
            };
            self.player_state.update(|ps| {
                ps.sub_enabled = false;
            });
            if !key.is_empty() {
                self.player_state.update_title(&key, |ts| {
                    ts.sub_enabled = Some(false);
                });
            }
            if let Some(ref p) = self.mpv {
                p.clear_subtitles();
            }
            if let Some(app) = self.ui.upgrade() {
                app.set_player_subtitle_off(true);
                app.set_player_custom_subtitle_active(false);
                app.set_player_cc_label(SharedString::from("CC"));
                let subs = self.state.read().subtitles.clone();
                let items: Vec<SubtitleOption> = subs
                    .iter()
                    .enumerate()
                    .map(|(i, s)| SubtitleOption {
                        index: i as i32,
                        label: SharedString::from(if !s.label.is_empty() {
                            s.label.as_str()
                        } else {
                            s.display.as_str()
                        }),
                        active: false,
                    })
                    .collect();
                app.set_player_subtitles(ModelRc::new(VecModel::from(items)));
            }
            return;
        }
        let (key, sub, subs) = {
            let mut st = self.state.write();
            let Some(sub) = st.subtitles.get(idx as usize).cloned() else {
                return;
            };
            st.active_sub_idx = idx;
            st.sub_enabled = true;
            if !sub.language.trim().is_empty() {
                st.sub_language = sub.language.clone();
            }
            st.sub_applied_file_gen = 0;
            (st.player_key.clone(), sub, st.subtitles.clone())
        };
        let lang_save = sub.language.clone();
        self.player_state.update(|ps| {
            ps.sub_enabled = true;
            if !lang_save.trim().is_empty() {
                ps.sub_language = lang_save.clone();
            }
        });
        if !key.is_empty() {
            let sub_id = sub.id.clone();
            let sub_vtt = sub.vtt_url.clone();
            let sub_lang = sub.language.clone();
            self.player_state.update_title(&key, |ts| {
                ts.sub_enabled = Some(true);
                ts.sub_id = sub_id;
                ts.sub_vtt_url = sub_vtt;
                ts.sub_language = sub_lang;
                ts.custom_sub_path.clear();
                ts.custom_sub_name.clear();
            });
        }
        if let Some(app) = self.ui.upgrade() {
            app.set_player_subtitle_off(false);
            app.set_player_custom_subtitle_active(false);
            let cc = if sub.language.trim().is_empty() {
                "CC · ON".to_string()
            } else {
                format!("CC · {}", sub.language.to_uppercase())
            };
            app.set_player_cc_label(SharedString::from(cc));
            let items: Vec<SubtitleOption> = subs
                .iter()
                .enumerate()
                .map(|(i, s)| SubtitleOption {
                    index: i as i32,
                    label: SharedString::from(if !s.label.is_empty() {
                        s.label.as_str()
                    } else {
                        s.display.as_str()
                    }),
                    active: i as i32 == idx,
                })
                .collect();
            app.set_player_subtitles(ModelRc::new(VecModel::from(items)));
        }
        self.sync_active_subtitle_to_mpv();
    }

    fn set_speed(&self, rate: f64) {
        let clamped = rate.clamp(0.25, 5.0);
        self.state.write().speed = clamped;
        self.player_state.update(|ps| {
            ps.speed = clamped;
        });
        if let Some(ref p) = self.mpv {
            p.set_speed(clamped);
        }
        let lbl = format_rate_label(clamped);
        if let Some(app) = self.ui.upgrade() {
            app.set_player_speed(clamped as f32);
            app.set_player_speed_label(SharedString::from(lbl.as_str()));
        }
        self.show_player_notice(format!("Speed {lbl}"));
    }

    fn step_speed(&self, dir: i32) {
        let cur = self.state.read().speed;
        let next = if dir > 0 {
            SPEED_PRESETS.iter().copied().find(|&r| r > cur + 0.001).unwrap_or(5.0)
        } else {
            SPEED_PRESETS.iter().rev().copied().find(|&r| r < cur - 0.001).unwrap_or(0.25)
        };
        self.set_speed(next);
    }

    // -----------------------------------------------------------------------
    // Timers
    // -----------------------------------------------------------------------

    fn tick_player(&self) {
        if !matches!(self.state.read().route, Some(Route::Player)) {
            return;
        }
        let Some(app) = self.ui.upgrade() else { return };
        let mut cache = self.player_ui.write();

        // Clear expired toast notice (avoid taking a write lock unless it actually expired)
        let notice_expired = {
            let st = self.state.read();
            st.notice_until.is_some_and(|until| Instant::now() >= until)
        };
        if notice_expired {
            self.state.write().notice_until = None;
            app.set_player_notice_text(SharedString::new());
        }

        let mut play_ratio = 0.0_f64;
        let mut is_mpv_ready = false;
        if let Some(ref p) = self.mpv {
            let ms = p.poll_state();
            if ms.ready && ms.file_loaded_gen > 0 {
                let need_sub_sync = self.state.read().sub_applied_file_gen != ms.file_loaded_gen;
                if need_sub_sync {
                    self.sync_active_subtitle_to_mpv();
                }
            }
            is_mpv_ready = ms.ready && !ms.buffering;
            let controls_visible = app.get_player_controls_visible();

            if ms.playing != cache.playing {
                app.set_player_playing(ms.playing);
                cache.playing = ms.playing;
            }
            if controls_visible && (ms.position_sec - cache.position as f64).abs() >= 0.20 {
                app.set_player_position(ms.position_sec as f32);
                cache.position = ms.position_sec as f32;
            }
            let pos_i = ms.position_sec as i64;
            let dur_i = ms.duration_sec as i64;
            let pos_changed = pos_i != cache.pos_sec;
            let dur_changed = dur_i != cache.dur_sec;
            if dur_changed {
                app.set_player_duration(ms.duration_sec as f32);
                cache.dur_sec = dur_i;
            }
            if ms.duration_sec > 0.0 {
                play_ratio = (ms.position_sec / ms.duration_sec).clamp(0.0, 1.0);
            }
            if controls_visible && (pos_changed || dur_changed) {
                let tc = if ms.duration_sec > 0.0 {
                    format!("{} / {}", format_clock(ms.position_sec), format_clock(ms.duration_sec))
                } else {
                    format_clock(ms.position_sec)
                };
                if tc != cache.timecode {
                    app.set_player_timecode(SharedString::from(tc.as_str()));
                    cache.timecode = tc;
                }
                cache.pos_sec = pos_i;
            }

            if is_mpv_ready {
                if cache.buffering {
                    app.set_player_buffering(false);
                    cache.buffering = false;
                }
                if cache.buffering_slow {
                    app.set_player_buffering_slow(false);
                    cache.buffering_slow = false;
                }
                if self.state.read().buffering_since.is_some() {
                    self.state.write().buffering_since = None;
                }
            } else if ms.buffering {
                if !cache.buffering {
                    app.set_player_buffering(true);
                    cache.buffering = true;
                }
                if self.state.read().buffering_since.is_none() {
                    self.state.write().buffering_since = Some(Instant::now());
                }
                if !cache.buffering_slow && cache.buffering_status != "Buffering…" {
                    app.set_player_buffering_status(SharedString::from("Buffering…"));
                    cache.buffering_status = "Buffering…".to_string();
                }
            }
            if !ms.error.is_empty() && app.get_player_error().is_empty() {
                if cache.buffering {
                    app.set_player_buffering(false);
                    cache.buffering = false;
                }
                if cache.buffering_slow {
                    app.set_player_buffering_slow(false);
                    cache.buffering_slow = false;
                }
                if cache.error != ms.error {
                    app.set_player_error(SharedString::from(ms.error.as_str()));
                    cache.error = ms.error.clone();
                }
            }
            if ms.position_sec > 5.0 {
                let paused_idle = ms.paused && !ms.buffering;
                let (should_insert, due_save, mark_episode) = {
                    let st = self.state.read();
                    let should_insert = !paused_idle && !st.player_key.is_empty();
                    let due_save = (ms.position_sec - st.last_resume_saved).abs() >= 5.0;
                    let mark_episode = st.player_kind == "episode"
                        && ms.duration_sec > 0.0
                        && play_ratio >= 0.92
                        && !st.episode_marked_watched;
                    (should_insert, due_save, mark_episode)
                };
                if should_insert || due_save || mark_episode {
                    let mut st = self.state.write();
                    if should_insert && !st.player_key.is_empty() {
                        let k = st.player_key.clone();
                        st.title_progress.insert(k, ms.position_sec);
                    }
                    let due_now = (ms.position_sec - st.last_resume_saved).abs() >= 5.0;
                    let key = if due_now {
                        st.last_resume_saved = ms.position_sec;
                        st.player_key.clone()
                    } else {
                        String::new()
                    };
                    let ih = if due_now {
                        st.player_info_hash.clone()
                    } else {
                        String::new()
                    };
                    let watched_ep = if mark_episode && !st.episode_marked_watched {
                        st.episode_marked_watched = true;
                        Some((st.player_media_id, st.player_season, st.player_episode))
                    } else {
                        None
                    };
                    drop(st);
                    if due_now {
                        if !key.is_empty() {
                            self.player_state.update_title(&key, |ts| {
                                ts.resume_seconds = ms.position_sec;
                            });
                        }
                        if !ih.is_empty() {
                            if let Some(eng) = self.streamer.read().as_ref() {
                                eng.save_resume(&ih, ms.position_sec);
                            }
                        }
                    }
                    if let Some((media_id, season, episode)) = watched_ep {
                        let _ = self.watched.mark_episode_watched(media_id, season, episode);
                    }
                }
            }
        }

        cache.stats_tick_counter = cache.stats_tick_counter.wrapping_add(1);
        let stats_interval = if cache.buffering { 2 } else { 4 };
        let stats_due = cache.stats_tick_counter % stats_interval == 0;
        if stats_due {
            if let Some(eng) = self.streamer.read().clone() {
                if let Some(stats) = eng.active_stats() {
                    let controls_visible = app.get_player_controls_visible();
                    let pct = stats.buffer_percent.clamp(0.0, 100.0);
                    let pct_i = pct.round() as i32;
                    if pct_i != cache.buffered_pct && (controls_visible || cache.buffering) {
                        let frac = (pct_i as f32 / 100.0).clamp(0.0, 1.0);
                        if controls_visible {
                            app.set_player_buffered(frac);
                        }
                        if cache.buffering {
                            app.set_player_buffering_progress(frac);
                        }
                        cache.buffered_pct = pct_i;
                    }
                    let stats_visible = controls_visible && app.get_player_stats_visible();
                    if stats_visible || cache.buffering {
                        let mut parts = Vec::new();
                        let q = self.state.read().active_quality.clone();
                        if !q.is_empty() {
                            parts.push(q);
                        }
                        if stats.download_rate > 0.0 {
                            parts.push(format_rate(stats.download_rate));
                        }
                        if stats.downloaded_bytes > 0 {
                            parts.push(format!("{} ({:.1}%)", format_bytes(stats.downloaded_bytes), pct));
                        }
                        let joined = parts.join(" · ");
                        if stats_visible && joined != cache.stats_text {
                            app.set_player_stats_text(SharedString::from(joined.as_str()));
                            cache.stats_text = joined.clone();
                        }
                        if cache.buffering && joined != cache.buffering_meta {
                            app.set_player_buffering_meta(SharedString::from(joined.as_str()));
                            cache.buffering_meta = joined;
                        }
                    }

                    // Slow/zombie stream warning after 12s of low-rate buffering
                    if !is_mpv_ready && cache.buffering && app.get_player_error().is_empty() {
                        let slow = {
                            let st = self.state.read();
                            st.buffering_since
                                .map(|t| t.elapsed() >= Duration::from_secs(12))
                                .unwrap_or(false)
                        };
                        if slow && stats.download_rate < 150_000.0 && pct < 10.0 {
                            if !cache.buffering_slow {
                                app.set_player_buffering_slow(true);
                                cache.buffering_slow = true;
                            }
                            if cache.buffering_status != "Server is very slow" {
                                app.set_player_buffering_status(SharedString::from("Server is very slow"));
                                cache.buffering_status = "Server is very slow".to_string();
                            }
                        }
                    }

                    // Batch episode live progress & opt-in next-episode prefetch
                    let prefetch_cfg = self.cfg.read().prefetch_next_episode;
                    let (is_batch, season, cur_ep, should_sync_batch) = {
                        let st = self.state.read();
                        let due = st
                            .last_batch_sync
                            .map(|t| t.elapsed() >= Duration::from_secs(2))
                            .unwrap_or(true);
                        (st.player_batch_mode, st.player_season, st.player_episode, due)
                    };
                    if is_batch && should_sync_batch {
                        let updated = eng.batch_episodes(season);
                        let mut next_file_to_prefetch: Option<(i32, usize)> = None;
                        {
                            let mut st = self.state.write();
                            st.last_batch_sync = Some(Instant::now());
                            st.player_batch_episodes = updated.clone();
                            if prefetch_cfg && (play_ratio >= 0.70 || pct >= 75.0) {
                                let target_ep = cur_ep + 1;
                                if st.prefetched_ep != Some(target_ep) {
                                    if let Some(b) = updated.iter().find(|b| b.episode == target_ep) {
                                        st.prefetched_ep = Some(target_ep);
                                        next_file_to_prefetch = Some((target_ep, b.file_index));
                                    }
                                }
                            }
                        }
                        // Update existing sidebar model rows in-place (zero image churn)
                        let ep_model = app.get_player_episodes();
                        for idx in 0..ep_model.row_count() {
                            if let Some(mut row) = ep_model.row_data(idx) {
                                if let Some(b) = updated.iter().find(|b| b.episode == row.episode) {
                                    let bp = (b.percent / 100.0).clamp(0.0, 1.0) as f32;
                                    let blabel = if b.percent >= 99.0 {
                                        "Ready".to_string()
                                    } else if b.percent > 0.5 {
                                        format!("{:.0}%", b.percent)
                                    } else {
                                        String::new()
                                    };
                                    if (row.batch_percent - bp).abs() > 0.005 || row.batch_label.as_str() != blabel {
                                        row.batch_percent = bp;
                                        row.batch_label = SharedString::from(blabel);
                                        ep_model.set_row_data(idx, row);
                                    }
                                }
                            }
                        }
                        if let Some((_, file_idx)) = next_file_to_prefetch {
                            let eng_pf = Arc::clone(&eng);
                            self.rt.spawn(async move {
                                let _ = eng_pf.prefetch_batch_file(file_idx).await;
                            });
                        }
                    }
                }
            }
        }
    }

    fn tick_background_views(self: &Arc<Self>) {
        if let Some(app) = self.ui.upgrade() {
            let cast_open = app.get_cast_modal_open();
            let was_open = self.last_cast_modal_open.swap(cast_open, Ordering::AcqRel);
            if was_open && !cast_open {
                self.clear_cast_modal_images(&app);
            }
        }

        let route = self.state.read().route.clone();
        match route {
            Some(Route::Library) => {
                let has_active_downloads = self
                    .streamer
                    .read()
                    .as_ref()
                    .is_some_and(|eng| !eng.active_downloads().is_empty());
                let tick = self.library_tick_counter.fetch_add(1, Ordering::Relaxed) + 1;
                if has_active_downloads || tick % 2 == 0 {
                    self.refresh_library();
                }
            }
            Some(Route::Movie(_)) => self.refresh_movie_download_badge(),
            _ => {}
        }

        let trim_tick = self.trim_tick_counter.fetch_add(1, Ordering::Relaxed) + 1;
        if trim_tick % 30 == 0 {
            let _ = self.rt.spawn_blocking(trim_process_memory);
        }
    }

    fn build_and_hydrate_cast(
        self: &Arc<Self>,
        cast_members: &[CastMember],
        scope: ImageScope,
    ) -> ModelRc<CastItem> {
        let model = Rc::new(VecModel::default());
        let mut urls = Vec::new();
        for c in cast_members.iter().take(50) {
            model.push(CastItem {
                id: c.id,
                name: SharedString::from(c.name.as_str()),
                character: SharedString::from(c.character.as_str()),
                initials: SharedString::from(person_initials(&c.name)),
                image: Image::default(),
            });
            urls.push(api::profile_url(&c.profile_path, "w185"));
        }

        // Hydrate only the visible top 5 circular avatars immediately.
        for (i, url) in urls.iter().take(5).enumerate() {
            if !url.is_empty() {
                self.hydrate_image(scope, url.clone(), 160, {
                    let m = Rc::clone(&model);
                    move |img| {
                        if let Some(mut row) = m.row_data(i) {
                            row.image = img;
                            m.set_row_data(i, row);
                        }
                    }
                });
            }
        }

        CAST_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            st.model = Some(Rc::clone(&model));
            st.urls = urls;
            st.rest_hydrated = false;
        });

        ModelRc::from(model)
    }

    fn hydrate_remaining_cast(self: &Arc<Self>) {
        let job = CAST_LAZY.with(|cell| {
            let mut st = cell.borrow_mut();
            if st.rest_hydrated || st.urls.len() <= 5 {
                return None;
            }
            st.rest_hydrated = true;
            let model = st.model.as_ref().map(Rc::clone)?;
            Some((model, st.urls.clone()))
        });
        if let Some((model, urls)) = job {
            for (i, url) in urls.into_iter().enumerate().skip(5) {
                if !url.is_empty() {
                    self.hydrate_image(ImageScope::CastModal, url, 160, {
                        let m = Rc::clone(&model);
                        move |img| {
                            if let Some(mut row) = m.row_data(i) {
                                row.image = img;
                                m.set_row_data(i, row);
                            }
                        }
                    });
                }
            }
        }
    }

    // -----------------------------------------------------------------------
    // Bounded async image hydration
    // -----------------------------------------------------------------------

    fn hydrate_director_portrait(
        self: &Arc<Self>,
        scope: ImageScope,
        url: String,
        max_side: u32,
        model: Rc<VecModel<DirectorItem>>,
        index: usize,
    ) {
        let token = NEXT_IMG_TOKEN.fetch_add(1, Ordering::Relaxed);
        let img_gen = IMAGE_GEN.load(Ordering::Acquire);
        PENDING_DIRECTOR_IMAGES.with(|map| {
            map.borrow_mut().insert(
                token,
                (
                    scope,
                    Box::new(move |color_img, gray_img| {
                        if let Some(mut row) = model.row_data(index) {
                            row.image = color_img;
                            row.gray_image = gray_img;
                            model.set_row_data(index, row);
                        }
                    }),
                ),
            );
        });
        let images = self.images.clone();
        let sem = Arc::clone(&self.img_sem);
        self.rt.spawn(async move {
            if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                return;
            }
            let fetched = match sem.acquire().await {
                Ok(_permit) => {
                    if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                        None
                    } else {
                        images.fetch_resized_arc_async(&url, max_side).await
                    }
                }
                Err(_) => None,
            };
            if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                return;
            }
            let buffers = fetched.map(|(w, h, rgba)| {
                let gray = api::rgba_to_grayscale(&rgba);
                let color_buf = SharedPixelBuffer::<Rgba8Pixel>::clone_from_slice(&rgba, w, h);
                let gray_buf = SharedPixelBuffer::<Rgba8Pixel>::clone_from_slice(&gray, w, h);
                (color_buf, gray_buf)
            });
            let _ = slint::invoke_from_event_loop(move || {
                let cb = PENDING_DIRECTOR_IMAGES.with(|map| map.borrow_mut().remove(&token));
                if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                    return;
                }
                if let (Some((_, cb)), Some((color_buf, gray_buf))) = (cb, buffers) {
                    cb(Image::from_rgba8(color_buf), Image::from_rgba8(gray_buf));
                }
            });
        });
    }

    fn hydrate_image<F>(self: &Arc<Self>, scope: ImageScope, url: String, max_side: u32, on_ready: F)
    where
        F: FnOnce(Image) + 'static,
    {
        let token = NEXT_IMG_TOKEN.fetch_add(1, Ordering::Relaxed);
        let img_gen = IMAGE_GEN.load(Ordering::Acquire);
        PENDING_IMAGES.with(|map| {
            map.borrow_mut().insert(token, (scope, Box::new(on_ready)));
        });
        let images = self.images.clone();
        let sem = Arc::clone(&self.img_sem);
        self.rt.spawn(async move {
            if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                return;
            }
            let fetched = match sem.acquire().await {
                Ok(_permit) => {
                    if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                        None
                    } else {
                        images.fetch_resized_arc_async(&url, max_side).await
                    }
                }
                Err(_) => None,
            };
            if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                return;
            }
            let buffer = fetched.map(|(w, h, rgba)| {
                SharedPixelBuffer::<Rgba8Pixel>::clone_from_slice(&rgba, w, h)
            });
            let _ = slint::invoke_from_event_loop(move || {
                let cb = PENDING_IMAGES.with(|map| map.borrow_mut().remove(&token));
                if scope != ImageScope::Player && IMAGE_GEN.load(Ordering::Acquire) != img_gen {
                    return;
                }
                if let (Some((_, cb)), Some(buf)) = (cb, buffer) {
                    cb(Image::from_rgba8(buf));
                }
            });
        });
    }
}

// ---------------------------------------------------------------------------
// Formatting & conversion helpers
// ---------------------------------------------------------------------------

fn media_card_meta_eq(a: &MediaCardItem, b: &MediaCardItem) -> bool {
    a.id == b.id
        && a.media_type == b.media_type
        && a.title == b.title
        && a.year == b.year
        && a.rating == b.rating
        && a.badge == b.badge
        && (a.progress - b.progress).abs() < 1e-6
        && a.subtitle == b.subtitle
}

fn library_item_meta_eq(a: &LibraryItem, b: &LibraryItem) -> bool {
    a.info_hash == b.info_hash
        && a.title == b.title
        && a.quality == b.quality
        && a.size_text == b.size_text
        && a.status_text == b.status_text
        && a.status_kind == b.status_kind
        && (a.progress - b.progress).abs() < 0.0005
        && a.pinned == b.pinned
        && a.complete == b.complete
        && a.resume_text == b.resume_text
        && a.can_resume_download == b.can_resume_download
        && a.is_downloading == b.is_downloading
        && a.is_failed == b.is_failed
        && a.seed_active == b.seed_active
        && a.seed_text == b.seed_text
}

fn is_landscape_shelf(slug: &str) -> bool {
    let s = slug.to_lowercase();
    s.contains("now-playing") || s.contains("essential-classics") || s.contains("world-cinema")
}

fn item_kind(it: &CacheMeta) -> String {
    if !it.kind.trim().is_empty() {
        it.kind.clone()
    } else if it.season > 0 || it.episode > 0 {
        "episode".to_string()
    } else {
        "movie".to_string()
    }
}

fn display_cache_title(it: &CacheMeta) -> String {
    if !it.title.trim().is_empty() {
        it.title.clone()
    } else if !it.file_name.trim().is_empty() {
        it.file_name.clone()
    } else {
        it.info_hash.clone()
    }
}

fn title_progress_key(kind: &str, id: i32, season: i32, ep: i32) -> String {
    if kind == "episode" {
        format!("tv:{id}:s{season}e{ep}")
    } else {
        format!("movie:{id}")
    }
}

fn year_of(date: &str) -> String {
    date.trim().chars().take(4).collect()
}

fn format_rating(v: f64) -> String {
    if v > 0.0 {
        format!("{v:.1}")
    } else {
        String::new()
    }
}

fn format_runtime(mins: i32) -> String {
    if mins <= 0 {
        return String::new();
    }
    if mins >= 60 {
        format!("{}h {}m", mins / 60, mins % 60)
    } else {
        format!("{mins}m")
    }
}

fn update_player_seek_ui(app: &AppWindow, target_sec: f64, duration_sec: f64) {
    let clamped = if duration_sec > 0.0 {
        target_sec.clamp(0.0, duration_sec)
    } else {
        target_sec.max(0.0)
    };
    app.set_player_position(clamped as f32);
    let tc = if duration_sec > 0.0 {
        format!("{} / {}", format_clock(clamped), format_clock(duration_sec))
    } else {
        format_clock(clamped)
    };
    app.set_player_timecode(SharedString::from(tc));
}

fn format_clock(secs: f64) -> String {
    let total = secs.max(0.0) as u64;
    let h = total / 3600;
    let m = (total % 3600) / 60;
    let s = total % 60;
    if h > 0 {
        format!("{h:02}:{m:02}:{s:02}")
    } else {
        format!("{m:02}:{s:02}")
    }
}

fn format_bytes(b: u64) -> String {
    let f = b as f64;
    if f >= 1024.0 * 1024.0 * 1024.0 {
        format!("{:.2} GB", f / (1024.0 * 1024.0 * 1024.0))
    } else if f >= 1024.0 * 1024.0 {
        format!("{:.1} MB", f / (1024.0 * 1024.0))
    } else if f >= 1024.0 {
        format!("{:.0} KB", f / 1024.0)
    } else {
        format!("{b} B")
    }
}

fn format_rate(bps: f64) -> String {
    format!("{}/s", format_bytes(bps.max(0.0) as u64))
}

fn format_rate_label(r: f64) -> String {
    let s = format!("{r:.2}");
    let trimmed = s.trim_end_matches('0').trim_end_matches('.');
    format!("{trimmed}x")
}

fn person_initials(name: &str) -> String {
    let mut out = String::with_capacity(2);
    for part in name.split_whitespace().take(2) {
        if let Some(ch) = part.chars().next() {
            for up in ch.to_uppercase() {
                out.push(up);
            }
        }
    }
    if out.is_empty() {
        "?".to_string()
    } else {
        out
    }
}

fn person_meta(p: &api::PersonDetails) -> String {
    let mut parts = Vec::new();
    if !p.birthday.is_empty() {
        if !p.deathday.is_empty() {
            parts.push(format!("{} — {}", p.birthday, p.deathday));
        } else {
            parts.push(p.birthday.clone());
        }
    }
    if !p.place_of_birth.is_empty() {
        parts.push(p.place_of_birth.clone());
    }
    parts.join(" · ")
}

fn director_card_to_item(d: &DirectorCard) -> DirectorItem {
    DirectorItem {
        id: d.id,
        name: SharedString::from(d.name.as_str()),
        known_for: SharedString::from(d.known_for.as_str()),
        image: Image::default(),
        gray_image: Image::default(),
    }
}

fn search_result_to_card(r: &SearchResult) -> MediaCardItem {
    MediaCardItem {
        id: r.id,
        media_type: SharedString::from(if r.media_type.is_empty() { "movie" } else { &r.media_type }),
        title: SharedString::from(r.display_title()),
        year: SharedString::from(r.display_year()),
        rating: SharedString::from(format_rating(r.vote_average)),
        badge: SharedString::from(if r.media_type == "tv" { "SERIES" } else { "" }),
        image: Image::default(),
        progress: 0.0,
        subtitle: SharedString::new(),
    }
}

fn search_result_to_preview(r: &SearchResult) -> SearchPreviewItem {
    let mut parts = Vec::new();
    match r.media_type.as_str() {
        "tv" => parts.push("Series".to_string()),
        "person" => {
            if r.known_for_department.eq_ignore_ascii_case("Directing") {
                parts.push("Director".to_string());
            } else {
                parts.push("Person".to_string());
            }
        }
        _ => parts.push("Film".to_string()),
    }
    if r.media_type != "person" {
        let y = r.display_year();
        if !y.is_empty() {
            parts.push(y);
        }
        if r.vote_average > 0.0 {
            parts.push(format!("★ {:.1}", r.vote_average));
        }
    }
    let media_type = if r.media_type == "person"
        && r.known_for_department.to_lowercase().contains("direct")
    {
        "director"
    } else if r.media_type.is_empty() {
        "movie"
    } else {
        r.media_type.as_str()
    };
    SearchPreviewItem {
        id: r.id,
        media_type: SharedString::from(media_type),
        title: SharedString::from(r.display_title()),
        meta: SharedString::from(parts.join(" · ")),
        image: Image::default(),
    }
}

fn sub_size_to_mpv_scale(sz: f32) -> f64 {
    (sz as f64 / 20.0).clamp(0.6, 2.0)
}

fn sub_bottom_to_mpv_pos(bot: f32) -> i64 {
    if bot <= 86.0 {
        96
    } else if bot >= 140.0 {
        78
    } else {
        90
    }
}

fn lang_matches(track_lang: &str, target_lang: &str) -> bool {
    let a = track_lang.trim().to_ascii_lowercase();
    let b = target_lang.trim().to_ascii_lowercase();
    if a.is_empty() || b.is_empty() {
        return false;
    }
    if a == b {
        return true;
    }
    // Match ISO-639-1 prefix (e.g. "en" vs "en-US" or "eng").
    let a_base = a.split(['-', '_']).next().unwrap_or(&a);
    let b_base = b.split(['-', '_']).next().unwrap_or(&b);
    a_base == b_base
}

/// Chooses which subtitle track (if any) to auto-select when opening a video
/// based on the user's latest subtitle enabled state, per-title saved choice,
/// and global preferred language.
fn pick_restored_subtitle_index(
    subs: &[SubtitleItem],
    want_enabled: bool,
    saved_title: Option<&TitlePlayerState>,
    preferred_lang: &str,
) -> Option<usize> {
    if !want_enabled || subs.is_empty() {
        return None;
    }
    if let Some(ts) = saved_title {
        if !ts.sub_id.is_empty() {
            if let Some(idx) = subs.iter().position(|s| !s.id.is_empty() && s.id == ts.sub_id) {
                return Some(idx);
            }
        }
        if !ts.sub_vtt_url.is_empty() {
            if let Some(idx) = subs.iter().position(|s| !s.vtt_url.is_empty() && s.vtt_url == ts.sub_vtt_url) {
                return Some(idx);
            }
        }
    }

    let target_lang = saved_title
        .map(|ts| ts.sub_language.as_str())
        .filter(|l| !l.trim().is_empty())
        .unwrap_or(preferred_lang);

    if !target_lang.trim().is_empty() {
        if let Some(idx) = subs.iter().position(|s| !s.is_hi && lang_matches(&s.language, target_lang)) {
            return Some(idx);
        }
        if let Some(idx) = subs.iter().position(|s| lang_matches(&s.language, target_lang)) {
            return Some(idx);
        }
    }

    // Fallback to English if available, otherwise the first available track.
    if let Some(idx) = subs.iter().position(|s| !s.is_hi && lang_matches(&s.language, "en")) {
        return Some(idx);
    }
    if let Some(idx) = subs.iter().position(|s| lang_matches(&s.language, "en")) {
        return Some(idx);
    }
    Some(0)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sub(id: &str, lang: &str, is_hi: bool, url: &str) -> SubtitleItem {
        SubtitleItem {
            id: id.to_string(),
            label: lang.to_uppercase(),
            language: lang.to_string(),
            display: lang.to_uppercase(),
            file_name: String::new(),
            vtt_url: url.to_string(),
            is_hi,
        }
    }

    #[test]
    fn restored_subtitle_stays_off_when_disabled() {
        let subs = vec![sub("1", "en", false, "/vtt/1")];
        assert_eq!(pick_restored_subtitle_index(&subs, false, None, "en"), None);
    }

    #[test]
    fn restored_subtitle_prefers_exact_saved_id_then_url() {
        let subs = vec![
            sub("1", "en", false, "/vtt/1"),
            sub("2", "en", false, "/vtt/2"),
            sub("3", "id", false, "/vtt/3"),
        ];
        let ts = TitlePlayerState {
            sub_id: "2".to_string(),
            sub_language: "en".to_string(),
            ..Default::default()
        };
        assert_eq!(pick_restored_subtitle_index(&subs, true, Some(&ts), "id"), Some(1));

        let ts_url = TitlePlayerState {
            sub_vtt_url: "/vtt/3".to_string(),
            ..Default::default()
        };
        assert_eq!(pick_restored_subtitle_index(&subs, true, Some(&ts_url), "en"), Some(2));
    }

    #[test]
    fn restored_subtitle_prefers_non_hi_preferred_language_then_fallback() {
        let subs = vec![
            sub("1", "fr", false, "/vtt/1"),
            sub("2", "id", true, "/vtt/2"),
            sub("3", "id", false, "/vtt/3"),
            sub("4", "en", false, "/vtt/4"),
        ];
        // Prefers non-HI Indonesian
        assert_eq!(pick_restored_subtitle_index(&subs, true, None, "id"), Some(2));
        // Falls back to English when preferred language isn't available
        assert_eq!(pick_restored_subtitle_index(&subs, true, None, "ja"), Some(3));
    }
}
