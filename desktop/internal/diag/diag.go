package diag

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Build metadata injected at link time via -ldflags.
var (
	Version = "dev"
	Commit  = "unknown"
)

const (
	defaultMaxEvents = 150
	maxLogFileBytes  = 2 << 20 // 2 MiB rotating log file
)

// BuildStamp returns a short human-readable build identifier for UI & diagnostics.
func BuildStamp() string {
	v := strings.TrimSpace(Version)
	c := strings.TrimSpace(Commit)
	if len(c) > 7 {
		c = c[:7]
	}
	switch {
	case v == "" && (c == "" || c == "unknown"):
		return "dev"
	case v == "" || v == "dev":
		if c == "" || c == "unknown" {
			return "dev"
		}
		return "dev · " + c
	case c == "" || c == "unknown":
		return v
	default:
		return v + " · " + c
	}
}

// Event is a structured entry kept in the in-memory diagnostic ring buffer.
type Event struct {
	Time      time.Time      `json:"time"`
	Level     string         `json:"level"`
	Component string         `json:"component"`
	Message   string         `json:"message"`
	Fields    map[string]any `json:"fields,omitempty"`
}

// Options configures diagnostic logging.
type Options struct {
	Enabled bool
	LogPath string // optional; defaults to <UserCacheDir>/orbit-desktop/orbit.log
}

// DefaultLogPath returns the default rotating debug log file location.
func DefaultLogPath() string {
	dir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return filepath.Join(os.TempDir(), "orbit-desktop", "orbit.log")
	}
	return filepath.Join(dir, "orbit-desktop", "orbit.log")
}

// EnvEnabled reports whether ORBIT_DEBUG or a --debug CLI flag asks for debug mode.
func EnvEnabled(args []string) bool {
	val := strings.ToLower(strings.TrimSpace(os.Getenv("ORBIT_DEBUG")))
	if val == "1" || val == "true" || val == "yes" || val == "on" {
		return true
	}
	for _, a := range args {
		if a == "--debug" || a == "-debug" {
			return true
		}
	}
	return false
}

type rotatingFile struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	file    *os.File
	size    int64
}

