//! Orbit backend HTTP API client, response types, and bounded image cache.
//!
//! JSON field names and endpoint paths match `desktop/internal/api/types.go`
//! and `desktop/internal/api/client.go`.

use std::collections::HashMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use anyhow::{Result, anyhow};
use parking_lot::Mutex;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};

/// Base URL for TMDB image assets.
pub const TMDB_IMAGE_BASE: &str = "https://image.tmdb.org/t/p";
/// Default Orbit API base URL.
pub const DEFAULT_BASE_URL: &str = "http://localhost:9999";

const MAX_ERROR_BODY_BYTES: usize = 64 * 1024;
#[allow(dead_code)]
const MAX_VTT_BODY_BYTES: usize = 10 * 1024 * 1024;

// ---------------------------------------------------------------------------
// Image URL helpers
// ---------------------------------------------------------------------------

fn build_tmdb_image_url(path: &str, size: &str, default_size: &str) -> String {
    let path = path.trim();
    if path.is_empty() {
        return String::new();
    }
    let size = if size.is_empty() { default_size } else { size };
    let path = if path.starts_with('/') {
        path.to_string()
    } else {
        format!("/{path}")
    };
    format!("{TMDB_IMAGE_BASE}/{size}{path}")
}

/// Build a full TMDB poster URL. Defaults to size `"w342"`.
pub fn poster_url(path: &str, size: &str) -> String {
    build_tmdb_image_url(path, size, "w342")
}

/// Build a full TMDB backdrop URL. Defaults to size `"w1280"`.
pub fn backdrop_url(path: &str, size: &str) -> String {
    build_tmdb_image_url(path, size, "w1280")
}

/// Build a full TMDB profile URL. Defaults to size `"w185"`.
pub fn profile_url(path: &str, size: &str) -> String {
    build_tmdb_image_url(path, size, "w185")
}

fn extract_year(date: &str) -> String {
    let date = date.trim();
    date.chars().take(4).collect()
}

// ---------------------------------------------------------------------------
// API response types (mirroring desktop/internal/api/types.go)
// ---------------------------------------------------------------------------

/// Featured hero item from `GET /api/catalog/home`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SpotlightItem {
    pub id: i32,
    pub media_type: String,
    pub title: String,
    pub overview: String,
    pub backdrop_path: String,
    pub release_date: String,
    pub vote_average: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub trailer_key: String,
}

fn null_as_default<'de, D, T>(deserializer: D) -> std::result::Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Default + serde::Deserialize<'de>,
{
    Ok(Option::<T>::deserialize(deserializer)?.unwrap_or_default())
}

/// Movie, TV show, or person returned by search and catalog shelves.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SearchResult {
    pub id: i32,
    pub media_type: String,
    pub title: String,
    pub name: String,
    pub overview: String,
    pub poster_path: String,
    pub backdrop_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub profile_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub known_for_department: String,
    #[serde(default, deserialize_with = "null_as_default", skip_serializing_if = "Vec::is_empty")]
    pub known_for: Vec<SearchResult>,
    pub release_date: String,
    pub first_air_date: String,
    pub vote_average: f64,
    pub vote_count: i32,
    #[serde(default, deserialize_with = "null_as_default")]
    pub genre_ids: Vec<i32>,
    pub popularity: f64,
    #[serde(default)]
    pub adult: bool,
}

impl SearchResult {
    /// Movie title, or TV/person name.
    pub fn display_title(&self) -> &str {
        if !self.title.is_empty() {
            &self.title
        } else {
            &self.name
        }
    }

    /// 4-digit release or first-air year.
    pub fn display_year(&self) -> String {
        if !self.release_date.is_empty() {
            extract_year(&self.release_date)
        } else {
            extract_year(&self.first_air_date)
        }
    }
}

/// Curated catalog shelf and its paginated items.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct ShelfPayload {
    pub slug: String,
    pub title: String,
    pub media_type: String,
    pub page: i32,
    pub total_pages: i32,
    #[serde(default, deserialize_with = "null_as_default")]
    pub items: Vec<SearchResult>,
}

/// Featured auteur card on the home catalog.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct DirectorCard {
    pub id: i32,
    pub name: String,
    pub known_for: String,
    pub profile_path: String,
    pub backdrop_path: String,
    pub film_count: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub era: String,
}

/// Response from `GET /api/catalog/home`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct HomeCatalogResponse {
    #[serde(default, deserialize_with = "null_as_default")]
    pub spotlight: Vec<SpotlightItem>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub shelves: Vec<ShelfPayload>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub directors: Vec<DirectorCard>,
}

/// Response from `GET /api/search`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct MultiSearchResponse {
    pub page: i32,
    pub total_pages: i32,
    pub total_results: i32,
    #[serde(default, deserialize_with = "null_as_default")]
    pub results: Vec<SearchResult>,
}

/// TMDB genre tag.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Genre {
    pub id: i32,
    pub name: String,
}

/// Billed cast member in credits.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct CastMember {
    pub id: i32,
    pub name: String,
    pub character: String,
    pub profile_path: String,
    pub order: i32,
}

/// Crew member in credits.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct CrewMember {
    pub id: i32,
    pub name: String,
    pub job: String,
    pub department: String,
    pub profile_path: String,
}

/// Cast and crew lists for a movie or TV series.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Credits {
    #[serde(default, deserialize_with = "null_as_default")]
    pub cast: Vec<CastMember>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub crew: Vec<CrewMember>,
}

/// Response from `GET /api/movie/{id}`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct MovieDetails {
    pub id: i32,
    pub title: String,
    pub original_title: String,
    pub tagline: String,
    pub overview: String,
    pub poster_path: String,
    pub backdrop_path: String,
    pub release_date: String,
    #[serde(rename = "imdb_id")]
    pub imdb_id: String,
    pub status: String,
    pub runtime: i32,
    pub vote_average: f64,
    pub vote_count: i32,
    #[serde(default, deserialize_with = "null_as_default")]
    pub genres: Vec<Genre>,
    pub credits: Option<Credits>,
    pub recommendations: Option<MultiSearchResponse>,
    pub similar: Option<MultiSearchResponse>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub related: Vec<SearchResult>,
}

