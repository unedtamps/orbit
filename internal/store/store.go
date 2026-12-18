// Package store provides a SQLite-backed cache for Jackett magnet results keyed
// by TMDB ID (and season/episode for TV), avoiding repeated slow Jackett queries.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/unedtamps/orbit/pkg/jacket"
	_ "modernc.org/sqlite"
)

// MediaType identifies whether a cached entry is a movie or TV episode.
type MediaType string

const (
	MediaTypeMovie     MediaType = "movie"
	MediaTypeTV        MediaType = "tv"
	MediaTypeTVEpisode MediaType = "tv_episode"
)

// LookupKey uniquely identifies a cached movie or TV episode.
type LookupKey struct {
	MediaType MediaType
	TMDBID    int
	Season    int
	Episode   int
}

// Metadata holds display/identity info recorded alongside cached magnets.
type Metadata struct {
	Title  string
	IMDbID string
}

// CachedMagnets is returned by Store.Get.
type CachedMagnets struct {
	Results   []jacket.Result
	FetchedAt time.Time
	Found     bool
}

// Store wraps a SQLite database for persisting magnet search results.
type Store struct {
	db *sql.DB
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS magnet_cache (
	media_type TEXT NOT NULL,
	tmdb_id    INTEGER NOT NULL,
	season     INTEGER NOT NULL DEFAULT 0,
	episode    INTEGER NOT NULL DEFAULT 0,
	imdb_id    TEXT NOT NULL DEFAULT '',
	title      TEXT NOT NULL DEFAULT '',
	fetched_at TEXT NOT NULL,
	PRIMARY KEY (media_type, tmdb_id, season, episode)
);

CREATE TABLE IF NOT EXISTS magnets (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	media_type   TEXT NOT NULL,
	tmdb_id      INTEGER NOT NULL,
	season       INTEGER NOT NULL DEFAULT 0,
	episode      INTEGER NOT NULL DEFAULT 0,
	info_hash    TEXT NOT NULL DEFAULT '',
	title        TEXT NOT NULL,
	quality      TEXT NOT NULL DEFAULT 'Other',
	pack_type    TEXT NOT NULL DEFAULT '',
	tracker      TEXT NOT NULL DEFAULT '',
	tracker_id   TEXT NOT NULL DEFAULT '',
	link         TEXT NOT NULL DEFAULT '',
	magnet_uri   TEXT NOT NULL DEFAULT '',
	size         INTEGER NOT NULL DEFAULT 0,
	files        INTEGER NOT NULL DEFAULT 0,
	seeders      INTEGER NOT NULL DEFAULT 0,
	peers        INTEGER NOT NULL DEFAULT 0,
	grabs        INTEGER NOT NULL DEFAULT 0,
	imdb_id      TEXT NOT NULL DEFAULT '',
	publish_date TEXT NOT NULL DEFAULT '',
	updated_at   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_magnets_lookup
	ON magnets (media_type, tmdb_id, season, episode, seeders DESC, peers DESC);

CREATE INDEX IF NOT EXISTS idx_magnets_quality
	ON magnets (media_type, tmdb_id, season, episode, quality);

CREATE TABLE IF NOT EXISTS query_aliases (
	media_type       TEXT NOT NULL,
	normalized_query TEXT NOT NULL,
	tmdb_id          INTEGER NOT NULL,
	updated_at       TEXT NOT NULL,
	PRIMARY KEY (media_type, normalized_query)
);

CREATE TABLE IF NOT EXISTS subtitle_search_cache (
	tmdb_id     INTEGER NOT NULL,
	season      INTEGER NOT NULL DEFAULT 0,
	episode     INTEGER NOT NULL DEFAULT 0,
	languages   TEXT NOT NULL DEFAULT '',
	tracks_json TEXT NOT NULL,
	fetched_at  TEXT NOT NULL,
	PRIMARY KEY (tmdb_id, season, episode, languages)
);

CREATE TABLE IF NOT EXISTS subtitle_vtt_cache (
	cache_key  TEXT PRIMARY KEY,
	vtt_body   TEXT NOT NULL,
	fetched_at TEXT NOT NULL
);
`

// Open initializes (or opens) the SQLite database at dbPath and runs schema migrations.
func Open(dbPath string) (*Store, error) {
	if dbPath == "" {
		return nil, fmt.Errorf("db path is required")
	}

	isMemory := dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:")
	if !isMemory {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db directory %q: %w", dir, err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}

	if isMemory {
		db.SetMaxOpenConns(1)
	}

	if _, err := db.Exec(`PRAGMA busy_timeout = 5000;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set busy_timeout: %w", err)
	}
	if !isMemory {
		if _, err := db.Exec(`PRAGMA journal_mode = WAL;`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("enable WAL mode: %w", err)
		}
	}

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite schema: %w", err)
	}
	// Backfill pack_type column on pre-existing databases.
	if _, err := db.Exec(`ALTER TABLE magnets ADD COLUMN pack_type TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		_ = db.Close()
		return nil, fmt.Errorf("add pack_type column: %w", err)
	}

	return &Store{db: db}, nil
}

// Close closes the underlying SQLite database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Get returns cached magnets for key if present and younger than maxAge.
// Passing maxAge <= 0 returns any cached entry regardless of age (useful as a
// stale fallback if Jackett is temporarily unreachable).
func (s *Store) Get(ctx context.Context, key LookupKey, maxAge time.Duration) (CachedMagnets, error) {
	var rawFetched any
	err := s.db.QueryRowContext(
		ctx,
		`SELECT fetched_at FROM magnet_cache WHERE media_type = ? AND tmdb_id = ? AND season = ? AND episode = ?`,
		string(key.MediaType), key.TMDBID, key.Season, key.Episode,
	).Scan(&rawFetched)
	if err == sql.ErrNoRows {
		return CachedMagnets{Found: false}, nil
	}
	if err != nil {
		return CachedMagnets{}, fmt.Errorf("query magnet_cache: %w", err)
	}

	fetchedAt := parseTimestamp(rawFetched)
	if maxAge > 0 && (fetchedAt.IsZero() || time.Since(fetchedAt) > maxAge) {
		return CachedMagnets{Found: false, FetchedAt: fetchedAt}, nil
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT info_hash, title, quality, pack_type, tracker, tracker_id, link, magnet_uri,
		        size, files, seeders, peers, grabs, imdb_id, publish_date
		 FROM magnets
		 WHERE media_type = ? AND tmdb_id = ? AND season = ? AND episode = ?
		 ORDER BY CASE pack_type
		     WHEN 'episode' THEN 4
		     WHEN 'batch' THEN 3
		     WHEN 'season' THEN 2
		     WHEN 'series' THEN 1
		     ELSE 0
		 END DESC, seeders DESC, peers DESC, id ASC`,
		string(key.MediaType), key.TMDBID, key.Season, key.Episode,
	)
	if err != nil {
		return CachedMagnets{}, fmt.Errorf("query magnets: %w", err)
	}
	defer rows.Close()

	var results []jacket.Result
	for rows.Next() {
		var (
			r           jacket.Result
			size        int64
			files       int64
			seeders     int64
			peers       int64
			grabs       int64
			rawPubDate  any
		)
		if err := rows.Scan(
			&r.InfoHash,
			&r.Title,
			&r.Quality,
			&r.PackType,
			&r.Tracker,
			&r.TrackerID,
			&r.Link,
			&r.MagnetURI,
			&size,
			&files,
			&seeders,
			&peers,
			&grabs,
			&r.IMDBID,
			&rawPubDate,
		); err != nil {
			return CachedMagnets{}, fmt.Errorf("scan magnet row: %w", err)
		}
		if size > 0 {
			r.Size = uint64(size)
		}
		if files > 0 {
			r.Files = uint(files)
		}
		if seeders > 0 {
			r.Seeders = uint(seeders)
		}
		if peers > 0 {
			r.Peers = uint(peers)
		}
		if grabs > 0 {
			r.Grabs = uint(grabs)
		}
		r.PublishDate = parseTimestamp(rawPubDate)
		results = append(results, r)
	}
	if err := rows.Err(); err != nil {
		return CachedMagnets{}, fmt.Errorf("iterate magnet rows: %w", err)
	}

	return CachedMagnets{
		Results:   results,
		FetchedAt: fetchedAt,
		Found:     true,
	}, nil
}

