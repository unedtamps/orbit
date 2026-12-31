use std::collections::{BTreeMap, VecDeque};
use std::fs::{self, File, OpenOptions};
use std::io::Write;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Receiver, SyncSender};
use std::sync::{Arc, OnceLock};
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use parking_lot::{Mutex, RwLock};
use serde::Serialize;
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

const RING_CAPACITY: usize = 256;
const MAX_LOG_FILE_BYTES: u64 = 2 * 1024 * 1024; // 2 MiB rotation threshold
const LOG_CHANNEL_CAPACITY: usize = 512;
const DEFAULT_DEBUG_ADDR: &str = "127.0.0.1:19999";

type ProviderFn = Arc<dyn Fn() -> Value + Send + Sync>;

#[derive(Debug, Clone, Serialize)]
pub struct DiagEvent {
    pub ts_ms: u64,
    pub level: &'static str,
    pub component: String,
    pub message: String,
    #[serde(skip_serializing_if = "Value::is_null")]
    pub fields: Value,
}

struct DiagState {
    started_at: Instant,
    log_path: Option<PathBuf>,
    addr: Option<String>,
    events: Mutex<VecDeque<DiagEvent>>,
    log_tx: Option<SyncSender<String>>,
    providers: RwLock<BTreeMap<String, ProviderFn>>,
}

static ENABLED: AtomicBool = AtomicBool::new(false);
static STATE: OnceLock<DiagState> = OnceLock::new();

fn state() -> &'static DiagState {
    STATE.get_or_init(|| DiagState {
        started_at: Instant::now(),
        log_path: None,
        addr: None,
        events: Mutex::new(VecDeque::with_capacity(RING_CAPACITY)),
        log_tx: None,
        providers: RwLock::new(BTreeMap::new()),
    })
}

struct LogFileWriter {
    path: PathBuf,
    file: Option<File>,
}

impl LogFileWriter {
    fn new(path: PathBuf) -> Self {
        if let Some(parent) = path.parent() {
            let _ = fs::create_dir_all(parent);
        }
        Self { path, file: None }
    }

    fn write_line(&mut self, line: &str) {
        if let Ok(meta) = fs::metadata(&self.path) {
            if meta.len() >= MAX_LOG_FILE_BYTES {
                let backup = self.path.with_extension("jsonl.1");
                let _ = fs::rename(&self.path, backup);
                self.file = None;
            }
        }
        if self.file.is_none() {
            self.file = OpenOptions::new()
                .create(true)
                .append(true)
                .open(&self.path)
                .ok();
        }
        if let Some(file) = self.file.as_mut() {
            if writeln!(file, "{line}").is_err() {
                self.file = None;
            }
        }
    }
}

fn spawn_log_writer(path: PathBuf) -> Option<SyncSender<String>> {
    let (tx, rx) = mpsc::sync_channel::<String>(LOG_CHANNEL_CAPACITY);
    let spawned = std::thread::Builder::new()
        .name("orbit-diag-log".into())
        .spawn(move || log_writer_loop(rx, path));
    match spawned {
        Ok(_) => Some(tx),
        Err(_) => None,
    }
}

fn log_writer_loop(rx: Receiver<String>, path: PathBuf) {
    let mut writer = LogFileWriter::new(path);
    while let Ok(line) = rx.recv() {
        writer.write_line(&line);
    }
}

/// Returns true if `--debug` CLI flag or `ORBIT_DEBUG=1|true|yes` is active.
pub fn should_enable_from_env_and_args() -> bool {
    if std::env::args().skip(1).any(|a| a == "--debug" || a == "-debug") {
        return true;
    }
    if let Ok(val) = std::env::var("ORBIT_DEBUG") {
        let v = val.trim().to_ascii_lowercase();
        if matches!(v.as_str(), "1" | "true" | "yes" | "on") {
            return true;
        }
    }
    false
}

pub fn is_enabled() -> bool {
    ENABLED.load(Ordering::Relaxed)
}

#[allow(dead_code)]
pub fn log_path() -> Option<PathBuf> {
    STATE.get().and_then(|s| s.log_path.clone())
}

#[allow(dead_code)]
pub fn debug_addr() -> Option<String> {
    STATE.get().and_then(|s| s.addr.clone())
}

fn default_log_path() -> PathBuf {
    let base = dirs::cache_dir().unwrap_or_else(|| PathBuf::from("."));
    base.join("orbit-desktop").join("logs").join("debug-rs.jsonl")
}