impl MovieDetails {
    /// First crew member credited as Director, if available.
    pub fn director(&self) -> Option<&CrewMember> {
        self.credits.as_ref().and_then(|credits| {
            credits
                .crew
                .iter()
                .find(|member| member.job.eq_ignore_ascii_case("Director"))
        })
    }

    /// Returns genre-prioritized related movies for the Movie Details shelf.
    /// Uses the server-ranked `related` list when present; otherwise ranks
    /// `recommendations` + `similar` client-side by genre overlap & rating.
    pub fn related_movies(&self, limit: usize) -> Vec<SearchResult> {
        let cap = if limit == 0 { 18 } else { limit };
        if !self.related.is_empty() {
            return self
                .related
                .iter()
                .filter(|r| r.id > 0 && r.id != self.id && !r.adult && !r.poster_path.is_empty())
                .take(cap)
                .cloned()
                .map(|mut r| {
                    r.media_type = "movie".to_string();
                    r
                })
                .collect();
        }

        let genre_set: std::collections::HashSet<i32> = self.genres.iter().map(|g| g.id).collect();
        struct Cand {
            item: SearchResult,
            shared_genres: usize,
            from_rec: bool,
            both: bool,
        }
        let mut by_id: HashMap<i32, Cand> = HashMap::new();
        let mut order: Vec<i32> = Vec::new();

        let mut ingest = |list: &[SearchResult], from_rec: bool| {
            for r in list {
                if r.id <= 0 || r.id == self.id || r.adult || r.poster_path.is_empty() || r.display_title().is_empty() {
                    continue;
                }
                if let Some(existing) = by_id.get_mut(&r.id) {
                    if !existing.from_rec && from_rec {
                        existing.from_rec = true;
                        existing.item = r.clone();
                    }
                    existing.both = true;
                    continue;
                }
                let shared = r.genre_ids.iter().filter(|gid| genre_set.contains(gid)).count().min(3);
                let mut item = r.clone();
                item.media_type = "movie".to_string();
                order.push(r.id);
                by_id.insert(
                    r.id,
                    Cand {
                        item,
                        shared_genres: shared,
                        from_rec,
                        both: false,
                    },
                );
            }
        };

        if let Some(ref rec) = self.recommendations {
            ingest(&rec.results, true);
        }
        if let Some(ref sim) = self.similar {
            ingest(&sim.results, false);
        }

        let mut cands: Vec<Cand> = order.into_iter().filter_map(|id| by_id.remove(&id)).collect();
        let has_genres = !genre_set.is_empty();
        cands.sort_by(|a, b| {
            let a_match = has_genres && a.shared_genres > 0;
            let b_match = has_genres && b.shared_genres > 0;
            b_match
                .cmp(&a_match)
                .then_with(|| b.shared_genres.cmp(&a.shared_genres))
                .then_with(|| b.both.cmp(&a.both))
                .then_with(|| b.from_rec.cmp(&a.from_rec))
                .then_with(|| {
                    let a_score = if a.item.vote_count >= 20 { a.item.vote_average } else { a.item.vote_average * 0.5 };
                    let b_score = if b.item.vote_count >= 20 { b.item.vote_average } else { b.item.vote_average * 0.5 };
                    b_score.partial_cmp(&a_score).unwrap_or(std::cmp::Ordering::Equal)
                })
                .then_with(|| {
                    b.item
                        .popularity
                        .partial_cmp(&a.item.popularity)
                        .unwrap_or(std::cmp::Ordering::Equal)
                })
        });
        cands.into_iter().take(cap).map(|c| c.item).collect()
    }
}

/// Brief TV season entry on `TVDetails`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SeasonSummary {
    pub id: i32,
    pub season_number: i32,
    pub episode_count: i32,
    pub name: String,
    pub overview: String,
    pub poster_path: String,
    pub air_date: String,
}

/// Response from `GET /api/tv/{id}`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct TVDetails {
    pub id: i32,
    pub name: String,
    pub original_name: String,
    pub tagline: String,
    pub overview: String,
    pub poster_path: String,
    pub backdrop_path: String,
    pub first_air_date: String,
    pub status: String,
    pub number_of_seasons: i32,
    pub number_of_episodes: i32,
    pub vote_average: f64,
    pub vote_count: i32,
    #[serde(default, deserialize_with = "null_as_default")]
    pub genres: Vec<Genre>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub seasons: Vec<SeasonSummary>,
    pub credits: Option<Credits>,
}

/// Single TV episode returned in `SeasonDetails`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Episode {
    pub id: i32,
    pub episode_number: i32,
    pub season_number: i32,
    pub runtime: i32,
    pub name: String,
    pub overview: String,
    pub still_path: String,
    pub air_date: String,
    pub vote_average: f64,
}

/// Response from `GET /api/tv/{id}/season/{season}`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SeasonDetails {
    pub id: i32,
    pub season_number: i32,
    pub name: String,
    pub overview: String,
    pub poster_path: String,
    pub air_date: String,
    #[serde(default, deserialize_with = "null_as_default")]
    pub episodes: Vec<Episode>,
}

/// Biographical metadata for a cast or crew member.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct PersonDetails {
    pub id: i32,
    pub name: String,
    pub biography: String,
    pub birthday: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub deathday: String,
    pub place_of_birth: String,
    pub known_for_department: String,
    pub profile_path: String,
}

/// Single movie or TV credit in a person's filmography.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct PersonCredit {
    pub id: i32,
    pub media_type: String,
    pub title: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub character: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub job: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub poster_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub backdrop_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub release_date: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub first_air_date: String,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub vote_average: f64,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub episode_count: i32,
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

impl PersonCredit {
    /// Credit title, or name.
    pub fn display_title(&self) -> &str {
        if !self.title.is_empty() {
            &self.title
        } else {
            &self.name
        }
    }

    /// 4-digit release or first-air year.
    pub fn display_year(&self) -> String {
        if !self.release_date.is_empty() {
            extract_year(&self.release_date)
        } else {
            extract_year(&self.first_air_date)
        }
    }
}

/// Response from `GET /api/person/{id}`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct PersonResponse {
    pub person: Option<PersonDetails>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub acting: Vec<PersonCredit>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub directing: Vec<PersonCredit>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub crew: Vec<PersonCredit>,
}

