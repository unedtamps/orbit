//! Torrent source ranking, deduplication, and failover planner.
//!
//! Exact Rust port of `desktop/internal/ui/sources.go`.

use std::cmp::Ordering;
use std::collections::{HashMap, HashSet};

use crate::api::MagnetResult;

/// YouTube-style resolution picker order.
pub const QUALITY_DISPLAY_ORDER: &[&str] = &["4K", "1080p", "720p", "480p", "SD"];

/// Automatic initial selection order: always prefer 1080p first, then fall back.
pub const QUALITY_DEFAULT_ORDER: &[&str] = &["1080p", "720p", "4K", "480p", "SD"];

/// A source within a quality bucket, with its stable index and dedup key.
#[derive(Debug, Clone, PartialEq)]
pub struct SourceCandidate {
    pub quality: String,
    pub index: usize,
    pub key: String,
    pub magnet: MagnetResult,
}

/// Raw backend releases organized into resolution buckets, tracking working
/// and failed sources across quality switches and failovers.
#[derive(Debug, Clone, Default)]
pub struct SourcePlan {
    groups: HashMap<String, Vec<MagnetResult>>,
    qualities: Vec<String>,
    working_key: HashMap<String, String>,
    failed_keys: HashSet<String>,
}

/// Maps raw quality/title strings into clean streaming labels.
pub fn normalize_quality(quality: &str, title: &str) -> &'static str {
    let combined = format!(
        "{} {}",
        quality.trim().to_uppercase(),
        title.trim().to_uppercase()
    );
    if combined.contains("2160") || combined.contains("4K") || combined.contains("UHD") {
        "4K"
    } else if combined.contains("1080") || combined.contains("FHD") {
        "1080p"
    } else if combined.contains("720") {
        "720p"
    } else if combined.contains("480") || combined.contains("576") {
        "480p"
    } else {
        "SD"
    }
}

/// Stable deduplication key for a magnet result.
pub fn candidate_key(m: &MagnetResult) -> String {
    let info_hash = m.info_hash.trim().to_ascii_lowercase();
    if !info_hash.is_empty() {
        return format!("ih:{info_hash}");
    }
    let magnet_uri = m.magnet_uri.trim();
    if !magnet_uri.is_empty() {
        return format!("mag:{magnet_uri}");
    }
    let link = m.link.trim();
    if !link.is_empty() {
        return format!("lnk:{link}");
    }
    format!("title:{}", m.title)
}

fn is_multi_episode_pack(pack_type: &str) -> bool {
    pack_type.eq_ignore_ascii_case("season")
        || pack_type.eq_ignore_ascii_case("batch")
        || pack_type.eq_ignore_ascii_case("series")
}

fn is_cam_release(title: &str) -> bool {
    let upper = format!(" {} ", title.to_uppercase());
    let mut norm = String::with_capacity(upper.len());
    for ch in upper.chars() {
        match ch {
            '.' | '_' | '-' | '[' | ']' | '(' | ')' => norm.push(' '),
            other => norm.push(other),
        }
    }
    const CAM_TOKENS: &[&str] = &[
        " CAM ",
        " CAMRIP ",
        " HDCAM ",
        " HDTS ",
        " TELESYNC ",
        " TS ",
        " TC ",
        " TELECINE ",
    ];
    CAM_TOKENS.iter().any(|tok| norm.contains(tok))
}