/// Initializes debug diagnostics (rotating JSONL log + loopback HTTP server).
/// No-op when `enabled == false`.
pub fn init(rt: &tokio::runtime::Handle, enabled: bool) {
    if !enabled {
        return;
    }
    ENABLED.store(true, Ordering::Release);

    let log_file = default_log_path();
    if let Some(parent) = log_file.parent() {
        let _ = fs::create_dir_all(parent);
    }
    let log_tx = spawn_log_writer(log_file.clone());

    let preferred_addr = std::env::var("ORBIT_DEBUG_ADDR")
        .ok()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| DEFAULT_DEBUG_ADDR.to_string());

    // Bind synchronously on the Tokio runtime so we know the exact port right away.
    let bound = rt.block_on(async {
        match TcpListener::bind(&preferred_addr).await {
            Ok(l) => Ok(l),
            Err(_) => TcpListener::bind("127.0.0.1:0").await,
        }
    });

    let (listener, addr_str) = match bound {
        Ok(l) => {
            let a = l.local_addr().ok().map(|a| a.to_string());
            (Some(l), a)
        }
        Err(err) => {
            eprintln!("[orbit-debug] failed to bind debug HTTP server: {err}");
            (None, None)
        }
    };

    let _ = STATE.set(DiagState {
        started_at: Instant::now(),
        log_path: Some(log_file.clone()),
        addr: addr_str.clone(),
        events: Mutex::new(VecDeque::with_capacity(RING_CAPACITY)),
        log_tx,
        providers: RwLock::new(BTreeMap::new()),
    });

    if let Some(listener) = listener {
        rt.spawn(async move {
            serve_debug_http(listener).await;
        });
    }

    if let Some(ref addr) = addr_str {
        eprintln!("[orbit-debug] HTTP diagnostics: http://{addr}/debug/state (events: /debug/events)");
    }
    eprintln!("[orbit-debug] log file: {}", log_file.display());

    info(
        "app",
        "debug diagnostics initialized",
        json!({
            "addr": addr_str,
            "log_path": log_file.to_string_lossy(),
            "pid": std::process::id(),
        }),
    );
}

/// Registers a live state provider included in `GET /debug/state`.
pub fn register_provider<F>(name: &str, f: F)
where
    F: Fn() -> Value + Send + Sync + 'static,
{
    if !is_enabled() || name.is_empty() {
        return;
    }
    state()
        .providers
        .write()
        .insert(name.to_string(), Arc::new(f));
}

pub fn record(level: &'static str, component: &str, message: &str, fields: Value) {
    if !is_enabled() {
        return;
    }
    let ts_ms = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(0);
    let ev = DiagEvent {
        ts_ms,
        level,
        component: component.to_string(),
        message: message.to_string(),
        fields,
    };

    let st = state();
    {
        let mut ring = st.events.lock();
        if ring.len() >= RING_CAPACITY {
            ring.pop_front();
        }
        ring.push_back(ev.clone());
    }

    if let Ok(line) = serde_json::to_string(&ev) {
        if level == "error" || level == "warn" {
            eprintln!("[orbit-debug][{level}][{component}] {message} {}", ev.fields);
        }
        if let Some(ref tx) = st.log_tx {
            // Never block the caller/UI thread; drop silently if the writer is saturated.
            let _ = tx.try_send(line);
        }
    }
}

pub fn info(component: &str, message: &str, fields: Value) {
    record("info", component, message, fields);
}

pub fn warn(component: &str, message: &str, fields: Value) {
    record("warn", component, message, fields);
}

pub fn error(component: &str, message: &str, fields: Value) {
    record("error", component, message, fields);
}

pub fn recent_events() -> Vec<DiagEvent> {
    let Some(st) = STATE.get() else {
        return Vec::new();
    };
    st.events.lock().iter().cloned().collect()
}

pub fn snapshot() -> Value {
    let st = state();
    let mut map = serde_json::Map::new();
    map.insert("version".into(), json!(env!("CARGO_PKG_VERSION")));
    map.insert("debug".into(), json!(is_enabled()));
    map.insert("pid".into(), json!(std::process::id()));
    map.insert("uptime_s".into(), json!(st.started_at.elapsed().as_secs()));
    map.insert("os".into(), json!(std::env::consts::OS));
    map.insert("arch".into(), json!(std::env::consts::ARCH));
    if let Some(ref p) = st.log_path {
        map.insert("log_path".into(), json!(p.to_string_lossy()));
    }
    if let Some(ref a) = st.addr {
        map.insert("addr".into(), json!(a));
    }
    map.insert("memory".into(), read_process_memory());

    let providers: Vec<(String, ProviderFn)> = st
        .providers
        .read()
        .iter()
        .map(|(k, v)| (k.clone(), Arc::clone(v)))
        .collect();
    for (name, func) in providers {
        map.insert(name, func());
    }
    map.insert("events".into(), json!(recent_events()));
    Value::Object(map)
}

