package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/unedtamps/orbit/internal/subtitles"
)

// GetSubtitleSearch returns cached Wyzie subtitle tracks for a movie or TV episode
// if found and within maxAge (maxAge <= 0 ignores age).
func (s *Store) GetSubtitleSearch(ctx context.Context, tmdbID, season, episode int, languages string, maxAge time.Duration) ([]subtitles.Track, bool, error) {
	if s == nil || s.db == nil || tmdbID <= 0 {
		return nil, false, nil
	}
	langs := strings.ToLower(strings.TrimSpace(languages))

	var rawJSON, fetchedStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT tracks_json, fetched_at
		FROM subtitle_search_cache
		WHERE tmdb_id = ? AND season = ? AND episode = ? AND languages = ?`,
		tmdbID, season, episode, langs,
	).Scan(&rawJSON, &fetchedStr)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("query subtitle_search_cache: %w", err)
	}

	if maxAge > 0 {
		fetchedAt, err := time.Parse(time.RFC3339, fetchedStr)
		if err != nil || time.Since(fetchedAt) > maxAge {
			return nil, false, nil
		}
	}

	var tracks []subtitles.Track
	if err := json.Unmarshal([]byte(rawJSON), &tracks); err != nil {
		return nil, false, fmt.Errorf("unmarshal cached subtitle tracks: %w", err)
	}
	return tracks, true, nil
}

// SaveSubtitleSearch persists subtitle search results in SQLite.
func (s *Store) SaveSubtitleSearch(ctx context.Context, tmdbID, season, episode int, languages string, tracks []subtitles.Track) error {
	if s == nil || s.db == nil || tmdbID <= 0 {
		return nil
	}
	langs := strings.ToLower(strings.TrimSpace(languages))
	raw, err := json.Marshal(tracks)
	if err != nil {
		return fmt.Errorf("marshal subtitle tracks: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO subtitle_search_cache (tmdb_id, season, episode, languages, tracks_json, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (tmdb_id, season, episode, languages) DO UPDATE SET
			tracks_json = excluded.tracks_json,
			fetched_at  = excluded.fetched_at`,
		tmdbID, season, episode, langs, string(raw), now,
	)
	if err != nil {
		return fmt.Errorf("upsert subtitle_search_cache: %w", err)
	}
	return nil
}

// GetSubtitleVTT loads a previously downloaded WebVTT subtitle file from SQLite.
func (s *Store) GetSubtitleVTT(ctx context.Context, cacheKey string) (string, bool, error) {
	if s == nil || s.db == nil || strings.TrimSpace(cacheKey) == "" {
		return "", false, nil
	}
	var body string
	err := s.db.QueryRowContext(ctx, `
		SELECT vtt_body FROM subtitle_vtt_cache WHERE cache_key = ?`,
		cacheKey,
	).Scan(&body)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("query subtitle_vtt_cache: %w", err)
	}
	return body, true, nil
}

// SaveSubtitleVTT permanently stores a normalized WebVTT subtitle file in SQLite.
func (s *Store) SaveSubtitleVTT(ctx context.Context, cacheKey, vttBody string) error {
	if s == nil || s.db == nil || strings.TrimSpace(cacheKey) == "" || strings.TrimSpace(vttBody) == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO subtitle_vtt_cache (cache_key, vtt_body, fetched_at)
		VALUES (?, ?, ?)
		ON CONFLICT (cache_key) DO UPDATE SET
			vtt_body   = excluded.vtt_body,
			fetched_at = excluded.fetched_at`,
		cacheKey, vttBody, now,
	)
	if err != nil {
		return fmt.Errorf("upsert subtitle_vtt_cache: %w", err)
	}
	return nil
}