/// Response from `GET /api/director/{id}`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct DirectorResponse {
    pub person: Option<PersonDetails>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub films: Vec<SearchResult>,
}

/// Torrent/magnet release returned by Orbit's magnet endpoints.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct MagnetResult {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub info_hash: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub tracker: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub quality: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub pack_type: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub link: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub magnet_uri: String,
    #[serde(skip_serializing_if = "is_zero_u32")]
    pub seeders: u32,
    #[serde(skip_serializing_if = "is_zero_u32")]
    pub peers: u32,
    #[serde(skip_serializing_if = "is_zero_u64")]
    pub size: u64,
}

fn is_zero_u32(v: &u32) -> bool {
    *v == 0
}

fn is_zero_u64(v: &u64) -> bool {
    *v == 0
}

impl MagnetResult {
    /// Format `size` in human-readable binary units.
    pub fn format_size(&self) -> String {
        if self.size == 0 {
            return String::new();
        }
        let kb = 1024.0_f64;
        let mb = kb * 1024.0;
        let gb = mb * 1024.0;
        let tb = gb * 1024.0;
        let size = self.size as f64;
        if size >= tb {
            format!("{:.2} TB", size / tb)
        } else if size >= gb {
            format!("{:.2} GB", size / gb)
        } else if size >= mb {
            format!("{:.1} MB", size / mb)
        } else if size >= kb {
            format!("{:.0} KB", size / kb)
        } else {
            format!("{} B", self.size)
        }
    }

    /// Reports whether the result already carries a `magnet:?` URI or link.
    #[allow(dead_code)]
    pub fn has_direct_magnet(&self) -> bool {
        let magnet = self.magnet_uri.trim().to_ascii_lowercase();
        let link = self.link.trim().to_ascii_lowercase();
        magnet.starts_with("magnet:?") || link.starts_with("magnet:?")
    }
}

/// Subtitle track returned by Orbit's subtitle search endpoints.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SubtitleItem {
    pub id: String,
    pub label: String,
    pub language: String,
    pub display: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub file_name: String,
    #[serde(rename = "vtt_url")]
    pub vtt_url: String,
    #[serde(rename = "is_hi")]
    pub is_hi: bool,
}

/// Response from movie and episode subtitle search endpoints.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SubtitleSearchResponse {
    pub enabled: bool,
    #[serde(default, deserialize_with = "null_as_default")]
    pub subtitles: Vec<SubtitleItem>,
}

// ---------------------------------------------------------------------------
// API client
// ---------------------------------------------------------------------------

fn normalize_base_url(raw: &str) -> String {
    let trimmed = raw.trim().trim_end_matches('/');
    if trimmed.is_empty() {
        let env = std::env::var("ORBIT_API_URL").unwrap_or_default();
        let env_trimmed = env.trim().trim_end_matches('/');
        if env_trimmed.is_empty() {
            DEFAULT_BASE_URL.to_string()
        } else {
            env_trimmed.to_string()
        }
    } else {
        trimmed.to_string()
    }
}

fn encode_component(s: &str) -> String {
    urlencoding::encode(s).into_owned()
}

fn encode_query(pairs: &[(&str, String)]) -> String {
    let mut out = String::new();
    for (i, (k, v)) in pairs.iter().enumerate() {
        if i > 0 {
            out.push('&');
        }
        out.push_str(&encode_component(k));
        out.push('=');
        out.push_str(&encode_component(v));
    }
    out
}

fn http_error(status: u16, body: &str) -> anyhow::Error {
    let trimmed = body.trim();
    if !trimmed.is_empty() {
        if let Ok(parsed) = serde_json::from_str::<serde_json::Value>(body) {
            if let Some(msg) = parsed.get("error").and_then(|v| v.as_str()) {
                let msg = msg.trim();
                if !msg.is_empty() {
                    return anyhow!("api error (status {status}): {msg}");
                }
            }
        }
        if !trimmed.is_empty() {
            return anyhow!("api error (status {status}): {trimmed}");
        }
    }
    anyhow!("api error (status {status})")
}

fn build_http_client() -> reqwest::Client {
    let builder = reqwest::Client::builder()
        .connect_timeout(Duration::from_secs(5))
        .timeout(Duration::from_secs(75))
        .pool_idle_timeout(Duration::from_secs(60))
        .pool_max_idle_per_host(16)
        .tcp_keepalive(Duration::from_secs(30))
        .gzip(true)
        .user_agent("orbit-desktop-rs/0.1");
    builder.build().unwrap_or_else(|_| reqwest::Client::new())
}

/// Talks to an Orbit backend HTTP API.
#[derive(Clone)]
pub struct ApiClient {
    base_url: Arc<parking_lot::RwLock<String>>,
    http: reqwest::Client,
}

impl ApiClient {
    pub fn new(base_url: String) -> Self {
        Self {
            base_url: Arc::new(parking_lot::RwLock::new(normalize_base_url(&base_url))),
            http: build_http_client(),
        }
    }

    pub fn set_base_url(&self, url: String) {
        *self.base_url.write() = url.trim().trim_end_matches('/').to_string();
    }

    pub fn base_url(&self) -> String {
        self.base_url.read().clone()
    }

    fn endpoint(&self, path: &str) -> String {
        format!("{}{}", self.base_url(), path)
    }

    async fn get_json<T: DeserializeOwned>(&self, path: &str) -> Result<T> {
        let url = self.endpoint(path);
        let resp = self
            .http
            .get(&url)
            .header(reqwest::header::ACCEPT, "application/json")
            .send()
            .await
            .map_err(|e| {
                crate::diag::error(
                    "api",
                    "http request failed",
                    serde_json::json!({"path": path, "error": e.to_string()}),
                );
                anyhow!("request {path} failed: {e}")
            })?;

        let status = resp.status();
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            let body: String = body.chars().take(MAX_ERROR_BODY_BYTES).collect();
            crate::diag::error(
                "api",
                "http error status",
                serde_json::json!({"path": path, "status": status.as_u16(), "body": body.chars().take(240).collect::<String>()}),
            );
            return Err(http_error(status.as_u16(), &body));
        }

