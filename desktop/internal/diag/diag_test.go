package diag

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildStamp(t *testing.T) {
	origV, origC := Version, Commit
	defer func() { Version, Commit = origV, origC }()

	Version, Commit = "dev", "unknown"
	if got := BuildStamp(); got != "dev" {
		t.Fatalf("BuildStamp() = %q, want dev", got)
	}
	Version, Commit = "v0.1.0", "7aeb201abcdef"
	if got := BuildStamp(); got != "v0.1.0 · 7aeb201" {
		t.Fatalf("BuildStamp() = %q, want v0.1.0 · 7aeb201", got)
	}
	Version, Commit = "v0.2.0", ""
	if got := BuildStamp(); got != "v0.2.0" {
		t.Fatalf("BuildStamp() = %q, want v0.2.0", got)
	}
}

func TestRotatingFileAndEvents(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "orbit.log")

	rf, err := openRotatingFile(logPath, 64)
	if err != nil {
		t.Fatalf("openRotatingFile: %v", err)
	}
	if _, err := rf.Write([]byte(strings.Repeat("a", 40) + "\n")); err != nil {
		t.Fatalf("write 1: %v", err)
	}
	if _, err := rf.Write([]byte(strings.Repeat("b", 40) + "\n")); err != nil {
		t.Fatalf("write 2: %v", err)
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup file %s.1: %v", logPath, err)
	}

	if err := Init(Options{Enabled: true, LogPath: filepath.Join(dir, "dbg.log")}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() {
		_ = Init(Options{Enabled: false})
	}()

	Info("test", "hello", "k", 42)
	events := RecentEvents()
	if len(events) == 0 || events[len(events)-1].Message != "hello" {
		t.Fatalf("expected recent event 'hello', got %+v", events)
	}

	data, err := os.ReadFile(LogPath())
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), "hello") {
		t.Fatalf("expected log file to contain 'hello', got %q", string(data))
	}
}

func TestDebugHandlerStateAndEvents(t *testing.T) {
	RegisterProvider("custom", func() any {
		return map[string]any{"ok": true}
	})
	defer RegisterProvider("custom", nil)

	Info("handler", "probe")

	h := Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/debug/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/debug/state status = %d", rec.Code)
	}
	var snap map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode /debug/state: %v", err)
	}
	if _, ok := snap["custom"]; !ok {
		t.Fatalf("expected custom provider in snapshot, got %+v", snap)
	}
	if _, ok := snap["events"]; !ok {
		t.Fatalf("expected events in snapshot")
	}

	recEv := httptest.NewRecorder()
	h.ServeHTTP(recEv, httptest.NewRequest(http.MethodGet, "/debug/events", nil))
	if recEv.Code != http.StatusOK {
		t.Fatalf("/debug/events status = %d", recEv.Code)
	}
}

func TestEnvEnabled(t *testing.T) {
	t.Setenv("ORBIT_DEBUG", "")
	if EnvEnabled([]string{"orbit"}) {
		t.Fatal("expected false without env or flag")
	}
	if !EnvEnabled([]string{"orbit", "--debug"}) {
		t.Fatal("expected true with --debug flag")
	}
	t.Setenv("ORBIT_DEBUG", "1")
	if !EnvEnabled(nil) {
		t.Fatal("expected true with ORBIT_DEBUG=1")
	}
}
