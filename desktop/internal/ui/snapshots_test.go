package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

// TestRenderSnapshots exports headless PNG screenshots of key Orbit Desktop
// screens via ui.Render when ORBIT_SNAPSHOT_DIR is set.
//
// Example:
//
//	ORBIT_SNAPSHOT_DIR=/tmp/orbit-snaps CGO_ENABLED=0 go test -tags "mygo_noinspector nowebtorrent" -run TestRenderSnapshots ./internal/ui/...
func TestRenderSnapshots(t *testing.T) {
	outDir := os.Getenv("ORBIT_SNAPSHOT_DIR")
	if outDir == "" {
		t.Skip("set ORBIT_SNAPSHOT_DIR to export headless UI screenshots")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create snapshot dir: %v", err)
	}

	save := func(name string, app *App, w, h int) {
		t.Helper()
		img := ui.Render(app.View, w, h, 1)
		path := filepath.Join(outDir, name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatalf("create %s: %v", path, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", path, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close %s: %v", path, err)
		}
		t.Logf("wrote %s (%dx%d)", path, w, h)
	}

	sampleHome := &api.HomeCatalogResponse{
		Spotlight: []api.SpotlightItem{
			{
				ID:          278,
				MediaType:   "movie",
				Title:       "The Shawshank Redemption",
				Overview:    "Imprisoned in the 1940s for the double murder of his wife and her lover, upstanding banker Andy Dufresne begins a new life at the Shawshank prison.",
				ReleaseDate: "1994-09-23",
				VoteAverage: 8.7,
			},
		},
		Shelves: []api.ShelfPayload{
			{
				Slug:      "now-playing",
				Title:     "Now Playing",
				MediaType: "movie",
				Items: []api.SearchResult{
					{ID: 1, MediaType: "movie", Title: "Dune: Part Three", ReleaseDate: "2026-12-01", VoteAverage: 8.4},
					{ID: 2, MediaType: "movie", Title: "The Odyssey", ReleaseDate: "2026-07-17", VoteAverage: 8.1},
					{ID: 3, MediaType: "movie", Title: "Spider-Man: Brand New Day", ReleaseDate: "2026-07-31", VoteAverage: 8.0},
				},
			},
			{
				Slug:      "essential-classics",
				Title:     "Essential Classics",
				MediaType: "movie",
				Items: []api.SearchResult{
					{ID: 4, MediaType: "movie", Title: "Seven Samurai", ReleaseDate: "1954-04-26", VoteAverage: 8.5},
					{ID: 5, MediaType: "movie", Title: "Persona", ReleaseDate: "1966-10-18", VoteAverage: 8.2},
					{ID: 6, MediaType: "movie", Title: "Stalker", ReleaseDate: "1979-05-25", VoteAverage: 8.2},
				},
			},
		},
		Directors: []api.DirectorCard{
			{ID: 5026, Name: "Akira Kurosawa", KnownFor: "Seven Samurai · Rashomon", Era: "classic"},
			{ID: 6648, Name: "Ingmar Bergman", KnownFor: "Persona · The Seventh Seal", Era: "classic"},
			{ID: 5602, Name: "David Lynch", KnownFor: "Mulholland Drive · Blue Velvet", Era: "contemporary"},
		},
	}

	// 1. Home (desktop + minimum window size)
	homeApp := NewApp(api.DefaultConfig(), nil, nil)
	homeApp.home = sampleHome
	homeApp.home.Spotlight = append(homeApp.home.Spotlight,
		api.SpotlightItem{ID: 680, MediaType: "movie", Title: "Pulp Fiction", ReleaseDate: "1994-10-14", VoteAverage: 8.5},
		api.SpotlightItem{ID: 155, MediaType: "movie", Title: "The Dark Knight", ReleaseDate: "2008-07-18", VoteAverage: 8.5},
		api.SpotlightItem{ID: 496243, MediaType: "movie", Title: "Parasite", ReleaseDate: "2019-05-30", VoteAverage: 8.5},
	)
	save("home_1280x800.png", homeApp, 1280, 800)
	save("home_960x600.png", homeApp, 960, 600)

	// 2. Movie Detail (expanded hero + Criterion watched progress bar + typographic cast links)
	movieApp := NewApp(api.DefaultConfig(), nil, nil)
	movieApp.route = navEntry{kind: routeMovie, id: 278}
	movieApp.titleProgress[titleProgressKey("movie", 278, 0, 0)] = 42*time.Minute + 15*time.Second
	movieApp.movie = &api.MovieDetails{
		ID:          278,
		Title:       "The Shawshank Redemption",
		Tagline:     "Fear can hold you prisoner. Hope can set you free.",
		ReleaseDate: "1994-09-23",
		Runtime:     142,
		VoteAverage: 8.7,
		Genres:      []api.Genre{{ID: 18, Name: "Drama"}, {ID: 80, Name: "Crime"}},
		Overview:    "Imprisoned in the 1940s for the double murder of his wife and her lover, Andy Dufresne begins a new life at Shawshank prison.",
		Credits: &api.Credits{
			Crew: []api.CrewMember{{ID: 4027, Name: "Frank Darabont", Job: "Director"}},
			Cast: []api.CastMember{
				{ID: 504, Name: "Tim Robbins", Character: "Andy Dufresne"},
				{ID: 192, Name: "Morgan Freeman", Character: "Ellis Boyd 'Red' Redding"},
				{ID: 6573, Name: "Bob Gunton", Character: "Warden Norton"},
			},
		},
	}
	save("movie_1280x800.png", movieApp, 1280, 800)

	// 2b. Movie Detail with tiny resume position (like Harakiri 00:26 / 2h 15m)
	harakiriApp := NewApp(api.DefaultConfig(), nil, nil)
	harakiriApp.route = navEntry{kind: routeMovie, id: 14537}
	harakiriApp.titleProgress[titleProgressKey("movie", 14537, 0, 0)] = 26 * time.Second
	harakiriApp.movie = &api.MovieDetails{
		ID:          14537,
		Title:       "Harakiri",
		Tagline:     "What befalls others today, may be your own fate tomorrow.",
		ReleaseDate: "1962-09-16",
		Runtime:     135,
		VoteAverage: 8.5,
		Genres:      []api.Genre{{ID: 28, Name: "Action"}, {ID: 18, Name: "Drama"}, {ID: 36, Name: "History"}},
		Overview:    "Down-on-his-luck veteran Tsugumo Hanshirō enters the courtyard of the prosperous House of Iyi hoping to find a place to commit seppuku.",
		Credits: &api.Credits{
			Crew: []api.CrewMember{{ID: 76978, Name: "Masaki Kobayashi", Job: "Director"}},
			Cast: []api.CastMember{
				{ID: 20361, Name: "Tatsuya Nakadai", Character: "Tsugumo Hanshirō"},
				{ID: 112687, Name: "Akira Ishihama", Character: "Chijiiwa Motome"},
				{ID: 20362, Name: "Shima Iwashita", Character: "Miho"},
			},
		},
	}
	save("movie_harakiri_resume_1280x800.png", harakiriApp, 1280, 800)

	// 3. Settings modal at minimum 960x600
	setApp := NewApp(api.DefaultConfig(), nil, nil)
	setApp.home = sampleHome
	setApp.openSettings()
	save("settings_960x600.png", setApp, 960, 600)

	// 4. Player buffering overlay (frameless Criterion ring + hairline progress)
	bufApp := NewApp(api.DefaultConfig(), nil, nil)
	bufApp.route = navEntry{kind: routePlayer}
	bufApp.playerTitle = "Stalker"
	bufApp.activeQuality = "1080p"
	bufApp.playerStarting = true
	bufApp.playerStartStatus = "Connecting · Attempt 1 / 4"
	bufApp.attemptIdx = 1
	bufApp.attemptTotal = 4
	save("player_buffering_1280x800.png", bufApp, 1280, 800)

	// 5. Player with episode sidebar open
	tvApp := NewApp(api.DefaultConfig(), nil, nil)
	tvApp.route = navEntry{kind: routePlayer}
	tvApp.playerKind = "episode"
	tvApp.playerMediaID = 1396
	tvApp.playerSeason = 1
	tvApp.playerEpisode = 1
	tvApp.playerTitle = "Breaking Bad · S01E01 — Pilot"
	tvApp.playerEpisodes = []api.Episode{
		{EpisodeNumber: 1, SeasonNumber: 1, Name: "Pilot", Runtime: 58},
		{EpisodeNumber: 2, SeasonNumber: 1, Name: "Cat's in the Bag...", Runtime: 48},
		{EpisodeNumber: 3, SeasonNumber: 1, Name: "...And the Bag's in the River", Runtime: 48},
	}
	tvApp.showEpisodeSidebar = true
	tvApp.resumePos = 18 * time.Second
	save("player_sidebar_1280x800.png", tvApp, 1280, 800)

	// 6. Player with Subtitles popover open
	subApp := NewApp(api.DefaultConfig(), nil, nil)
	subApp.route = navEntry{kind: routePlayer}
	subApp.playerTitle = "Stalker"
	subApp.showSubMenu = true
	subApp.subIdx = -1
	subApp.subtitles = []api.SubtitleItem{
		{Language: "en", Label: "English"},
		{Language: "en", Label: "English #2"},
		{Language: "en", Label: "English #3"},
		{Language: "id", Label: "Indonesian"},
	}
	save("player_subtitles_1280x800.png", subApp, 1280, 800)
	save("player_subtitles_960x600.png", subApp, 960, 600)

	// 7. Movie Detail with Download Quality Picker modal open
	dlApp := NewApp(api.DefaultConfig(), nil, nil)
	dlApp.route = navEntry{kind: routeMovie, id: 278}
	dlApp.movie = movieApp.movie
	dlApp.movieMagnets = []api.MagnetResult{
		{Title: "Shawshank 2160p", Quality: "2160p", Size: 6800000000, Seeders: 42, MagnetURI: "magnet:?xt=urn:btih:1111111111111111111111111111111111111111"},
		{Title: "Shawshank 1080p", Quality: "1080p", Size: 2100000000, Seeders: 120, MagnetURI: "magnet:?xt=urn:btih:2222222222222222222222222222222222222222"},
		{Title: "Shawshank 720p", Quality: "720p", Size: 1100000000, Seeders: 80, MagnetURI: "magnet:?xt=urn:btih:3333333333333333333333333333333333333333"},
	}
	dlApp.showDownloadMenu = true
	dlApp.downloadMenuMovieID = 278
	save("movie_download_modal_1280x800.png", dlApp, 1280, 800)

	// 7b. Movie Detail Download Quality Picker with disk cache enabled
	tmpEng, err := streamer.New(streamer.Options{
		CacheDir:      t.TempDir(),
		CacheMaxBytes: 1 << 30,
	})
	if err == nil {
		defer tmpEng.Close()
		qualApp := NewApp(api.DefaultConfig(), nil, tmpEng)
		qualApp.route = navEntry{kind: routeMovie, id: 278}
		qualApp.movie = movieApp.movie
		qualApp.movieMagnets = dlApp.movieMagnets
		qualApp.showDownloadMenu = true
		qualApp.downloadMenuMovieID = 278
		save("movie_download_modal_qualities_1280x800.png", qualApp, 1280, 800)
	} else {
		t.Logf("skipping quality picker snapshot: %v", err)
	}

	// 8. Library Downloaded tab
	libApp := NewApp(api.DefaultConfig(), nil, nil)
	libApp.route = navEntry{kind: routeLibrary}
	libApp.libraryFilter = "downloaded"
	save("library_downloaded_1280x800.png", libApp, 1280, 800)

	// 8b. Library Delete warning modal
	libDelApp := NewApp(api.DefaultConfig(), nil, nil)
	libDelApp.route = navEntry{kind: routeLibrary}
	libDelApp.libraryFilter = "downloaded"
	libDelApp.openDeleteConfirm("abc123", "LA BOLA NEGRA", 2544768122)
	save("library_delete_modal_1280x800.png", libDelApp, 1280, 800)

	// 9. Home with live Search Preview dropdown open under nav search box
	spApp := NewApp(api.DefaultConfig(), nil, nil)
	spApp.home = sampleHome
	spApp.navSearch = "All of a Sudden"
	spApp.searchPreviewOpen = true
	spApp.searchPreviewQuery = "All of a Sudden"
	spApp.searchPreviewResults = []api.SearchResult{
		{ID: 380259, MediaType: "movie", Title: "All of a Sudden", ReleaseDate: "2016-02-11", VoteAverage: 6.4},
		{ID: 215845, MediaType: "movie", Title: "All of a Sudden", ReleaseDate: "1919-01-01", VoteAverage: 5.5},
		{ID: 1396, MediaType: "tv", Name: "All of a Sudden (Series)", FirstAirDate: "2022-05-01", VoteAverage: 7.8},
		{ID: 5026, MediaType: "person", Name: "Akira Kurosawa", KnownForDepartment: "Directing"},
	}
	save("search_preview_1280x800.png", spApp, 1280, 800)
}