        let text = resp
            .text()
            .await
            .map_err(|e| anyhow!("read response from {path}: {e}"))?;
        serde_json::from_str::<T>(&text).map_err(|e| {
            crate::diag::error(
                "api",
                "json decode failed",
                serde_json::json!({
                    "path": path,
                    "error": e.to_string(),
                    "snippet": text.chars().take(240).collect::<String>(),
                }),
            );
            anyhow!("decode response from {path}: {e}")
        })
    }

    /// Fetch spotlight items, curated shelves, and featured directors.
    pub async fn get_home(&self) -> Result<HomeCatalogResponse> {
        self.get_json("/api/catalog/home").await
    }

    /// Fetch a paginated curated catalog shelf by slug.
    pub async fn get_shelf(&self, slug: &str, page: i32) -> Result<ShelfPayload> {
        let page = if page < 1 { 1 } else { page };
        let path = format!(
            "/api/catalog/shelf/{}?page={}",
            encode_component(slug),
            page
        );
        self.get_json(&path).await
    }

    /// Query `/api/search` for movies, TV shows, people, or all media types.
    pub async fn search(
        &self,
        query: &str,
        media_type: &str,
        page: i32,
    ) -> Result<MultiSearchResponse> {
        let mut pairs: Vec<(&str, String)> = Vec::new();
        if page > 0 {
            pairs.push(("page", page.to_string()));
        }
        pairs.push(("q", query.to_string()));
        if !media_type.is_empty() {
            pairs.push(("type", media_type.to_string()));
        }
        let path = format!("/api/search?{}", encode_query(&pairs));
        self.get_json(&path).await
    }

    /// Fetch a page of featured/discovered directors from `GET /api/directors`.
    pub async fn get_directors(&self, era: &str, page: i32) -> Result<Vec<DirectorCard>> {
        let mut pairs: Vec<(&str, String)> = Vec::new();
        let era = era.trim();
        if !era.is_empty() && era != "all" {
            pairs.push(("era", era.to_string()));
        }
        if page > 1 {
            pairs.push(("page", page.to_string()));
        }
        let path = if pairs.is_empty() {
            "/api/directors".to_string()
        } else {
            format!("/api/directors?{}", encode_query(&pairs))
        };
        let results: Option<Vec<DirectorCard>> = self.get_json(&path).await?;
        Ok(results.unwrap_or_default())
    }

    /// Fetch movie details by TMDB ID.
    pub async fn get_movie(&self, id: i32) -> Result<MovieDetails> {
        self.get_json(&format!("/api/movie/{id}")).await
    }

    /// Fetch TV series details by TMDB ID.
    pub async fn get_tv(&self, id: i32) -> Result<TVDetails> {
        self.get_json(&format!("/api/tv/{id}")).await
    }

    /// Fetch TV season details and episodes.
    pub async fn get_season(&self, id: i32, season: i32) -> Result<SeasonDetails> {
        self.get_json(&format!("/api/tv/{id}/season/{season}"))
            .await
    }

    /// Fetch person biography and grouped filmography.
    pub async fn get_person(&self, id: i32) -> Result<PersonResponse> {
        self.get_json(&format!("/api/person/{id}")).await
    }

    /// Fetch director profile and directed movies.
    pub async fn get_director(&self, id: i32) -> Result<DirectorResponse> {
        self.get_json(&format!("/api/director/{id}")).await
    }

    /// Fetch magnet results for a movie.
    pub async fn get_movie_magnets(&self, id: i32, refresh: bool) -> Result<Vec<MagnetResult>> {
        let mut path = format!("/api/movie/{id}/magnets");
        if refresh {
            path.push_str("?refresh=1");
        }
        let results: Option<Vec<MagnetResult>> = self.get_json(&path).await?;
        Ok(results.unwrap_or_default())
    }

    /// Fetch magnet results for a single TV episode.
    pub async fn get_episode_magnets(
        &self,
        id: i32,
        season: i32,
        ep: i32,
        refresh: bool,
    ) -> Result<Vec<MagnetResult>> {
        let mut path = format!("/api/tv/{id}/season/{season}/episode/{ep}/magnets");
        if refresh {
            path.push_str("?refresh=1");
        }
        let results: Option<Vec<MagnetResult>> = self.get_json(&path).await?;
        Ok(results.unwrap_or_default())
    }

    /// Fetch magnet results for an entire TV season.
    #[allow(dead_code)]
    pub async fn get_season_magnets(
        &self,
        id: i32,
        season: i32,
        refresh: bool,
    ) -> Result<Vec<MagnetResult>> {
        let mut path = format!("/api/tv/{id}/season/{season}/magnets");
        if refresh {
            path.push_str("?refresh=1");
        }
        let results: Option<Vec<MagnetResult>> = self.get_json(&path).await?;
        Ok(results.unwrap_or_default())
    }

    /// Fetch single-season batch pack magnet results.
    pub async fn get_season_pack_magnets(
        &self,
        id: i32,
        season: i32,
        refresh: bool,
    ) -> Result<Vec<MagnetResult>> {
        let mut path = format!("/api/tv/{id}/season/{season}/pack");
        if refresh {
            path.push_str("?refresh=1");
        }
        let results: Option<Vec<MagnetResult>> = self.get_json(&path).await?;
        Ok(results.unwrap_or_default())
    }

    /// Resolve a direct magnet URI or an Orbit `/dl/...` proxy link.
    pub async fn resolve_magnet(&self, link_or_magnet: &str) -> Result<String> {
        let trimmed = link_or_magnet.trim();
        if trimmed.is_empty() {
            return Err(anyhow!("empty magnet or link"));
        }
        if trimmed.to_ascii_lowercase().starts_with("magnet:?") {
            return Ok(trimmed.to_string());
        }
        if !trimmed.starts_with("/dl/") {
            return Err(anyhow!("unsupported link format: {trimmed:?}"));
        }
        let path = format!("/api/resolve-link?url={}", encode_component(trimmed));
        #[derive(Deserialize, Default)]
        #[serde(default)]
        struct ResolveResponse {
            url: String,
            error: String,
        }
        let resp: ResolveResponse = self.get_json(&path).await?;
        if !resp.error.trim().is_empty() {
            return Err(anyhow!("resolve link error: {}", resp.error.trim()));
        }
        let url = resp.url.trim();
        if url.is_empty() {
            return Err(anyhow!("resolve link returned empty url"));
        }
        Ok(url.to_string())
    }

    /// Fetch available subtitle tracks for a movie.
    pub async fn get_movie_subtitles(&self, id: i32) -> Result<SubtitleSearchResponse> {
        self.get_json(&format!("/api/subtitles/movie/{id}")).await
    }

    /// Fetch available subtitle tracks for a TV episode.
    pub async fn get_episode_subtitles(
        &self,
        id: i32,
        season: i32,
        ep: i32,
    ) -> Result<SubtitleSearchResponse> {
        self.get_json(&format!(
            "/api/subtitles/tv/{id}/season/{season}/episode/{ep}"
        ))
        .await
    }

    /// Download a WebVTT subtitle track from a relative Orbit path or absolute
    /// HTTP(S) URL.
    #[allow(dead_code)]
    pub async fn fetch_vtt(&self, vtt_url: &str) -> Result<String> {
        let trimmed = vtt_url.trim();
        if trimmed.is_empty() {
            return Err(anyhow!("empty vtt url"));
        }
        let target = if trimmed.starts_with('/') {
            self.endpoint(trimmed)
        } else if trimmed.starts_with("http://") || trimmed.starts_with("https://") {
            trimmed.to_string()
        } else {
            return Err(anyhow!("unsupported vtt url: {trimmed:?}"));
        };

        let resp = self
            .http
            .get(&target)
            .header(
                reqwest::header::ACCEPT,
                "text/vtt, text/plain;q=0.9, */*;q=0.8",
            )
            .send()
            .await
            .map_err(|e| anyhow!("fetch vtt failed: {e}"))?;

        let status = resp.status();
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(http_error(status.as_u16(), &body));
        }

        let bytes = resp
            .bytes()
            .await
            .map_err(|e| anyhow!("read vtt body: {e}"))?;
        if bytes.len() > MAX_VTT_BODY_BYTES {
            return Err(anyhow!("vtt body too large ({} bytes)", bytes.len()));
        }
        Ok(String::from_utf8_lossy(&bytes).into_owned())
    }
}