/// Classifies a candidate into 4 streaming tiers (1 = best):
///
/// - Tier 1: Sweet spot (> 15 seeders, compact streamable size above fake/sample floor)
/// - Tier 2: Healthy mid-size (> 15 seeders, moderate bitrate or unknown size)
/// - Tier 3: Large high-bitrate / remux (> 15 seeders, > Tier 2 cap)
/// - Tier 4: Low seeders (<= 15) or suspiciously tiny sample/fake files
fn source_stream_tier(quality: &str, m: &MagnetResult) -> i32 {
    if m.seeders <= 15 {
        return 4;
    }
    if m.size == 0 {
        return 2;
    }

    const MIB: u64 = 1 << 20;
    const GIB: u64 = 1 << 30;

    if is_multi_episode_pack(&m.pack_type) {
        return if m.size <= 25 * GIB {
            1
        } else if m.size <= 60 * GIB {
            2
        } else {
            3
        };
    }

    match quality {
        "1080p" => {
            if m.size < 300 * MIB {
                4
            } else if m.size <= 2 * GIB + 512 * MIB {
                1
            } else if m.size <= 4 * GIB + 512 * MIB {
                2
            } else {
                3
            }
        }
        "720p" => {
            if m.size < 150 * MIB {
                4
            } else if m.size <= GIB + 102 * MIB {
                1
            } else if m.size <= 2 * GIB + 512 * MIB {
                2
            } else {
                3
            }
        }
        "4K" => {
            if m.size < GIB {
                4
            } else if m.size <= 8 * GIB {
                1
            } else if m.size <= 16 * GIB {
                2
            } else {
                3
            }
        }
        _ => {
            if m.size < 100 * MIB {
                4
            } else if m.size <= GIB + 512 * MIB {
                1
            } else {
                2
            }
        }
    }
}

fn compare_candidates(quality: &str, a: &MagnetResult, b: &MagnetResult) -> Ordering {
    let ta = source_stream_tier(quality, a);
    let tb = source_stream_tier(quality, b);
    if ta != tb {
        return ta.cmp(&tb);
    }

    if ta == 1 {
        // Within the Tier 1 sweet spot, prefer clean rips over CAM/TS.
        let a_cam = is_cam_release(&a.title);
        let b_cam = is_cam_release(&b.title);
        if a_cam != b_cam {
            return if !a_cam {
                Ordering::Less
            } else {
                Ordering::Greater
            };
        }
        // Once a source has plenty of seeders (>= 30), smaller size starts
        // faster and streams with far less buffering than a larger file.
        let a_plenty = a.seeders >= 30;
        let b_plenty = b.seeders >= 30;
        if a_plenty != b_plenty {
            return if a_plenty {
                Ordering::Less
            } else {
                Ordering::Greater
            };
        }
        if a_plenty && b_plenty && a.size > 0 && b.size > 0 && a.size != b.size {
            return a.size.cmp(&b.size);
        }
    }

    if a.seeders != b.seeders {
        return b.seeders.cmp(&a.seeders);
    }
    if a.peers != b.peers {
        return b.peers.cmp(&a.peers);
    }
    // Prefer non-zero moderate file sizes for faster startup when seeds tie.
    if a.size > 0 && b.size > 0 && a.size != b.size {
        return a.size.cmp(&b.size);
    }
    a.title.cmp(&b.title)
}

/// Deduplicates, buckets by resolution, and sorts every bucket by tier, then
/// seeders desc, peers desc, and streaming-friendly size.
pub fn build_source_plan(results: &[MagnetResult]) -> SourcePlan {
    let mut plan = SourcePlan::default();
    let mut seen: HashSet<String> = HashSet::with_capacity(results.len());

    for m in results {
        if m.magnet_uri.trim().is_empty() && m.link.trim().is_empty() {
            continue;
        }
        let key = candidate_key(m);
        if !seen.insert(key) {
            continue;
        }
        let quality = normalize_quality(&m.quality, &m.title);
        plan.groups
            .entry(quality.to_string())
            .or_default()
            .push(m.clone());
    }

    for &quality in QUALITY_DISPLAY_ORDER {
        let Some(items) = plan.groups.get_mut(quality) else {
            continue;
        };
        if items.is_empty() {
            continue;
        }
        items.sort_by(|a, b| compare_candidates(quality, a, b));
        plan.qualities.push(quality.to_string());
    }

    // Any quality outside the display order (shouldn't happen) is appended.
    for (quality, items) in &plan.groups {
        if !items.is_empty() && !plan.qualities.iter().any(|q| q == quality) {
            plan.qualities.push(quality.clone());
        }
    }

    plan
}

fn make_candidate(quality: &str, index: usize, m: &MagnetResult) -> SourceCandidate {
    SourceCandidate {
        quality: quality.to_string(),
        index,
        key: candidate_key(m),
        magnet: m.clone(),
    }
}

