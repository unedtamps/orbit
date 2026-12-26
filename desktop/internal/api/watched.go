package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// WatchedStore tracks watched episode keys with pure-Go atomic JSON persistence.
type WatchedStore struct {
	mu   sync.RWMutex
	path string
	keys map[string]bool
}

type watchedFilePayload struct {
	Episodes map[string]bool `json:"episodes"`
}

func watchedFilePath() string {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "orbit-desktop", "watched.json")
}

// EpisodeWatchedKey returns the canonical persistence key for a TV episode.
func EpisodeWatchedKey(tvID, season, episode int) string {
	return fmt.Sprintf("tv:%d:s%de%d", tvID, season, episode)
}

// LoadWatched loads the watched store from the default config path.
func LoadWatched() *WatchedStore {
	return LoadWatchedFromPath(watchedFilePath())
}

// LoadWatchedFromPath loads the watched store from path. Missing or unreadable
// files yield an empty store bound to path.
func LoadWatchedFromPath(path string) *WatchedStore {
	store := &WatchedStore{
		path: strings.TrimSpace(path),
		keys: make(map[string]bool),
	}
	if store.path == "" {
		return store
	}
	data, err := os.ReadFile(store.path)
	if err != nil {
		return store
	}
	var payload watchedFilePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return store
	}
	for k, watched := range payload.Episodes {
		if watched && k != "" {
			store.keys[k] = true
		}
	}
	return store
}

// IsEpisodeWatched reports whether the given episode is marked watched.
func (w *WatchedStore) IsEpisodeWatched(tvID, season, episode int) bool {
	if w == nil {
		return false
	}
	key := EpisodeWatchedKey(tvID, season, episode)
	w.mu.RLock()
	watched := w.keys[key]
	w.mu.RUnlock()
	return watched
}

// MarkEpisodeWatched marks the given episode watched and persists atomically.
// It is a no-op (with no disk write) if the episode is already marked.
func (w *WatchedStore) MarkEpisodeWatched(tvID, season, episode int) error {
	if w == nil {
		return nil
	}
	key := EpisodeWatchedKey(tvID, season, episode)
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.keys == nil {
		w.keys = make(map[string]bool)
	}
	if w.keys[key] {
		return nil
	}
	w.keys[key] = true
	if err := w.saveLocked(); err != nil {
		delete(w.keys, key)
		return err
	}
	return nil
}

// UnmarkEpisodeWatched removes the watched mark for the given episode and
// persists atomically. It is a no-op if the episode is not currently marked.
func (w *WatchedStore) UnmarkEpisodeWatched(tvID, season, episode int) error {
	if w == nil {
		return nil
	}
	key := EpisodeWatchedKey(tvID, season, episode)
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.keys[key] {
		return nil
	}
	delete(w.keys, key)
	if err := w.saveLocked(); err != nil {
		w.keys[key] = true
		return err
	}
	return nil
}

// AllKeys returns a shallow copy of all currently watched episode keys.
func (w *WatchedStore) AllKeys() map[string]bool {
	out := make(map[string]bool)
	if w == nil {
		return out
	}
	w.mu.RLock()
	for k, watched := range w.keys {
		if watched {
			out[k] = true
		}
	}
	w.mu.RUnlock()
	return out
}

func (w *WatchedStore) saveLocked() error {
	if w.path == "" {
		return errors.New("watched store path is empty")
	}

	dir := filepath.Dir(w.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create watched directory: %w", err)
	}

	payload := watchedFilePayload{Episodes: make(map[string]bool, len(w.keys))}
	for k, watched := range w.keys {
		if watched {
			payload.Episodes[k] = true
		}
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("encode watched state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, "watched-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp watched file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp watched file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp watched file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp watched file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return fmt.Errorf("chmod temp watched file: %w", err)
	}
	if err := os.Rename(tmpPath, w.path); err != nil {
		return fmt.Errorf("replace watched file: %w", err)
	}
	cleanup = false
	return nil
}