func openRotatingFile(path string, maxSize int64) (*rotatingFile, error) {
	if maxSize <= 0 {
		maxSize = maxLogFileBytes
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	var sz int64
	if st, err := f.Stat(); err == nil {
		sz = st.Size()
	}
	return &rotatingFile{
		path:    path,
		maxSize: maxSize,
		file:    f,
		size:    sz,
	}, nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return 0, io.ErrClosedPipe
	}
	if r.size+int64(len(p)) > r.maxSize {
		_ = r.file.Close()
		_ = os.Rename(r.path, r.path+".1")
		nf, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			r.file = nil
			return 0, err
		}
		r.file = nf
		r.size = 0
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

type state struct {
	mu        sync.RWMutex
	startedAt time.Time
	enabled   bool
	logPath   string
	rotFile   *rotatingFile
	logger    *slog.Logger
	events    []Event
	head      int
	count     int
	providers map[string]func() any
}

var global = &state{
	startedAt: time.Now(),
	logger:    slog.New(slog.DiscardHandler),
	events:    make([]Event, defaultMaxEvents),
	providers: make(map[string]func() any),
}

// Init configures diagnostic logging. Safe to call once at startup (or in tests).
func Init(opts Options) error {
	global.mu.Lock()
	defer global.mu.Unlock()

	if global.rotFile != nil {
		_ = global.rotFile.Close()
		global.rotFile = nil
	}
	global.enabled = opts.Enabled
	global.logPath = ""

	if !opts.Enabled {
		global.logger = slog.New(slog.DiscardHandler)
		return nil
	}

	path := strings.TrimSpace(opts.LogPath)
	if path == "" {
		path = DefaultLogPath()
	}

	var writer io.Writer = os.Stderr
	rf, err := openRotatingFile(path, maxLogFileBytes)
	if err == nil {
		global.rotFile = rf
		global.logPath = path
		writer = io.MultiWriter(os.Stderr, rf)
	}
	global.logger = slog.New(slog.NewTextHandler(writer, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	return err
}

// Close flushes and closes the rotating log file if open.
func Close() error {
	global.mu.Lock()
	defer global.mu.Unlock()
	if global.rotFile == nil {
		return nil
	}
	err := global.rotFile.Close()
	global.rotFile = nil
	return err
}

// Enabled reports whether verbose debug logging & endpoints are active.
func Enabled() bool {
	global.mu.RLock()
	defer global.mu.RUnlock()
	return global.enabled
}

// LogPath returns the active rotating log file path, or "" if disabled.
func LogPath() string {
	global.mu.RLock()
	defer global.mu.RUnlock()
	return global.logPath
}

// Logger returns the configured slog.Logger (DiscardHandler when debug is off).
func Logger() *slog.Logger {
	global.mu.RLock()
	defer global.mu.RUnlock()
	return global.logger
}

// Record records a structured event into the in-memory ring buffer and writes
// it to the configured slog logger when debug logging is enabled.
func Record(level slog.Level, component, msg string, kv ...any) {
	fields := kvToMap(kv...)
	ev := Event{
		Time:      time.Now().UTC(),
		Level:     strings.ToLower(level.String()),
		Component: component,
		Message:   msg,
		Fields:    fields,
	}

	global.mu.Lock()
	global.events[global.head] = ev
	global.head = (global.head + 1) % len(global.events)
	if global.count < len(global.events) {
		global.count++
	}
	enabled := global.enabled
	logger := global.logger
	global.mu.Unlock()

	if enabled && logger != nil {
		args := make([]any, 0, len(kv)+2)
		args = append(args, "component", component)
		args = append(args, kv...)
		logger.Log(nil, level, msg, args...)
	}
}

// Info records an informational diagnostic event.
func Info(component, msg string, kv ...any) {
	Record(slog.LevelInfo, component, msg, kv...)
}

// Warn records a warning diagnostic event.
func Warn(component, msg string, kv ...any) {
	Record(slog.LevelWarn, component, msg, kv...)
}

// Error records an error diagnostic event.
func Error(component, msg string, kv ...any) {
	Record(slog.LevelError, component, msg, kv...)
}

// RecentEvents returns a chronological copy of buffered diagnostic events.
func RecentEvents() []Event {
	global.mu.RLock()
	defer global.mu.RUnlock()
	out := make([]Event, 0, global.count)
	start := (global.head - global.count + len(global.events)) % len(global.events)
	for i := 0; i < global.count; i++ {
		out = append(out, global.events[(start+i)%len(global.events)])
	}
	return out
}

// RegisterProvider attaches a live state snapshot function under name for /debug/state.
func RegisterProvider(name string, fn func() any) {
	if name == "" {
		return
	}
	global.mu.Lock()
	if fn == nil {
		delete(global.providers, name)
	} else {
		global.providers[name] = fn
	}
	global.mu.Unlock()
}

// Snapshot builds the JSON-serializable diagnostic state map.
func Snapshot() map[string]any {
	global.mu.RLock()
	enabled := global.enabled
	logPath := global.logPath
	startedAt := global.startedAt
	provs := make(map[string]func() any, len(global.providers))
	for k, v := range global.providers {
		provs[k] = v
	}
	global.mu.RUnlock()

	snap := map[string]any{
		"version":    Version,
		"commit":     Commit,
		"build":      BuildStamp(),
		"debug":      enabled,
		"log_path":   logPath,
		"uptime_s":   int64(time.Since(startedAt).Seconds()),
		"go_version": runtime.Version(),
		"os":         runtime.GOOS,
		"arch":       runtime.GOARCH,
		"goroutines": runtime.NumGoroutine(),
		"events":     RecentEvents(),
	}
	for name, fn := range provs {
		snap[name] = fn()
	}
	return snap
}

// Handler returns a loopback-only HTTP handler serving /debug/state, /debug/events,
// and /debug/pprof/*.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(Snapshot())
	})
	mux.HandleFunc("/debug/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(RecentEvents())
	})
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

func kvToMap(kv ...any) map[string]any {
	if len(kv) == 0 {
		return nil
	}
	out := make(map[string]any, (len(kv)+1)/2)
	for i := 0; i < len(kv); i += 2 {
		key := fmt.Sprint(kv[i])
		var val any = "<missing>"
		if i+1 < len(kv) {
			if err, ok := kv[i+1].(error); ok {
				val = err.Error()
			} else {
				val = kv[i+1]
			}
		}
		out[key] = val
	}
	return out
}