// Save replaces the cached magnets for key inside a single transaction.
func (s *Store) Save(ctx context.Context, key LookupKey, meta Metadata, results []jacket.Result) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Format(time.RFC3339Nano)

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO magnet_cache (media_type, tmdb_id, season, episode, imdb_id, title, fetched_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (media_type, tmdb_id, season, episode)
		 DO UPDATE SET imdb_id = excluded.imdb_id, title = excluded.title, fetched_at = excluded.fetched_at`,
		string(key.MediaType), key.TMDBID, key.Season, key.Episode, meta.IMDbID, meta.Title, now,
	); err != nil {
		return fmt.Errorf("upsert magnet_cache: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`DELETE FROM magnets WHERE media_type = ? AND tmdb_id = ? AND season = ? AND episode = ?`,
		string(key.MediaType), key.TMDBID, key.Season, key.Episode,
	); err != nil {
		return fmt.Errorf("clear old magnets: %w", err)
	}

	stmt, err := tx.PrepareContext(
		ctx,
		`INSERT INTO magnets (
			media_type, tmdb_id, season, episode,
			info_hash, title, quality, pack_type, tracker, tracker_id,
			link, magnet_uri, size, files, seeders, peers, grabs,
			imdb_id, publish_date, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("prepare magnet insert: %w", err)
	}
	defer stmt.Close()

	for _, r := range results {
		pubStr := ""
		if !r.PublishDate.IsZero() {
			pubStr = r.PublishDate.UTC().Format(time.RFC3339Nano)
		}
		if _, err := stmt.ExecContext(
			ctx,
			string(key.MediaType), key.TMDBID, key.Season, key.Episode,
			r.InfoHash, r.Title, r.Quality, r.PackType, r.Tracker, r.TrackerID,
			r.Link, r.MagnetURI, int64(r.Size), int64(r.Files), int64(r.Seeders), int64(r.Peers), int64(r.Grabs),
			r.IMDBID, pubStr, now,
		); err != nil {
			return fmt.Errorf("insert magnet %q: %w", r.Title, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit magnet tx: %w", err)
	}
	return nil
}

// SaveQueryAlias caches the mapping from a normalized search string to a TMDB ID.
func (s *Store) SaveQueryAlias(ctx context.Context, mediaType MediaType, query string, tmdbID int) error {
	norm := normalizeQuery(query)
	if norm == "" || tmdbID <= 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO query_aliases (media_type, normalized_query, tmdb_id, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT (media_type, normalized_query)
		 DO UPDATE SET tmdb_id = excluded.tmdb_id, updated_at = excluded.updated_at`,
		string(mediaType), norm, tmdbID, now,
	); err != nil {
		return fmt.Errorf("upsert query_alias: %w", err)
	}
	return nil
}

// ResolveQueryAlias looks up a previously resolved TMDB ID for a search string.
func (s *Store) ResolveQueryAlias(ctx context.Context, mediaType MediaType, query string) (int, bool, error) {
	norm := normalizeQuery(query)
	if norm == "" {
		return 0, false, nil
	}
	var tmdbID int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT tmdb_id FROM query_aliases WHERE media_type = ? AND normalized_query = ?`,
		string(mediaType), norm,
	).Scan(&tmdbID)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("query alias lookup: %w", err)
	}
	return tmdbID, true, nil
}

func normalizeQuery(q string) string {
	return strings.ToLower(strings.Join(strings.Fields(q), " "))
}

func parseTimestamp(v any) time.Time {
	switch val := v.(type) {
	case time.Time:
		return val.UTC()
	case string:
		if val == "" {
			return time.Time{}
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999 -0700 MST",
			"2006-01-02 15:04:05 -0700 MST",
			"2006-01-02 15:04:05",
		} {
			if t, err := time.Parse(layout, val); err == nil {
				return t.UTC()
			}
		}
	case []byte:
		return parseTimestamp(string(val))
	}
	return time.Time{}
}