impl SourcePlan {
    /// Resolution tiers in picker order.
    #[allow(dead_code)]
    pub fn qualities(&self) -> &[String] {
        &self.qualities
    }

    /// All candidates in a quality tier in stable order (highest seeders first).
    pub fn candidates_for_quality(&self, quality: &str) -> Vec<SourceCandidate> {
        if quality.is_empty() {
            return Vec::new();
        }
        let Some(items) = self.groups.get(quality) else {
            return Vec::new();
        };
        items
            .iter()
            .enumerate()
            .map(|(idx, m)| make_candidate(quality, idx, m))
            .collect()
    }

    /// Resolution tiers that still have at least one non-failed candidate.
    pub fn available_qualities(&self) -> Vec<String> {
        let mut out = Vec::new();
        for quality in &self.qualities {
            if let Some(items) = self.groups.get(quality) {
                if items
                    .iter()
                    .any(|m| !self.failed_keys.contains(&candidate_key(m)))
                {
                    out.push(quality.clone());
                }
            }
        }
        out
    }

    /// 1080p when available, otherwise the best fallback tier.
    pub fn default_quality(&self) -> String {
        if self.qualities.is_empty() {
            return String::new();
        }
        for &q in QUALITY_DEFAULT_ORDER {
            if self.groups.get(q).map(|v| !v.is_empty()).unwrap_or(false) {
                return q.to_string();
            }
        }
        self.qualities[0].clone()
    }

    /// Remembers the candidate that successfully started playing for its
    /// quality tier so switching back reconnects to it immediately.
    pub fn mark_working(&mut self, cand: &SourceCandidate) {
        if cand.key.is_empty() {
            return;
        }
        self.working_key
            .insert(cand.quality.clone(), cand.key.clone());
        self.failed_keys.remove(&cand.key);
    }

    /// Excludes a dead/unreachable candidate from subsequent retries.
    pub fn mark_failed(&mut self, cand: &SourceCandidate) {
        if cand.key.is_empty() {
            return;
        }
        self.failed_keys.insert(cand.key.clone());
        if self.working_key.get(&cand.quality).map(String::as_str) == Some(cand.key.as_str()) {
            self.working_key.remove(&cand.quality);
        }
    }

    /// Reports whether a candidate key previously failed to connect.
    pub fn is_failed(&self, key: &str) -> bool {
        if key.is_empty() {
            return false;
        }
        self.failed_keys.contains(key)
    }

    /// 1-based position and total server count for `key` inside `quality`
    /// (e.g. `(2, 5)` for "Server 2/5"). Returns `(0, total)` if not found.
    pub fn server_number(&self, quality: &str, key: &str) -> (usize, usize) {
        if quality.is_empty() {
            return (0, 0);
        }
        let Some(items) = self.groups.get(quality) else {
            return (0, 0);
        };
        let total = items.len();
        for (idx, m) in items.iter().enumerate() {
            if candidate_key(m) == key {
                return (idx + 1, total);
            }
        }
        (0, total)
    }