// ---------------------------------------------------------------------------
// Memory-lean bounded image cache
// ---------------------------------------------------------------------------

/// Maximum bytes kept in the in-memory RGBA cache (8 MiB; pre-resized `.rgba`
/// files already live in the disk cache / OS page cache for fast reloads).
pub const DEFAULT_IMAGE_CACHE_MAX_BYTES: usize = 8 * 1024 * 1024;

const DISK_FILE_MAGIC_LEN: usize = 8; // width(u32 LE) + height(u32 LE)

fn fnv1a64(bytes: &[u8]) -> u64 {
    let mut hash: u64 = 0xcbf29ce484222325;
    for b in bytes {
        hash ^= *b as u64;
        hash = hash.wrapping_mul(0x100000001b3);
    }
    hash
}

fn decode_and_resize(bytes: &[u8], max_side: u32) -> Option<(u32, u32, Vec<u8>)> {
    let img = image::load_from_memory(bytes).ok()?;
    let (w, h) = (img.width(), img.height());
    if w == 0 || h == 0 {
        return None;
    }
    let longest = w.max(h);
    let img = if max_side > 0 && longest > max_side {
        let scale = max_side as f64 / longest as f64;
        let nw = ((w as f64 * scale).round() as u32).max(1);
        let nh = ((h as f64 * scale).round() as u32).max(1);
        // Triangle is 3-4x faster for thumbnails/stills/small posters while
        // staying crisp; keep the sharper CatmullRom for large assets.
        let filter = if max_side <= 360 {
            image::imageops::FilterType::Triangle
        } else {
            image::imageops::FilterType::CatmullRom
        };
        img.resize(nw, nh, filter)
    } else {
        img
    };
    let rgba = img.to_rgba8();
    let width = rgba.width();
    let height = rgba.height();
    Some((width, height, rgba.into_raw()))
}

/// Converts RGBA8 pixels to Rec.709 luminance grayscale, preserving alpha.
pub fn rgba_to_grayscale(rgba: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(rgba.len());
    for px in rgba.chunks_exact(4) {
        let luma =
            ((54u32 * px[0] as u32 + 183u32 * px[1] as u32 + 19u32 * px[2] as u32) >> 8) as u8;
        out.extend_from_slice(&[luma, luma, luma, px[3]]);
    }
    out
}

#[allow(dead_code)]
fn image_runtime() -> &'static tokio::runtime::Runtime {
    static RT: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
    RT.get_or_init(|| {
        tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .thread_name("orbit-image-cache")
            .enable_all()
            .build()
            .expect("failed to build image cache runtime")
    })
}

struct MemEntry {
    width: u32,
    height: u32,
    rgba: Arc<[u8]>,
    last_used: u64,
}

#[derive(Default)]
struct MemoryCache {
    entries: HashMap<(String, u32), MemEntry>,
    total_bytes: usize,
    tick: u64,
}

impl MemoryCache {
    fn get(&mut self, url: &str, max_side: u32) -> Option<(u32, u32, Arc<[u8]>)> {
        self.tick = self.tick.wrapping_add(1);
        let tick = self.tick;
        let entry = self.entries.get_mut(&(url.to_string(), max_side))?;
        entry.last_used = tick;
        Some((entry.width, entry.height, Arc::clone(&entry.rgba)))
    }

    fn insert(
        &mut self,
        url: &str,
        max_side: u32,
        max_bytes: usize,
        width: u32,
        height: u32,
        rgba: Arc<[u8]>,
    ) {
        let key = (url.to_string(), max_side);
        if let Some(old) = self.entries.remove(&key) {
            self.total_bytes = self.total_bytes.saturating_sub(old.rgba.len());
        }
        let len = rgba.len();
        if len > max_bytes {
            return;
        }
        self.tick = self.tick.wrapping_add(1);
        let tick = self.tick;
        self.total_bytes = self.total_bytes.saturating_add(len);
        self.entries.insert(
            key,
            MemEntry {
                width,
                height,
                rgba,
                last_used: tick,
            },
        );

        while self.total_bytes > max_bytes && !self.entries.is_empty() {
            let lru_key = self
                .entries
                .iter()
                .min_by_key(|(_, entry)| entry.last_used)
                .map(|(key, _)| key.clone());
            let Some(lru_key) = lru_key else {
                break;
            };
            if let Some(removed) = self.entries.remove(&lru_key) {
                self.total_bytes = self.total_bytes.saturating_sub(removed.rgba.len());
            }
        }
    }
}