#[cfg(target_os = "linux")]
fn read_process_memory() -> Value {
    let Ok(status) = fs::read_to_string("/proc/self/status") else {
        return Value::Null;
    };
    let mut vm_rss_kb: u64 = 0;
    let mut rss_anon_kb: u64 = 0;
    let mut rss_file_kb: u64 = 0;
    let mut threads: u64 = 0;
    for line in status.lines() {
        let parse_kb = |prefix: &str| -> Option<u64> {
            line.strip_prefix(prefix)?
                .split_whitespace()
                .next()?
                .parse::<u64>()
                .ok()
        };
        if let Some(v) = parse_kb("VmRSS:") {
            vm_rss_kb = v;
        } else if let Some(v) = parse_kb("RssAnon:") {
            rss_anon_kb = v;
        } else if let Some(v) = parse_kb("RssFile:") {
            rss_file_kb = v;
        } else if let Some(v) = parse_kb("Threads:") {
            threads = v;
        }
    }
    json!({
        "vm_rss_kb": vm_rss_kb,
        "rss_anon_kb": rss_anon_kb,
        "rss_file_kb": rss_file_kb,
        "threads": threads,
    })
}

#[cfg(not(target_os = "linux"))]
fn read_process_memory() -> Value {
    Value::Null
}

async fn serve_debug_http(listener: TcpListener) {
    loop {
        let Ok((mut stream, _)) = listener.accept().await else {
            break;
        };
        tokio::spawn(async move {
            let mut buf = [0u8; 4096];
            let Ok(n) = stream.read(&mut buf).await else {
                return;
            };
            if n == 0 {
                return;
            }
            let req = String::from_utf8_lossy(&buf[..n]);
            let first_line = req.lines().next().unwrap_or("");
            let target = first_line.split_whitespace().nth(1).unwrap_or("/");
            let (path, query) = target.split_once('?').unwrap_or((target, ""));

            let (status, body) = match path {
                "/debug/health" => (
                    "200 OK",
                    json!({"ok": true, "debug": is_enabled()}).to_string(),
                ),
                "/debug/state" => (
                    "200 OK",
                    serde_json::to_string_pretty(&snapshot()).unwrap_or_else(|_| "{}".into()),
                ),
                "/debug/events" => {
                    let events = filter_events(recent_events(), query);
                    (
                        "200 OK",
                        serde_json::to_string_pretty(&events).unwrap_or_else(|_| "[]".into()),
                    )
                }
                _ => (
                    "404 Not Found",
                    json!({
                        "error": "not found",
                        "endpoints": ["/debug/health", "/debug/state", "/debug/events"]
                    })
                    .to_string(),
                ),
            };

            let resp = format!(
                "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            );
            let _ = stream.write_all(resp.as_bytes()).await;
        });
    }
}

fn filter_events(events: Vec<DiagEvent>, query: &str) -> Vec<DiagEvent> {
    let mut comp_filter: Option<String> = None;
    let mut level_filter: Option<String> = None;
    let mut limit: Option<usize> = None;

    for pair in query.split('&') {
        if let Some((k, v)) = pair.split_once('=') {
            match k {
                "component" if !v.is_empty() => comp_filter = Some(v.to_ascii_lowercase()),
                "level" if !v.is_empty() => level_filter = Some(v.to_ascii_lowercase()),
                "limit" => limit = v.parse::<usize>().ok(),
                _ => {}
            }
        }
    }

    let mut filtered: Vec<DiagEvent> = events
        .into_iter()
        .filter(|e| {
            if let Some(ref c) = comp_filter {
                if e.component.to_ascii_lowercase() != *c {
                    return false;
                }
            }
            if let Some(ref l) = level_filter {
                if e.level != l {
                    return false;
                }
            }
            true
        })
        .collect();

    if let Some(lim) = limit {
        if filtered.len() > lim {
            let start = filtered.len() - lim;
            filtered = filtered.split_off(start);
        }
    }
    filtered
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn filter_events_by_component_level_and_limit() {
        let sample = vec![
            DiagEvent { ts_ms: 1, level: "info", component: "api".into(), message: "a".into(), fields: Value::Null },
            DiagEvent { ts_ms: 2, level: "error", component: "api".into(), message: "b".into(), fields: Value::Null },
            DiagEvent { ts_ms: 3, level: "error", component: "mpv".into(), message: "c".into(), fields: Value::Null },
            DiagEvent { ts_ms: 4, level: "error", component: "api".into(), message: "d".into(), fields: Value::Null },
        ];
        let out = filter_events(sample, "component=api&level=error&limit=1");
        assert_eq!(out.len(), 1);
        assert_eq!(out[0].message, "d");
    }

    #[test]
    fn rotating_log_appends_lines() {
        let dir = std::env::temp_dir().join(format!("orbit-diag-test-{}", std::process::id()));
        let _ = fs::create_dir_all(&dir);
        let file = dir.join("debug-rs.jsonl");
        let _ = fs::remove_file(&file);
        let mut writer = LogFileWriter::new(file.clone());
        writer.write_line(r#"{"msg":"one"}"#);
        writer.write_line(r#"{"msg":"two"}"#);
        let content = fs::read_to_string(&file).unwrap();
        assert_eq!(content.lines().count(), 2);
        let _ = fs::remove_dir_all(&dir);
    }
}