    /// Ordered failover sequence for `preferred_quality`.
    ///
    /// Previously-working sources for a tier come first, followed by remaining
    /// highest-seeded non-failed sources. When `allow_fallback` is true, it
    /// cascades through other resolution tiers in default order.
    pub fn queue(&self, preferred_quality: &str, allow_fallback: bool) -> Vec<SourceCandidate> {
        if self.qualities.is_empty() {
            return Vec::new();
        }

        let mut tier_order: Vec<String> = Vec::new();
        let mut added: HashSet<String> = HashSet::new();

        if !preferred_quality.is_empty()
            && self
                .groups
                .get(preferred_quality)
                .map(|v| !v.is_empty())
                .unwrap_or(false)
        {
            tier_order.push(preferred_quality.to_string());
            added.insert(preferred_quality.to_string());
        }

        if allow_fallback {
            for &q in QUALITY_DEFAULT_ORDER {
                if !added.contains(q) && self.groups.get(q).map(|v| !v.is_empty()).unwrap_or(false)
                {
                    tier_order.push(q.to_string());
                    added.insert(q.to_string());
                }
            }
            for q in &self.qualities {
                if !added.contains(q) && self.groups.get(q).map(|v| !v.is_empty()).unwrap_or(false)
                {
                    tier_order.push(q.clone());
                    added.insert(q.clone());
                }
            }
        }

        let mut queue = Vec::new();
        for quality in tier_order {
            let Some(items) = self.groups.get(&quality) else {
                continue;
            };
            let work_key = self.working_key.get(&quality).cloned().unwrap_or_default();

            // First: previously-proven working source for this quality tier.
            if !work_key.is_empty() && !self.failed_keys.contains(&work_key) {
                for (idx, m) in items.iter().enumerate() {
                    let k = candidate_key(m);
                    if k == work_key {
                        queue.push(make_candidate(&quality, idx, m));
                        break;
                    }
                }
            }

            // Next: all remaining highest-seeded sources that haven't failed.
            for (idx, m) in items.iter().enumerate() {
                let k = candidate_key(m);
                if k == work_key || self.failed_keys.contains(&k) {
                    continue;
                }
                queue.push(make_candidate(&quality, idx, m));
            }
        }
        queue
    }

    /// Builds a failover queue for `quality` starting with `target_key` (even
    /// if previously marked failed, since the user picked it explicitly),
    /// followed by remaining non-failed candidates in the same quality.
    pub fn queue_from_candidate(
        &mut self,
        quality: &str,
        target_key: &str,
    ) -> Vec<SourceCandidate> {
        if quality.is_empty() {
            return Vec::new();
        }
        let Some(items) = self.groups.get(quality) else {
            return Vec::new();
        };
        if items.is_empty() {
            return Vec::new();
        }

        self.failed_keys.remove(target_key);

        let mut queue = Vec::new();
        let mut target_idx: Option<usize> = None;
        for (idx, m) in items.iter().enumerate() {
            if candidate_key(m) == target_key {
                target_idx = Some(idx);
                queue.push(SourceCandidate {
                    quality: quality.to_string(),
                    index: idx,
                    key: target_key.to_string(),
                    magnet: m.clone(),
                });
                break;
            }
        }
        let Some(target_idx) = target_idx else {
            return self.queue(quality, false);
        };

        let count = items.len();
        for offset in 1..count {
            let idx = (target_idx + offset) % count;
            let m = &items[idx];
            let k = candidate_key(m);
            if self.failed_keys.contains(&k) {
                continue;
            }
            queue.push(make_candidate(quality, idx, m));
        }
        queue
    }