struct ImageCacheInner {
    client: reqwest::Client,
    disk_dir: PathBuf,
    max_memory_bytes: usize,
    memory: Mutex<MemoryCache>,
}

/// Bounded in-memory LRU image cache backed by an on-disk decoded-image cache.
///
/// Stores decoded RGBA bytes keyed by `(url, max_side)`, ready for
/// `slint::SharedPixelBuffer::<slint::Rgba8Pixel>::clone_from_slice`.
#[derive(Clone)]
pub struct ImageCache {
    inner: Arc<ImageCacheInner>,
}

impl Default for ImageCache {
    fn default() -> Self {
        Self::new()
    }
}

impl ImageCache {
    /// Create a cache with the default 8 MiB memory budget and disk directory
    /// `<cache_dir>/orbit-desktop/images`.
    pub fn new() -> Self {
        let disk_dir = crate::config::default_image_cache_dir();
        Self::with_options(DEFAULT_IMAGE_CACHE_MAX_BYTES, disk_dir)
    }

    /// Create a cache with explicit memory budget and disk directory.
    pub fn with_options(max_memory_bytes: usize, disk_dir: PathBuf) -> Self {
        let client = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(10))
            .timeout(Duration::from_secs(30))
            .pool_idle_timeout(Duration::from_secs(60))
            .pool_max_idle_per_host(8)
            .gzip(true)
            .user_agent("orbit-desktop-rs/0.1")
            .build()
            .unwrap_or_else(|_| reqwest::Client::new());
        Self {
            inner: Arc::new(ImageCacheInner {
                client,
                disk_dir,
                max_memory_bytes,
                memory: Mutex::new(MemoryCache::default()),
            }),
        }
    }

    /// Disk cache directory.
    #[allow(dead_code)]
    pub fn disk_dir(&self) -> &Path {
        &self.inner.disk_dir
    }

    /// Cached memory usage in bytes.
    #[allow(dead_code)]
    pub fn memory_bytes(&self) -> usize {
        self.inner.memory.lock().total_bytes
    }

    /// Drop all in-memory RGBA bytes instantly while keeping the disk cache.
    #[allow(dead_code)]
    pub fn clear_memory(&self) {
        let mut mem = self.inner.memory.lock();
        mem.entries.clear();
        mem.total_bytes = 0;
    }

    fn disk_path(&self, url: &str, max_side: u32) -> PathBuf {
        let hash = fnv1a64(url.as_bytes());
        let name = format!("{:016x}_{:x}_{}.rgba", hash, url.len(), max_side);
        self.inner.disk_dir.join(name)
    }

    fn load_disk(&self, url: &str, max_side: u32) -> Option<(u32, u32, Vec<u8>)> {
        let data = fs::read(self.disk_path(url, max_side)).ok()?;
        if data.len() < DISK_FILE_MAGIC_LEN {
            return None;
        }
        let width = u32::from_le_bytes(data[0..4].try_into().ok()?);
        let height = u32::from_le_bytes(data[4..8].try_into().ok()?);
        let pixel_len = (width as usize)
            .checked_mul(height as usize)?
            .checked_mul(4)?;
        if data.len() != DISK_FILE_MAGIC_LEN + pixel_len {
            return None;
        }
        Some((width, height, data[DISK_FILE_MAGIC_LEN..].to_vec()))
    }

    fn store_disk(&self, url: &str, max_side: u32, width: u32, height: u32, rgba: &[u8]) {
        static TMP: AtomicU64 = AtomicU64::new(0);
        if fs::create_dir_all(&self.inner.disk_dir).is_err() {
            return;
        }
        let path = self.disk_path(url, max_side);
        let tmp = self.inner.disk_dir.join(format!(
            ".tmp-{}-{}-{}.rgba",
            std::process::id(),
            TMP.fetch_add(1, Ordering::Relaxed),
            fnv1a64(url.as_bytes())
        ));
        let mut data = Vec::with_capacity(DISK_FILE_MAGIC_LEN + rgba.len());
        data.extend_from_slice(&width.to_le_bytes());
        data.extend_from_slice(&height.to_le_bytes());
        data.extend_from_slice(rgba);
        if fs::write(&tmp, &data).is_err() {
            let _ = fs::remove_file(&tmp);
            return;
        }
        if fs::rename(&tmp, &path).is_err() {
            let _ = fs::remove_file(&tmp);
        }
    }

    fn insert_memory_arc(
        &self,
        url: &str,
        max_side: u32,
        width: u32,
        height: u32,
        rgba: Arc<[u8]>,
    ) {
        self.inner.memory.lock().insert(
            url,
            max_side,
            self.inner.max_memory_bytes,
            width,
            height,
            rgba,
        );
    }

    #[cfg(test)]
    fn insert_memory(&self, url: &str, max_side: u32, width: u32, height: u32, rgba: Vec<u8>) {
        self.insert_memory_arc(url, max_side, width, height, rgba.into());
    }

    async fn fetch_network(&self, url: &str, max_side: u32) -> Option<(u32, u32, Arc<[u8]>)> {
        let resp = self.inner.client.get(url).send().await.ok()?;
        if !resp.status().is_success() {
            return None;
        }
        let bytes = resp.bytes().await.ok()?;
        let this = self.clone();
        let url_owned = url.to_string();
        let (width, height, rgba) = tokio::task::spawn_blocking(move || {
            let (width, height, rgba) = decode_and_resize(&bytes, max_side)?;
            this.store_disk(&url_owned, max_side, width, height, &rgba);
            Some((width, height, rgba))
        })
        .await
        .ok()
        .flatten()?;
        let rgba: Arc<[u8]> = rgba.into();
        self.insert_memory_arc(url, max_side, width, height, Arc::clone(&rgba));
        Some((width, height, rgba))
    }

    /// Fetch, decode, and downscale an image, returning shared `Arc` bytes.
    /// Checks memory, then disk, then downloads over HTTP.
    pub async fn fetch_resized_arc_async(
        &self,
        url: &str,
        max_side: u32,
    ) -> Option<(u32, u32, Arc<[u8]>)> {
        let url = url.trim();
        if url.is_empty() {
            return None;
        }
        let max_side = max_side.max(1);
        if let Some(hit) = self.inner.memory.lock().get(url, max_side) {
            return Some(hit);
        }
        let this = self.clone();
        let url_owned = url.to_string();
        if let Some((width, height, rgba)) =
            tokio::task::spawn_blocking(move || this.load_disk(&url_owned, max_side))
                .await
                .ok()
                .flatten()
        {
            let rgba: Arc<[u8]> = rgba.into();
            self.insert_memory_arc(url, max_side, width, height, Arc::clone(&rgba));
            return Some((width, height, rgba));
        }
        self.fetch_network(url, max_side).await
    }

    /// Fetch, decode, and downscale an image. Checks memory, then disk, then
    /// downloads over HTTP. Returns `(width, height, rgba_bytes)`.
    #[allow(dead_code)]
    pub async fn fetch_resized_async(
        &self,
        url: &str,
        max_side: u32,
    ) -> Option<(u32, u32, Vec<u8>)> {
        self.fetch_resized_arc_async(url, max_side)
            .await
            .map(|(width, height, rgba)| (width, height, rgba.to_vec()))
    }

    /// Blocking variant of [`fetch_resized_async`].
    ///
    /// Safe to call from UI threads (including inside another Tokio runtime):
    /// all disk, HTTP, and decode work runs on a dedicated image-cache runtime.
    #[allow(dead_code)]
    pub fn fetch_resized(&self, url: &str, max_side: u32) -> Option<(u32, u32, Vec<u8>)> {
        let url = url.trim();
        if url.is_empty() {
            return None;
        }
        let max_side = max_side.max(1);
        if let Some((width, height, rgba)) = self.inner.memory.lock().get(url, max_side) {
            return Some((width, height, rgba.to_vec()));
        }

        let this = self.clone();
        let url_owned = url.to_string();
        let (tx, rx) = std::sync::mpsc::sync_channel(1);
        image_runtime().spawn(async move {
            let result = this.fetch_resized_arc_async(&url_owned, max_side).await;
            let _ = tx.send(result);
        });
        rx.recv()
            .ok()
            .flatten()
            .map(|(width, height, rgba)| (width, height, rgba.to_vec()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn image_url_helpers_match_go() {
        assert_eq!(
            poster_url("/abc.jpg", ""),
            "https://image.tmdb.org/t/p/w342/abc.jpg"
        );
        assert_eq!(
            poster_url("abc.jpg", "w500"),
            "https://image.tmdb.org/t/p/w500/abc.jpg"
        );
        assert_eq!(poster_url("   ", ""), "");
        assert_eq!(
            backdrop_url("/b.jpg", ""),
            "https://image.tmdb.org/t/p/w1280/b.jpg"
        );
        assert_eq!(
            profile_url("/p.jpg", ""),
            "https://image.tmdb.org/t/p/w185/p.jpg"
        );
    }

    #[test]
    fn search_result_helpers() {
        let mut r = SearchResult {
            title: "Movie".into(),
            release_date: "2020-05-01".into(),
            ..Default::default()
        };
        assert_eq!(r.display_title(), "Movie");
        assert_eq!(r.display_year(), "2020");
        r.title.clear();
        r.name = "Show".into();
        assert_eq!(r.display_title(), "Show");
        r.release_date.clear();
        r.first_air_date = "2019-01-02".into();
        assert_eq!(r.display_year(), "2019");
    }

    #[test]
    fn deserialize_home_catalog() {
        let json = r#"{
            "spotlight": [{
                "id": 1,
                "media_type": "movie",
                "title": "Test",
                "overview": "Plot",
                "backdrop_path": "/b.jpg",
                "release_date": "2020-01-01",
                "vote_average": 8.1,
                "trailer_key": "abc"
            }],
            "shelves": [{
                "slug": "trending",
                "title": "Trending",
                "media_type": "movie",
                "page": 1,
                "total_pages": 3,
                "items": [{"id": 2, "title": "Item", "media_type": "movie"}]
            }],
            "directors": [{
                "id": 3,
                "name": "Dir",
                "known_for": "Films",
                "profile_path": "/p.jpg",
                "backdrop_path": "/d.jpg",
                "film_count": 5
            }]
        }"#;
        let home: HomeCatalogResponse = serde_json::from_str(json).unwrap();
        assert_eq!(home.spotlight.len(), 1);
        assert_eq!(home.spotlight[0].trailer_key, "abc");
        assert_eq!(home.shelves[0].items[0].display_title(), "Item");
        assert_eq!(home.directors[0].film_count, 5);
    }

    #[test]
    fn deserialize_movie_and_director() {
        let json = r#"{
            "id": 10,
            "title": "Film",
            "credits": {"cast": [], "crew": [
                {"id": 1, "name": "A", "job": "Writer", "department": "Writing", "profile_path": ""},
                {"id": 2, "name": "B", "job": "Director", "department": "Directing", "profile_path": "/x.jpg"}
            ]}
        }"#;
        let movie: MovieDetails = serde_json::from_str(json).unwrap();
        let director = movie.director().unwrap();
        assert_eq!(director.name, "B");

        let empty = MovieDetails::default();
        assert!(empty.director().is_none());
    }

    #[test]
    fn deserialize_magnet_and_subtitles() {
        let json = r#"[
            {"id":"1","info_hash":"ABC","title":"Movie 1080p","quality":"1080p","seeders":42,"peers":5,"size":2147483648,"link":"magnet:?xt=..."}
        ]"#;
        let magnets: Vec<MagnetResult> = serde_json::from_str(json).unwrap();
        assert_eq!(magnets.len(), 1);
        assert_eq!(magnets[0].seeders, 42);
        assert!(magnets[0].has_direct_magnet());
        assert_eq!(magnets[0].format_size(), "2.00 GB");

        let sub: SubtitleSearchResponse = serde_json::from_str(
            r#"{"enabled":true,"subtitles":[{"id":"s1","label":"English","language":"en","display":"English","vtt_url":"/api/subtitles/vtt?id=s1","is_hi":false}]}"#,
        )
        .unwrap();
        assert!(sub.enabled);
        assert_eq!(sub.subtitles[0].vtt_url, "/api/subtitles/vtt?id=s1");
    }

    #[test]
    fn encode_query_orders_and_escapes() {
        let q = encode_query(&[
            ("page", "2".into()),
            ("q", "The Matrix".into()),
            ("type", "movie".into()),
        ]);
        assert_eq!(q, "page=2&q=The%20Matrix&type=movie");
    }

    #[test]
    fn decode_and_resize_downscales() {
        let img = image::RgbaImage::from_pixel(100, 50, image::Rgba([10, 20, 30, 255]));
        let mut cursor = std::io::Cursor::new(Vec::new());
        image::DynamicImage::ImageRgba8(img)
            .write_to(&mut cursor, image::ImageFormat::Png)
            .unwrap();
        let (w, h, rgba) = decode_and_resize(cursor.get_ref(), 50).unwrap();
        assert_eq!((w, h), (50, 25));
        assert_eq!(rgba.len(), 50 * 25 * 4);
        assert_eq!(&rgba[0..4], &[10, 20, 30, 255]);

        // No upscale when already smaller.
        let (w, h, rgba) = decode_and_resize(cursor.get_ref(), 500).unwrap();
        assert_eq!((w, h), (100, 50));
        assert_eq!(rgba.len(), 100 * 50 * 4);
    }

    #[test]
    fn image_cache_memory_lru_and_clear() {
        let n = std::process::id();
        let dir = std::env::temp_dir().join(format!("orbit-image-test-{n}"));
        let cache = ImageCache::with_options(16, dir.clone());
        assert_eq!(cache.memory_bytes(), 0);

        cache.insert_memory("u1", 32, 1, 1, vec![1; 8]);
        cache.insert_memory("u2", 32, 1, 1, vec![2; 8]);
        assert_eq!(cache.memory_bytes(), 16);

        // Touch u1 so u2 becomes LRU.
        assert!(cache.inner.memory.lock().get("u1", 32).is_some());
        cache.insert_memory("u3", 32, 1, 1, vec![3; 8]);
        assert_eq!(cache.memory_bytes(), 16);
        assert!(cache.inner.memory.lock().get("u2", 32).is_none());
        assert!(cache.inner.memory.lock().get("u1", 32).is_some());

        cache.clear_memory();
        assert_eq!(cache.memory_bytes(), 0);
        assert!(cache.inner.memory.lock().get("u1", 32).is_none());
        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn image_cache_disk_round_trip() {
        let n = std::process::id();
        let dir = std::env::temp_dir().join(format!("orbit-image-disk-test-{n}"));
        let cache = ImageCache::with_options(1024, dir.clone());
        let rgba = vec![7u8; 2 * 2 * 4];
        cache.store_disk("https://example.test/a.jpg", 64, 2, 2, &rgba);
        let loaded = cache.load_disk("https://example.test/a.jpg", 64).unwrap();
        assert_eq!(loaded, (2, 2, rgba));
        assert!(cache.load_disk("https://example.test/a.jpg", 128).is_none());
        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn related_movies_ranks_by_genre_and_dedupes() {
        let mv: MovieDetails = serde_json::from_str(
            r#"{
                "id": 100,
                "title": "Origin",
                "genres": [{"id": 18, "name": "Drama"}, {"id": 53, "name": "Thriller"}],
                "recommendations": {"results": [
                    {"id": 100, "title": "Self", "poster_path": "/self.jpg", "genre_ids": [18, 53], "vote_average": 9.0, "vote_count": 500},
                    {"id": 2, "title": "OffGenre", "poster_path": "/off.jpg", "genre_ids": [35], "vote_average": 8.5, "vote_count": 500},
                    {"id": 3, "title": "OneGenre", "poster_path": "/one.jpg", "genre_ids": [18], "vote_average": 7.5, "vote_count": 200}
                ]},
                "similar": {"results": [
                    {"id": 4, "title": "TwoGenres", "poster_path": "/two.jpg", "genre_ids": [18, 53], "vote_average": 7.9, "vote_count": 300},
                    {"id": 3, "title": "OneGenreDup", "poster_path": "/one.jpg", "genre_ids": [18], "vote_average": 7.5, "vote_count": 200},
                    {"id": 5, "title": "NoPoster", "poster_path": "", "genre_ids": [18, 53], "vote_average": 9.0, "vote_count": 500}
                ]}
            }"#,
        )
        .unwrap();
        let rel = mv.related_movies(10);
        let ids: Vec<i32> = rel.iter().map(|r| r.id).collect();
        assert_eq!(ids, vec![4, 3, 2]);
        assert!(rel.iter().all(|r| r.media_type == "movie"));
    }

    #[test]
    fn search_deserializes_null_genre_ids_and_lists() {
        let resp: MultiSearchResponse = serde_json::from_str(
            r#"{
                "page": 1,
                "total_pages": 1,
                "total_results": 2,
                "results": [
                    {"id": 603, "media_type": "movie", "title": "The Matrix", "genre_ids": [28, 878]},
                    {"id": 6384, "media_type": "person", "name": "Keanu Reeves", "genre_ids": null, "known_for": null}
                ]
            }"#,
        )
        .unwrap();
        assert_eq!(resp.results.len(), 2);
        assert_eq!(resp.results[0].genre_ids, vec![28, 878]);
        assert!(resp.results[1].genre_ids.is_empty());
        assert!(resp.results[1].known_for.is_empty());
    }

    #[test]
    fn rgba_to_grayscale_converts_rec709_and_preserves_alpha() {
        let src = [
            255, 0, 0, 200,   // pure red -> (54 * 255) >> 8 = 53
            0, 255, 0, 128,   // pure green -> (183 * 255) >> 8 = 182
            0, 0, 255, 64,    // pure blue -> (19 * 255) >> 8 = 18
            255, 255, 255, 0, // white -> 255, alpha 0
            0, 0, 0, 255,     // black -> 0, alpha 255
        ];
        let out = rgba_to_grayscale(&src);
        assert_eq!(
            out,
            vec![
                53, 53, 53, 200,
                182, 182, 182, 128,
                18, 18, 18, 64,
                255, 255, 255, 0,
                0, 0, 0, 255,
            ]
        );
        assert!(rgba_to_grayscale(&[]).is_empty());
    }
}