    /// Picks the next server in the same quality tier after `current_key`,
    /// preferring non-failed sources and wrapping around if needed.
    pub fn next_candidate(&self, quality: &str, current_key: &str) -> Option<SourceCandidate> {
        if quality.is_empty() {
            return None;
        }
        let items = self.groups.get(quality)?;
        if items.len() < 2 {
            return None;
        }

        let mut cur_idx: Option<usize> = None;
        for (idx, m) in items.iter().enumerate() {
            if candidate_key(m) == current_key {
                cur_idx = Some(idx);
                break;
            }
        }
        let cur_idx = cur_idx.unwrap_or(0);

        // First pass: next non-failed server in the same quality.
        let count = items.len();
        for offset in 1..count {
            let idx = (cur_idx + offset) % count;
            let m = &items[idx];
            let k = candidate_key(m);
            if !self.failed_keys.contains(&k) {
                return Some(make_candidate(quality, idx, m));
            }
        }
        // Second pass: wrap to the next server even if previously failed so
        // the user can always manually retry another server.
        let idx = (cur_idx + 1) % count;
        let m = &items[idx];
        Some(make_candidate(quality, idx, m))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn magnet(
        info_hash: &str,
        title: &str,
        quality: &str,
        seeders: u32,
        peers: u32,
        size: u64,
    ) -> MagnetResult {
        MagnetResult {
            info_hash: info_hash.to_string(),
            title: title.to_string(),
            quality: quality.to_string(),
            seeders,
            peers,
            size,
            magnet_uri: format!("magnet:?xt=urn:btih:{info_hash}"),
            ..Default::default()
        }
    }

    #[test]
    fn normalize_quality_labels() {
        assert_eq!(normalize_quality("2160p", ""), "4K");
        assert_eq!(normalize_quality("", "Movie 4K HDR"), "4K");
        assert_eq!(normalize_quality("", "Movie UHD"), "4K");
        assert_eq!(normalize_quality("1080p", ""), "1080p");
        assert_eq!(normalize_quality("", "Movie FHD"), "1080p");
        assert_eq!(normalize_quality("720p", ""), "720p");
        assert_eq!(normalize_quality("480p", ""), "480p");
        assert_eq!(normalize_quality("", "Movie 576p"), "480p");
        assert_eq!(normalize_quality("", "Movie"), "SD");
        assert_eq!(normalize_quality("  1080P ", "  Foo  "), "1080p");
    }

    #[test]
    fn deduplicates_and_skips_empty_links() {
        let results = vec![
            magnet("ABC", "Film 1080p", "1080p", 100, 10, 2 << 30),
            magnet("abc", "Film 1080p duplicate", "1080p", 90, 5, 2 << 30),
            MagnetResult {
                title: "No link".into(),
                quality: "1080p".into(),
                ..Default::default()
            },
            MagnetResult {
                title: "Magnet only".into(),
                quality: "720p".into(),
                seeders: 20,
                size: 900 << 20,
                magnet_uri: "magnet:?xt=urn:btih:XYZ".into(),
                ..Default::default()
            },
        ];
        let plan = build_source_plan(&results);
        let c1080 = plan.candidates_for_quality("1080p");
        assert_eq!(c1080.len(), 1);
        assert_eq!(c1080[0].magnet.seeders, 100);
        assert_eq!(plan.candidates_for_quality("720p").len(), 1);
        assert_eq!(plan.qualities(), &["1080p".to_string(), "720p".to_string()]);
    }

    #[test]
    fn tier_sorting_prefers_sweet_spot_and_smaller() {
        let results = vec![
            magnet("low", "Film 1080p LOW", "1080p", 10, 1, 2 << 30), // Tier 4 low seeders
            magnet("cam", "Film 1080p CAM", "1080p", 100, 20, 1 << 30), // Tier 1 but CAM
            magnet("big", "Film 1080p BIG", "1080p", 60, 10, 2_400_000_000), // Tier 1, plenty, large
            magnet("small", "Film 1080p SMALL", "1080p", 35, 5, 1_500_000_000), // Tier 1, plenty, small
            magnet("mid", "Film 1080p MID", "1080p", 50, 10, 2_000_000_000),    // Tier 1, plenty
            magnet("huge", "Film 1080p HUGE", "1080p", 80, 20, 9 << 30),        // Tier 3
            magnet("unknown", "Film 1080p UNKNOWN", "1080p", 40, 10, 0),        // Tier 2
            magnet("tiny", "Film 1080p TINY", "1080p", 100, 10, 100 << 20),     // Tier 4 tiny
        ];
        let plan = build_source_plan(&results);
        let cands = plan.candidates_for_quality("1080p");
        let ordered: Vec<&str> = cands.iter().map(|c| c.magnet.info_hash.as_str()).collect();
        // Tier 1 non-CAM plenty sorted by smaller size; CAM is still Tier 1 and
        // non-CAM comes first; then Tier 2 unknown, Tier 3 huge, then Tier 4
        // ordered by seeders desc.
        assert_eq!(
            ordered,
            vec![
                "small", "mid", "big", "cam", "unknown", "huge", "tiny", "low"
            ]
        );
    }

    #[test]
    fn tier1_prefers_plenty_seeders_then_seeders() {
        let results = vec![
            // Both tier 1, one with >= 30 seeders wins over higher seeder count?
            magnet("fewer", "Film 1080p A", "1080p", 25, 5, 1_500_000_000),
            magnet("plenty", "Film 1080p B", "1080p", 40, 5, 1_500_000_000),
            magnet("plenty2", "Film 1080p C", "1080p", 200, 5, 1_500_000_000),
        ];
        let plan = build_source_plan(&results);
        let cands = plan.candidates_for_quality("1080p");
        let ordered: Vec<&str> = cands.iter().map(|c| c.magnet.info_hash.as_str()).collect();
        // plenty & plenty2 both >=30 and same size -> seeders desc, then fewer.
        assert_eq!(ordered, vec!["plenty2", "plenty", "fewer"]);
    }

    #[test]
    fn default_quality_and_available_qualities() {
        let results = vec![
            magnet("a", "Film", "720p", 20, 1, 900 << 20),
            magnet("b", "Film", "SD", 20, 1, 600 << 20),
        ];
        let mut plan = build_source_plan(&results);
        assert_eq!(plan.default_quality(), "720p");
        assert_eq!(plan.available_qualities(), vec!["720p", "SD"]);

        let c = plan.candidates_for_quality("720p").remove(0);
        plan.mark_failed(&c);
        assert_eq!(plan.available_qualities(), vec!["SD"]);
        assert!(plan.is_failed(&c.key));
        assert_eq!(plan.server_number("720p", &c.key), (1, 1));
        assert_eq!(plan.server_number("720p", "missing"), (0, 1));

        let fallback = plan.queue("720p", true);
        assert_eq!(fallback.len(), 1);
        assert_eq!(fallback[0].quality, "SD");

        // Without fallback, failed tier yields nothing.
        assert!(plan.queue("720p", false).is_empty());
    }

    #[test]
    fn working_source_comes_first_and_failover_wraps() {
        let results = vec![
            magnet("s1", "Film A", "1080p", 100, 10, 1_500_000_000),
            magnet("s2", "Film B", "1080p", 90, 10, 1_500_000_000),
            magnet("s3", "Film C", "1080p", 80, 10, 1_500_000_000),
        ];
        let mut plan = build_source_plan(&results);
        let cands = plan.candidates_for_quality("1080p");
        assert_eq!(cands[0].key, "ih:s1");
        assert_eq!(plan.server_number("1080p", "ih:s3"), (3, 3));

        plan.mark_working(&cands[2]);
        let queue = plan.queue("1080p", false);
        assert_eq!(queue[0].key, "ih:s3");
        assert_eq!(queue[1].key, "ih:s1");

        plan.mark_failed(&cands[0]);
        let queue = plan.queue("1080p", false);
        assert_eq!(queue.len(), 2);
        assert!(queue.iter().all(|c| c.key != "ih:s1"));

        // next_candidate skips failed and wraps.
        let next = plan.next_candidate("1080p", "ih:s3").unwrap();
        assert_eq!(next.key, "ih:s2");
        let next = plan.next_candidate("1080p", "ih:s2").unwrap();
        assert_eq!(next.key, "ih:s3");

        // queue_from_candidate starts with explicitly chosen failed key.
        let q = plan.queue_from_candidate("1080p", "ih:s1");
        assert_eq!(q[0].key, "ih:s1");
        assert_eq!(q.len(), 3);

        plan.mark_working(&cands[0]);
        assert!(!plan.is_failed("ih:s1"));
        assert_eq!(plan.queue("1080p", false)[0].key, "ih:s1");
    }

    #[test]
    fn multi_episode_pack_tiering() {
        let mut m = magnet("pack", "Show S01", "1080p", 50, 5, 20 << 30);
        m.pack_type = "season".into();
        assert_eq!(source_stream_tier("1080p", &m), 1);
        m.size = 50 << 30;
        assert_eq!(source_stream_tier("1080p", &m), 2);
        m.size = 70 << 30;
        assert_eq!(source_stream_tier("1080p", &m), 3);
    }

    #[test]
    fn cam_detection() {
        assert!(is_cam_release("Movie.2024.HDCAM.x264"));
        assert!(is_cam_release("Movie TS"));
        assert!(is_cam_release("Movie [CAMRIP]"));
        assert!(!is_cam_release("Movie 2024 1080p BluRay"));
        assert!(!is_cam_release("Fantastic Four"));
    }
}
