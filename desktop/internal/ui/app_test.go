package ui

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

func TestFormattingHelpers(t *testing.T) {
	if got := formatRuntime(128); got != "2h 8m" {
		t.Fatalf("formatRuntime(128) = %q, want 2h 8m", got)
	}
	if got := formatRuntime(45); got != "45m" {
		t.Fatalf("formatRuntime(45) = %q, want 45m", got)
	}
	if got := formatDurationClock(3725 * time.Second); got != "01:02:05" {
		t.Fatalf("formatDurationClock = %q, want 01:02:05", got)
	}
	if got := formatDurationClock(74 * time.Second); got != "01:14" {
		t.Fatalf("formatDurationClock = %q, want 01:14", got)
	}
	if got := formatRate(4 * 1024 * 1024); got != "4.0 MB/s" {
		t.Fatalf("formatRate = %q, want 4.0 MB/s", got)
	}
	if got := formatBytes(48 * 1024 * 1024); got != "48.0 MB" {
		t.Fatalf("formatBytes = %q, want 48.0 MB", got)
	}
}

func TestFilterSearchResults(t *testing.T) {
	results := []api.SearchResult{
		{ID: 1, MediaType: "movie", Title: "Stalker"},
		{ID: 2, MediaType: "tv", Name: "Twin Peaks"},
		{ID: 3, MediaType: "person", Name: "Tilda Swinton", KnownForDepartment: "Acting"},
		{ID: 4, MediaType: "person", Name: "Andrei Tarkovsky", KnownForDepartment: "Directing"},
	}

	if got := len(filterSearchResults(results, "films")); got != 1 {
		t.Fatalf("films count = %d, want 1", got)
	}
	if got := len(filterSearchResults(results, "series")); got != 1 {
		t.Fatalf("series count = %d, want 1", got)
	}
	actors := filterSearchResults(results, "actors")
	if len(actors) != 1 || actors[0].Name != "Tilda Swinton" {
		t.Fatalf("actors = %+v, want Tilda Swinton", actors)
	}
	dirs := filterSearchResults(results, "directors")
	if len(dirs) != 1 || dirs[0].Name != "Andrei Tarkovsky" {
		t.Fatalf("directors = %+v, want Andrei Tarkovsky", dirs)
	}
	if got := len(filterSearchResults(results, "artists")); got != 2 {
		t.Fatalf("artists count = %d, want 2", got)
	}
}

func TestSplitPersonCredits(t *testing.T) {
	credits := []api.PersonCredit{
		{ID: 10, MediaType: "movie", Title: "In the Mood for Love"},
		{ID: 10, MediaType: "movie", Title: "In the Mood for Love"},
		{ID: 20, MediaType: "tv", Name: "The Sopranos"},
		{ID: 30, MediaType: "movie", Title: "Chungking Express"},
	}
	films, series := splitPersonCredits(credits)
	if len(films) != 2 {
		t.Fatalf("films len = %d, want 2", len(films))
	}
	if len(series) != 1 {
		t.Fatalf("series len = %d, want 1", len(series))
	}
}

func TestSourcePlanDefaultsHighestSeedsAndFailover(t *testing.T) {
	raw := []api.MagnetResult{
		{InfoHash: "4k-low", Title: "Film.2024.2160p.WEB-DL", Quality: "2160p", Seeders: 12, MagnetURI: "magnet:?xt=urn:btih:4k-low"},
		{InfoHash: "1080-low", Title: "Film.2024.1080p.WEB-DL", Quality: "1080p", Seeders: 15, MagnetURI: "magnet:?xt=urn:btih:1080-low"},
		{InfoHash: "1080-top", Title: "Film.2024.1080p.BluRay", Quality: "1080p", Seeders: 240, MagnetURI: "magnet:?xt=urn:btih:1080-top"},
		{InfoHash: "720-top", Title: "Film.2024.720p.WEB-DL", Quality: "720p", Seeders: 95, MagnetURI: "magnet:?xt=urn:btih:720-top"},
		{InfoHash: "720-mid", Title: "Film.2024.720p.BRRip", Quality: "720p", Seeders: 40, MagnetURI: "magnet:?xt=urn:btih:720-mid"},
	}

	plan := BuildSourcePlan(raw)
	if got := plan.DefaultQuality(); got != "1080p" {
		t.Fatalf("DefaultQuality() = %q, want 1080p", got)
	}

	// Queue must start with highest-seeded 1080p, then second 1080p, then 720p, then 4K.
	q := plan.Queue("1080p", true)
	if len(q) != 5 {
		t.Fatalf("Queue len = %d, want 5", len(q))
	}
	wantOrder := []string{"1080-top", "1080-low", "720-top", "720-mid", "4k-low"}
	for i, want := range wantOrder {
		if q[i].Magnet.InfoHash != want {
			t.Fatalf("queue[%d] = %q, want %q", i, q[i].Magnet.InfoHash, want)
		}
	}

	// If top 1080p fails and second 1080p succeeds, switching away and back
	// must immediately prefer the proven working 1080p candidate and skip failed.
	plan.MarkFailed(q[0])
	plan.MarkWorking(q[1])

	qBack := plan.Queue("1080p", false)
	if len(qBack) != 1 || qBack[0].Magnet.InfoHash != "1080-low" {
		t.Fatalf("1080p queue after failover = %+v, want [1080-low]", qBack)
	}

	// Exhausting every source produces an empty queue so player informs user cleanly.
	for _, c := range plan.Queue("1080p", true) {
		plan.MarkFailed(c)
	}
	if rem := plan.Queue("1080p", true); len(rem) != 0 {
		t.Fatalf("expected empty queue after all failed, got %d", len(rem))
	}
}

func TestSourcePlanSweetSpotSizeRanking(t *testing.T) {
	const (
		miB = uint64(1 << 20)
		giB = uint64(1 << 30)
	)
	raw := []api.MagnetResult{
		{InfoHash: "fake-tiny", Title: "Movie.2026.1080p.WEB-DL", Quality: "1080p", Seeders: 500, Size: 50 * miB, MagnetURI: "magnet:?xt=urn:btih:fake-tiny"},
		{InfoHash: "huge-cam", Title: "Movie.2026.1080p.CAM.mp4", Quality: "1080p", Seeders: 600, Size: 5*giB + 500*miB, MagnetURI: "magnet:?xt=urn:btih:huge-cam"},
		{InfoHash: "tier1-cam", Title: "Movie.2026.1080p.HDCAM.mp4", Quality: "1080p", Seeders: 200, Size: 1*giB + 500*miB, MagnetURI: "magnet:?xt=urn:btih:tier1-cam"},
		{InfoHash: "tier1-bigger", Title: "Movie.2026.1080p.BluRay", Quality: "1080p", Seeders: 400, Size: 2*giB + 400*miB, MagnetURI: "magnet:?xt=urn:btih:tier1-bigger"},
		{InfoHash: "tier1-best", Title: "Movie.2026.1080p.WEBRip", Quality: "1080p", Seeders: 80, Size: 1*giB + 800*miB, MagnetURI: "magnet:?xt=urn:btih:tier1-best"},
		{InfoHash: "tier1-midseeds", Title: "Movie.2026.1080p.WEB-DL", Quality: "1080p", Seeders: 20, Size: 1*giB + 400*miB, MagnetURI: "magnet:?xt=urn:btih:tier1-midseeds"},
		{InfoHash: "tier2-mid", Title: "Movie.2026.1080p.WEB-DL", Quality: "1080p", Seeders: 300, Size: 3*giB + 500*miB, MagnetURI: "magnet:?xt=urn:btih:tier2-mid"},
		{InfoHash: "low-seeds", Title: "Movie.2026.1080p.WEB-DL", Quality: "1080p", Seeders: 10, Size: 1*giB + 600*miB, MagnetURI: "magnet:?xt=urn:btih:low-seeds"},
		{InfoHash: "720-big", Title: "Movie.2026.720p.BluRay", Quality: "720p", Seeders: 300, Size: 2 * giB, MagnetURI: "magnet:?xt=urn:btih:720-big"},
		{InfoHash: "720-sweet", Title: "Movie.2026.720p.WEBRip", Quality: "720p", Seeders: 60, Size: 950 * miB, MagnetURI: "magnet:?xt=urn:btih:720-sweet"},
	}

	plan := BuildSourcePlan(raw)

	q1080 := plan.Queue("1080p", false)
	want1080 := []string{
		"tier1-best",     // Tier 1 non-CAM, >=30 seeds, smallest (1.8 GiB)
		"tier1-bigger",   // Tier 1 non-CAM, >=30 seeds, 2.4 GiB
		"tier1-midseeds", // Tier 1 non-CAM, 16-29 seeds
		"tier1-cam",      // Tier 1 CAM
		"tier2-mid",      // Tier 2 (3.5 GiB)
		"huge-cam",       // Tier 3 (5.5 GiB)
		"fake-tiny",      // Tier 4 (<300 MiB sample/fake)
		"low-seeds",      // Tier 4 (<=15 seeds)
	}
	if len(q1080) != len(want1080) {
		t.Fatalf("1080p queue len = %d, want %d", len(q1080), len(want1080))
	}
	for i, want := range want1080 {
		if q1080[i].Magnet.InfoHash != want {
			t.Fatalf("1080p[%d] = %q, want %q", i, q1080[i].Magnet.InfoHash, want)
		}
	}

	q720 := plan.Queue("720p", false)
	if len(q720) != 2 || q720[0].Magnet.InfoHash != "720-sweet" {
		t.Fatalf("expected 720-sweet (950 MiB, 60S) ahead of 720-big (2 GiB, 300S), got %+v", q720)
	}
}

func TestQualitySwitchPreservesResumePosition(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.playerKey = "movie:27205"
	app.resumePos = 14*time.Minute + 32*time.Second
	app.activeQuality = "1080p"
	app.sources = BuildSourcePlan([]api.MagnetResult{
		{InfoHash: "a", Quality: "1080p", Seeders: 100, MagnetURI: "magnet:?xt=urn:btih:a"},
		{InfoHash: "b", Quality: "720p", Seeders: 80, MagnetURI: "magnet:?xt=urn:btih:b"},
	})

	app.switchQuality("720p")
	if app.pendingSeek != 14*time.Minute+32*time.Second {
		t.Fatalf("pendingSeek = %v, want 14m32s", app.pendingSeek)
	}
	if app.titleProgress["movie:27205"] != 14*time.Minute+32*time.Second {
		t.Fatalf("titleProgress = %v, want 14m32s", app.titleProgress["movie:27205"])
	}

	// Switching back immediately while still loading must NOT lose the timestamp.
	app.switchQuality("1080p")
	if app.pendingSeek != 14*time.Minute+32*time.Second {
		t.Fatalf("pendingSeek after rapid switch back = %v, want 14m32s", app.pendingSeek)
	}
}

func TestHomeAndNavigationRender(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.home = &api.HomeCatalogResponse{
		Spotlight: []api.SpotlightItem{
			{ID: 1, MediaType: "movie", Title: "Solaris", Overview: "A psychologist sent to a space station.", ReleaseDate: "1972-03-20", VoteAverage: 8.1},
			{ID: 2, MediaType: "movie", Title: "Stalker", Overview: "A guide leads two men through the Zone.", ReleaseDate: "1979-05-13", VoteAverage: 8.3},
		},
		Shelves: []api.ShelfPayload{
			{
				Slug:      "critically-acclaimed",
				Title:     "Critically Acclaimed",
				MediaType: "movie",
				Items: []api.SearchResult{
					{ID: 1, MediaType: "movie", Title: "Solaris", ReleaseDate: "1972-03-20", VoteAverage: 8.1},
					{ID: 2, MediaType: "movie", Title: "Stalker", ReleaseDate: "1979-05-13", VoteAverage: 8.3},
				},
			},
		},
		Directors: []api.DirectorCard{
			{ID: 99, Name: "Andrei Tarkovsky", KnownFor: "Solaris, Stalker", FilmCount: 7},
		},
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"ORBIT", "Solaris", "PLAY", "Critically Acclaimed", "Andrei Tarkovsky"} {
		if !tt.HasText(want) {
			t.Errorf("expected text %q on home screen, got texts: %v", want, tt.Texts())
		}
	}

	// Ensure torrent jargon is completely hidden from the user.
	for _, forbidden := range []string{"STREAM MAGNET", "PEERS", "RING"} {
		if tt.HasText(forbidden) {
			t.Errorf("unexpected torrent jargon %q shown on home screen", forbidden)
		}
	}

	// Switch hero dot to Slide 2
	if err := tt.Click("Slide 2"); err != nil {
		t.Fatalf("click Slide 2: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Stalker") {
		t.Fatalf("expected Stalker after switching hero to Slide 2")
	}

	// Open settings modal via accessible label
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("click Settings: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"Server", "Cache", "OFF (RAM)", "2 GB", "5 GB", "10 GB", "20 GB"} {
		if !tt.HasText(want) {
			t.Errorf("expected %q in settings modal, got texts: %v", want, tt.Texts())
		}
	}
}

func TestLibraryViewRender(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routeLibrary}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"LIBRARY", "Library", "ALL", "SAVED", "CACHED", "Disk cache is off.", "SETTINGS"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on library view, got texts: %v", want, tt.Texts())
		}
	}

	if err := tt.Click("SAVED"); err != nil {
		t.Fatalf("click SAVED tab: %v", err)
	}
	tt.Frame()
	if app.libraryFilter != "saved" {
		t.Fatalf("libraryFilter = %q, want saved", app.libraryFilter)
	}

	if err := tt.Click("CACHED"); err != nil {
		t.Fatalf("click CACHED tab: %v", err)
	}
	tt.Frame()
	if app.libraryFilter != "cached" {
		t.Fatalf("libraryFilter = %q, want cached", app.libraryFilter)
	}

	// Navigating via top nav LIBRARY button
	app.route = navEntry{kind: routeHome}
	app.home = &api.HomeCatalogResponse{}
	tt.Frame()
	if err := tt.Click("LIBRARY"); err != nil {
		t.Fatalf("click nav LIBRARY: %v", err)
	}
	tt.Frame()
	if app.route.kind != routeLibrary {
		t.Fatalf("expected routeLibrary after clicking LIBRARY, got %v", app.route.kind)
	}
}

func TestPlayerCannotPlayRender(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routePlayer}
	app.playerTitle = "Solaris"
	app.playerErr = "Server could not respond."
	app.activeQuality = "1080p"
	app.sources = BuildSourcePlan([]api.MagnetResult{
		{InfoHash: "a", Quality: "1080p", Seeders: 100, MagnetURI: "magnet:?xt=urn:btih:a"},
		{InfoHash: "b", Quality: "1080p", Seeders: 80, MagnetURI: "magnet:?xt=urn:btih:b"},
	})
	app.activeCand = app.sources.Queue("1080p", false)[0]

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()
	if !tt.HasText("Server could not respond.") || !tt.HasText("NEXT SERVER") || !tt.HasText("RETRY") {
		t.Fatalf("expected Server could not respond with NEXT SERVER and RETRY buttons, got: %v", tt.Texts())
	}
}

func TestMovieDetailPlayButtonClickable(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routeMovie, id: 424}
	app.movie = &api.MovieDetails{
		ID:           424,
		Title:        "Schindler's List",
		BackdropPath: "/backdrop.jpg",
		PosterPath:   "/poster.jpg",
		ReleaseDate:  "1993-12-15",
		Runtime:      195,
		VoteAverage:  8.6,
		Overview:     "The true story of how businessman Oskar Schindler saved over a thousand Jewish lives.",
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"Schindler's List", "1993", "PLAY"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on movie detail screen, got: %v", want, tt.Texts())
		}
	}
	if err := tt.Click("PLAY"); err != nil {
		t.Fatalf("PLAY button not clickable on movie detail: %v", err)
	}
	tt.Frame()
	if app.route.kind != routePlayer {
		t.Fatalf("expected routePlayer after clicking PLAY, got %v", app.route.kind)
	}
}

func TestServerSwitchInSameQualityPreservesResumeAndOrder(t *testing.T) {
	raw := []api.MagnetResult{
		{InfoHash: "1080-1", Quality: "1080p", Seeders: 300, Size: 2 << 30, MagnetURI: "magnet:?xt=urn:btih:1080-1"},
		{InfoHash: "1080-2", Quality: "1080p", Seeders: 180, Size: 3 << 30, MagnetURI: "magnet:?xt=urn:btih:1080-2"},
		{InfoHash: "1080-3", Quality: "1080p", Seeders: 90, Size: 4 << 30, MagnetURI: "magnet:?xt=urn:btih:1080-3"},
		{InfoHash: "720-1", Quality: "720p", Seeders: 200, Size: 1 << 30, MagnetURI: "magnet:?xt=urn:btih:720-1"},
	}
	plan := BuildSourcePlan(raw)

	cands := plan.CandidatesForQuality("1080p")
	if len(cands) != 3 {
		t.Fatalf("1080p candidates len = %d, want 3", len(cands))
	}
	if num, tot := plan.ServerNumber("1080p", cands[1].Key); num != 2 || tot != 3 {
		t.Fatalf("ServerNumber = (%d,%d), want (2,3)", num, tot)
	}

	next, ok := plan.NextCandidateInQuality("1080p", cands[0].Key)
	if !ok || next.Magnet.InfoHash != "1080-2" {
		t.Fatalf("NextCandidateInQuality from 1080-1 = %+v (ok=%v), want 1080-2", next, ok)
	}

	// QueueFromCandidate puts explicitly chosen server first and stays in 1080p.
	q := plan.QueueFromCandidate("1080p", cands[2].Key)
	if len(q) != 3 || q[0].Magnet.InfoHash != "1080-3" || q[1].Magnet.InfoHash != "1080-1" || q[2].Magnet.InfoHash != "1080-2" {
		t.Fatalf("QueueFromCandidate order = %+v", q)
	}

	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routePlayer}
	app.playerKey = "movie:27205"
	app.playerTitle = "Inception"
	app.resumePos = 22*time.Minute + 10*time.Second
	app.sources = plan
	app.activeQuality = "1080p"
	app.activeCand = cands[0]

	app.switchNextServer()
	if app.activeCand.Magnet.InfoHash != "1080-2" {
		t.Fatalf("activeCand after switchNextServer = %q, want 1080-2", app.activeCand.Magnet.InfoHash)
	}
	if app.activeQuality != "1080p" {
		t.Fatalf("activeQuality changed to %q, want 1080p", app.activeQuality)
	}
	if app.pendingSeek != 22*time.Minute+10*time.Second {
		t.Fatalf("pendingSeek = %v, want 22m10s", app.pendingSeek)
	}
}

func TestPlayerAttemptStatusCornerProgressAndServerPanelRender(t *testing.T) {
	plan := BuildSourcePlan([]api.MagnetResult{
		{InfoHash: "1080-1", Quality: "1080p", Seeders: 300, Size: 2147483648, MagnetURI: "magnet:?xt=urn:btih:1080-1"},
		{InfoHash: "1080-2", Quality: "1080p", Seeders: 150, Size: 3221225472, MagnetURI: "magnet:?xt=urn:btih:1080-2"},
	})
	cands := plan.CandidatesForQuality("1080p")

	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routePlayer}
	app.playerTitle = "Inception"
	app.sources = plan
	app.activeQuality = "1080p"
	app.activeCand = cands[0]
	app.playerStarting = true
	app.attemptIdx = 2
	app.attemptTotal = 5
	app.playerStartStatus = "Connecting · Attempt 2 / 5"
	app.showServerMenu = true

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"Connecting · Attempt 2 / 5", "1080p · Attempt 2/5", "Servers · 1080p", "Server 1", "Server 2"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in player UI, got texts: %v", want, tt.Texts())
		}
	}
	if tt.HasText("NEXT SERVER") {
		t.Fatalf("did not expect NEXT SERVER button on loading/buffering card")
	}
	if tt.HasText("Next →") {
		t.Fatalf("did not expect Next → button in Servers popup header")
	}

	// Close button dismisses server popup
	if err := tt.Click("Close Servers · 1080p"); err != nil {
		t.Fatalf("click server close button: %v", err)
	}
	tt.Frame()
	if app.showServerMenu {
		t.Fatalf("expected showServerMenu=false after clicking close button")
	}

	// Clicking outside dismisses popup
	app.showServerMenu = true
	tt.Frame()
	if err := tt.Click("Dismiss menu"); err != nil {
		t.Fatalf("click outside menu backdrop: %v", err)
	}
	tt.Frame()
	if app.showServerMenu {
		t.Fatalf("expected showServerMenu=false after clicking outside")
	}

	// Once playback starts, progress pill collapses to a toggleable STATS button
	app.playerStarting = false
	app.showStreamStats = false
	tt.Frame()
	if !tt.HasText("STATS") {
		t.Fatalf("expected STATS toggle button when playing, got: %v", tt.Texts())
	}
	if err := tt.Click("Show stream stats"); err != nil {
		t.Fatalf("click Show stream stats: %v", err)
	}
	tt.Frame()
	if !app.showStreamStats || !tt.HasText("1080p · S1/2") {
		t.Fatalf("expected expanded stream stats pill after toggle, got: %v", tt.Texts())
	}
	if err := tt.Click("Hide stream stats"); err != nil {
		t.Fatalf("click Hide stream stats: %v", err)
	}
	tt.Frame()
	if app.showStreamStats || !tt.HasText("STATS") {
		t.Fatalf("expected STATS button again after collapsing, got: %v", tt.Texts())
	}
}

func TestPlayerSpeedPanelUpdatesPlaybackRate(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routePlayer}
	app.playerTitle = "Stalker"
	app.showSpeedMenu = true

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"Speed", "0.25x", "0.5x", "1x", "1.25x", "2x", "3x", "4x", "5x"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in speed panel, got: %v", want, tt.Texts())
		}
	}

	if err := tt.Click("5x"); err != nil {
		t.Fatalf("click 5x speed preset: %v", err)
	}
	tt.Frame()
	if app.playbackRate != 5.0 {
		t.Fatalf("playbackRate = %v, want 5.0", app.playbackRate)
	}

	if err := tt.Click("0.25x"); err != nil {
		t.Fatalf("click 0.25x speed preset: %v", err)
	}
	tt.Frame()
	if app.playbackRate != 0.25 {
		t.Fatalf("playbackRate = %v, want 0.25", app.playbackRate)
	}

	if err := tt.Click("Close Speed"); err != nil {
		t.Fatalf("click Close Speed: %v", err)
	}
	tt.Frame()
	if app.showSpeedMenu {
		t.Fatalf("expected showSpeedMenu=false after closing")
	}

	// Step helper bounds and formatting
	app.setPlaybackRate(9.0)
	if app.playbackRate != 5.0 {
		t.Fatalf("expected clamped max 5.0, got %v", app.playbackRate)
	}
	app.setPlaybackRate(0.1)
	if app.playbackRate != 0.25 {
		t.Fatalf("expected clamped min 0.25, got %v", app.playbackRate)
	}
	if got := formatRateLabel(2.5); got != "2.5x" {
		t.Fatalf("formatRateLabel(2.5) = %q, want 2.5x", got)
	}
}

func TestPlayerSubtitlesPanelControls(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routePlayer}
	app.playerTitle = "Solaris"
	app.showSubMenu = true
	app.customSubName = "solaris.en.srt"
	app.subIdx = -2

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"Subtitles", "Load File…", "solaris.en.srt", "Sync", "Size", "Pos"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in subtitles panel, got: %v", want, tt.Texts())
		}
	}

	if err := tt.Click("−0.5s"); err != nil {
		t.Fatalf("click −0.5s: %v", err)
	}
	tt.Frame()
	if app.subOffset != -500*time.Millisecond {
		t.Fatalf("subOffset = %v, want -500ms", app.subOffset)
	}

	if err := tt.Click("+0.5s"); err != nil {
		t.Fatalf("click +0.5s: %v", err)
	}
	tt.Frame()
	if app.subOffset != 0 {
		t.Fatalf("subOffset = %v, want 0", app.subOffset)
	}

	if err := tt.Click("L"); err != nil {
		t.Fatalf("click size L: %v", err)
	}
	tt.Frame()
	if app.subFontSize != 26 {
		t.Fatalf("subFontSize = %v, want 26", app.subFontSize)
	}

	if err := tt.Click("High"); err != nil {
		t.Fatalf("click pos High: %v", err)
	}
	tt.Frame()
	if app.subBottom != 154 {
		t.Fatalf("subBottom = %v, want 154", app.subBottom)
	}
}

func TestPlayerEpisodeSidebarToggleAndWatchedBadge(t *testing.T) {
	store := api.LoadWatchedFromPath(filepath.Join(t.TempDir(), "watched.json"))
	if err := store.MarkEpisodeWatched(95396, 1, 1); err != nil {
		t.Fatalf("MarkEpisodeWatched: %v", err)
	}

	app := NewApp(api.DefaultConfig(), nil, nil)
	app.watched = store
	app.route = navEntry{kind: routePlayer}
	app.playerKind = "episode"
	app.playerMediaID = 95396
	app.playerSeason = 1
	app.playerEpisode = 2
	app.playerShowName = "Severance"
	app.playerTitle = "Severance · S01E02 — Half Loop"
	app.playerBatchMode = true
	app.playerEpisodes = []api.Episode{
		{EpisodeNumber: 1, SeasonNumber: 1, Name: "Good News About Hell"},
		{EpisodeNumber: 2, SeasonNumber: 1, Name: "Half Loop"},
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	// Collapsed handle "<" is visible
	if err := tt.Click("Show episodes"); err != nil {
		t.Fatalf("click Show episodes handle: %v", err)
	}
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if !app.showEpisodeSidebar {
		t.Fatalf("expected showEpisodeSidebar=true after clicking <")
	}

	for _, want := range []string{"Season 1", "BATCH", "Good News About Hell", "Half Loop", "WATCHED"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in episode sidebar, got: %v", want, tt.Texts())
		}
	}

	// Collapse back with ">"
	if err := tt.Click("Hide episodes"); err != nil {
		t.Fatalf("click Hide episodes button: %v", err)
	}
	tt.Frame()
	if app.showEpisodeSidebar {
		t.Fatalf("expected showEpisodeSidebar=false after clicking >")
	}
}

func TestSourcePlanSeasonPackRanking(t *testing.T) {
	const giB = uint64(1 << 30)
	raw := []api.MagnetResult{
		{
			InfoHash:  "pack-12gb",
			Title:     "Severance.S01.Complete.1080p.WEB-DL",
			Quality:   "1080p",
			PackType:  "season",
			Seeders:   100,
			Size:      12 * giB,
			MagnetURI: "magnet:?xt=urn:btih:pack-12gb",
		},
		{
			InfoHash:  "pack-40gb",
			Title:     "Severance.S01.Remux.1080p.BluRay",
			Quality:   "1080p",
			PackType:  "season",
			Seeders:   250,
			Size:      40 * giB,
			MagnetURI: "magnet:?xt=urn:btih:pack-40gb",
		},
		{
			InfoHash:  "pack-70gb",
			Title:     "Severance.S01.Huge.1080p.BluRay",
			Quality:   "1080p",
			PackType:  "batch",
			Seeders:   300,
			Size:      70 * giB,
			MagnetURI: "magnet:?xt=urn:btih:pack-70gb",
		},
		{
			InfoHash:  "pack-dead",
			Title:     "Severance.S01.Low.1080p.WEB-DL",
			Quality:   "1080p",
			PackType:  "season",
			Seeders:   8,
			Size:      10 * giB,
			MagnetURI: "magnet:?xt=urn:btih:pack-dead",
		},
	}

	if got := sourceStreamTier("1080p", raw[0]); got != 1 {
		t.Fatalf("12 GB season pack (100 seeds) tier = %d, want 1", got)
	}
	if got := sourceStreamTier("1080p", raw[1]); got != 2 {
		t.Fatalf("40 GB season pack (250 seeds) tier = %d, want 2", got)
	}
	if got := sourceStreamTier("1080p", raw[2]); got != 3 {
		t.Fatalf("70 GB batch pack (300 seeds) tier = %d, want 3", got)
	}
	if got := sourceStreamTier("1080p", raw[3]); got != 4 {
		t.Fatalf("low-seed season pack (8 seeds) tier = %d, want 4", got)
	}

	plan := BuildSourcePlan(raw)
	q := plan.Queue("1080p", false)
	want := []string{"pack-12gb", "pack-40gb", "pack-70gb", "pack-dead"}
	if len(q) != len(want) {
		t.Fatalf("season pack queue len = %d, want %d", len(q), len(want))
	}
	for i, ih := range want {
		if q[i].Magnet.InfoHash != ih {
			t.Fatalf("queue[%d] = %q, want %q", i, q[i].Magnet.InfoHash, ih)
		}
	}
}

func TestPlayerEpisodeSidebarThumbnailsAndClickOutside(t *testing.T) {
	store := api.LoadWatchedFromPath(filepath.Join(t.TempDir(), "watched.json"))
	if err := store.MarkEpisodeWatched(1396, 1, 1); err != nil {
		t.Fatalf("MarkEpisodeWatched: %v", err)
	}

	app := NewApp(api.DefaultConfig(), nil, nil)
	app.watched = store
	app.route = navEntry{kind: routePlayer}
	app.playerKind = "episode"
	app.playerMediaID = 1396
	app.playerSeason = 1
	app.playerEpisode = 2
	app.playerShowName = "Breaking Bad"
	app.playerTitle = "Breaking Bad · S01E02 — Cat's in the Bag..."
	app.playerBatchMode = false
	app.playerEpisodes = []api.Episode{
		{EpisodeNumber: 1, SeasonNumber: 1, Name: "Pilot", StillPath: "/pilot.jpg"},
		{EpisodeNumber: 2, SeasonNumber: 1, Name: "Cat's in the Bag...", StillPath: ""},
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	// Open sidebar via right-edge handle.
	if err := tt.Click("Show episodes"); err != nil {
		t.Fatalf("click Show episodes: %v", err)
	}
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if !app.showEpisodeSidebar {
		t.Fatalf("expected showEpisodeSidebar=true after opening")
	}

	// Single-episode mode shows titles, fallback episode number "02" (empty StillPath), and WATCHED badge.
	for _, want := range []string{"Season 1", "Pilot", "Cat's in the Bag...", "02", "WATCHED"} {
		if !tt.HasText(want) {
			t.Fatalf("single-episode sidebar missing %q, got texts: %v", want, tt.Texts())
		}
	}

	// Clicking inside the sidebar (right edge, x=1120) must NOT close it.
	tt.ClickAt(1120, 120)
	tt.Frame()
	if !app.showEpisodeSidebar {
		t.Fatalf("expected clicking inside sidebar header to keep sidebar open")
	}

	// Clicking outside the sidebar on the video canvas MUST close it.
	tt.ClickAt(200, 400)
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if app.showEpisodeSidebar {
		t.Fatalf("expected showEpisodeSidebar=false after clicking outside sidebar")
	}

	// Verify batch mode sidebar renders cleanly and also dismisses via backdrop.
	app.playerBatchMode = true
	app.showEpisodeSidebar = true
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	for _, want := range []string{"BATCH", "Pilot", "Cat's in the Bag...", "WATCHED"} {
		if !tt.HasText(want) {
			t.Fatalf("batch sidebar missing %q, got texts: %v", want, tt.Texts())
		}
	}
	if err := tt.Click("Dismiss menu"); err != nil {
		t.Fatalf("click Dismiss menu backdrop: %v", err)
	}
	tt.Frame()
	if app.showEpisodeSidebar {
		t.Fatalf("expected showEpisodeSidebar=false after clicking Dismiss menu")
	}
}

func TestSettingsPrefetchNextEpisodeToggleAndSave(t *testing.T) {
	tmpCfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpCfg)
	t.Setenv("HOME", tmpCfg)

	cfg := api.DefaultConfig()
	if cfg.PrefetchNextEpisode {
		t.Fatalf("expected default PrefetchNextEpisode=false")
	}

	app := NewApp(cfg, nil, nil)
	app.home = &api.HomeCatalogResponse{}

	if app.settingsPrefetchNext {
		t.Fatalf("expected settingsPrefetchNext initialized to false")
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("click Settings: %v", err)
	}
	tt.Frame()

	if !tt.HasText("Pre-download next TV episode") {
		t.Fatalf("expected Pre-download next TV episode in settings modal, got: %v", tt.Texts())
	}

	info, ok := tt.AccessByRole(ui.RoleButton, "Pre-download next TV episode")
	if !ok {
		t.Fatalf("expected toggle button 'Pre-download next TV episode' in accessibility tree")
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if !app.settingsPrefetchNext {
		t.Fatalf("expected settingsPrefetchNext=true after clicking toggle")
	}

	if err := tt.Click("SAVE"); err != nil {
		t.Fatalf("click SAVE: %v", err)
	}
	tt.Frame()
	if !app.cfg.PrefetchNextEpisode {
		t.Fatalf("expected app.cfg.PrefetchNextEpisode=true after saving settings")
	}
}

func TestCenterTransportControlsAndPrefetchHelpers(t *testing.T) {
	// Helper gating checks
	if shouldPrefetchNextEpisode(false, true, true, 100, 90*time.Minute, 90*time.Minute) {
		t.Fatalf("must never prefetch when disabled")
	}
	if shouldPrefetchNextEpisode(true, false, true, 100, 90*time.Minute, 90*time.Minute) {
		t.Fatalf("must never prefetch outside batch mode")
	}
	if shouldPrefetchNextEpisode(true, true, false, 40, 20*time.Minute, 60*time.Minute) {
		t.Fatalf("must not prefetch before 75%% download or 70%% playback")
	}
	if !shouldPrefetchNextEpisode(true, true, false, 75, 10*time.Minute, 60*time.Minute) {
		t.Fatalf("expected prefetch at 75%% download")
	}
	if !shouldPrefetchNextEpisode(true, true, false, 20, 42*time.Minute, 60*time.Minute) {
		t.Fatalf("expected prefetch at 70%% playback duration")
	}
	if !shouldPrefetchNextEpisode(true, true, true, 0, 0, 0) {
		t.Fatalf("expected prefetch when active file is complete")
	}

	if shouldShowCenterTransport(false, false, false, false, false, false, true, false) {
		t.Fatalf("must not show center transport without player")
	}
	if shouldShowCenterTransport(true, true, true, false, false, false, true, false) {
		t.Fatalf("must not show center transport while buffering")
	}
	if shouldShowCenterTransport(true, true, false, true, false, false, true, false) {
		t.Fatalf("must not show center transport on error")
	}
	if shouldShowCenterTransport(true, true, false, false, false, true, false, false) {
		t.Fatalf("must hide center transport while playing without hover")
	}
	if shouldShowCenterTransport(true, true, false, false, false, false, false, true) {
		t.Fatalf("must hide center transport while menus are open")
	}
	if !shouldShowCenterTransport(true, true, false, false, false, true, true, false) {
		t.Fatalf("expected center transport visible while playing and hovered")
	}
	if !shouldShowCenterTransport(true, true, false, false, false, false, false, false) {
		t.Fatalf("expected center transport visible while paused")
	}

	// Render full Criterion player view without panic.
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routePlayer}
	app.playerKey = "movie:100"
	app.playerTitle = "Le Samouraï"
	app.resumePos = 25 * time.Second

	ttPlayer := ui.NewTester(app.View, 1280, 800)
	ttPlayer.Frame()
	if !ttPlayer.HasText("Le Samouraï") {
		t.Fatalf("expected player title rendered cleanly, got: %v", ttPlayer.Texts())
	}

	// Render center transport cluster directly and exercise -10s / +10s seek handlers.
	ttCenter := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Fill().Background(bgObsidian).Children(func() {
			app.viewPlayerCenterTransport(c, true)
		})
	}, 1280, 800)
	ttCenter.Advance(200 * time.Millisecond)
	ttCenter.Frame()

	if err := ttCenter.Click("Seek forward 10 seconds"); err != nil {
		t.Fatalf("click Seek forward 10 seconds: %v", err)
	}
	ttCenter.Frame()
	if app.resumePos != 35*time.Second || app.titleProgress["movie:100"] != 35*time.Second {
		t.Fatalf("after +10s: resumePos=%v, titleProgress=%v, want 35s", app.resumePos, app.titleProgress["movie:100"])
	}

	if err := ttCenter.Click("Seek back 10 seconds"); err != nil {
		t.Fatalf("click Seek back 10 seconds: %v", err)
	}
	ttCenter.Frame()
	if app.resumePos != 25*time.Second {
		t.Fatalf("after -10s: resumePos=%v, want 25s", app.resumePos)
	}

	app.seekBy(-60 * time.Second)
	if app.resumePos != 0 || app.titleProgress["movie:100"] != 0 {
		t.Fatalf("expected seek clamp at 0, got resumePos=%v", app.resumePos)
	}
}

func TestEvaluatePlaybackStallRecovery(t *testing.T) {
	const (
		mb4  = 4 << 20
		mb8  = 8 << 20
		mb16 = 16 << 20
	)

	// Genuinely waiting for network data (< 4 MiB contiguous): never nudge.
	if got := evaluatePlaybackStall(true, true, true, false, false, true, 10*time.Second, 5*time.Second, 0, 0, mb4-1); got != stallActionNone {
		t.Fatalf("low contiguous bytes: got %v, want none", got)
	}
	// Startup wedge (Ready && !Buffering && pos frozen >= 2s with >= 4 MiB ready): nudge.
	if got := evaluatePlaybackStall(true, false, true, false, false, true, 5*time.Second, 2*time.Second, 0, 0, mb4); got != stallActionNudge {
		t.Fatalf("startup freeze wedge: got %v, want nudge", got)
	}
	// Buffering wedge (Ready && Buffering >= 3s with 100 MB ready): nudge.
	if got := evaluatePlaybackStall(true, true, true, false, false, true, 10*time.Second, 3*time.Second, 0, 0, 100<<20); got != stallActionNudge {
		t.Fatalf("buffering wedge: got %v, want nudge", got)
	}
	// Respect cooldown after a nudge.
	if got := evaluatePlaybackStall(true, true, true, false, false, true, 12*time.Second, 3*time.Second, 2*time.Second, 1, 100<<20); got != stallActionNone {
		t.Fatalf("within cooldown: got %v, want none", got)
	}
	// After max nudges with >= 8 MiB contiguous and FFmpeg available: fall back to fMP4 remux.
	if got := evaluatePlaybackStall(true, true, true, false, false, true, 30*time.Second, 4*time.Second, 6*time.Second, stallMaxNudges, mb8); got != stallActionRemux {
		t.Fatalf("after max nudges: got %v, want remux", got)
	}
	// Stuck at !Ready for 12s with >= 16 MiB contiguous from byte 0: fall back to fMP4 remux.
	if got := evaluatePlaybackStall(false, false, true, false, false, true, 12*time.Second, 0, 0, 0, mb16); got != stallActionRemux {
		t.Fatalf("stuck loading with 16MB ready: got %v, want remux", got)
	}
	// Never nudge when paused or already remuxing.
	if got := evaluatePlaybackStall(true, true, false, false, false, true, 20*time.Second, 10*time.Second, 0, 0, 100<<20); got != stallActionNone {
		t.Fatalf("paused: got %v, want none", got)
	}
	if got := evaluatePlaybackStall(true, true, true, true, true, true, 20*time.Second, 10*time.Second, 0, 0, 100<<20); got != stallActionNone {
		t.Fatalf("already remuxing: got %v, want none", got)
	}
}

func TestMovieDetailTypographicCastLinksClickable(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routeMovie, id: 999}
	app.movie = &api.MovieDetails{
		ID:          999,
		Title:       "The Smashing Machine",
		ReleaseDate: "2025-10-03",
		Runtime:     123,
		Overview:    "In the late 1990s, Mark Kerr aspires to become the greatest fighter in the world.",
		Credits: &api.Credits{
			Cast: []api.CastMember{
				{ID: 18918, Name: "Dwayne Johnson", Character: "Mark Kerr"},
				{ID: 5081, Name: "Emily Blunt", Character: "Dawn Staples"},
			},
		},
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"The Smashing Machine", "CAST", "Dwayne Johnson", "Emily Blunt"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on movie detail, got texts: %v", want, tt.Texts())
		}
	}
	if tt.HasText("Dawn Staples") {
		t.Fatalf("expected clean name-only cast links without character subtitle clutter")
	}

	if err := tt.Click("Emily Blunt"); err != nil {
		t.Fatalf("click actor name: %v", err)
	}
	tt.Frame()
	if app.route.kind != routePerson || app.route.id != 5081 {
		t.Fatalf("expected navigation to person 5081, got route=%+v", app.route)
	}
}

func TestWatchedProgressRatioAndDetailBar(t *testing.T) {
	if got := watchedProgressRatio(5*time.Second, 135); got != 0 {
		t.Fatalf("5s should not show bar, got %v", got)
	}
	if got := watchedProgressRatio(30*time.Second, 0); got != 0 {
		t.Fatalf("zero runtime should return 0, got %v", got)
	}
	if got := watchedProgressRatio(200*time.Minute, 135); got != 1 {
		t.Fatalf("past runtime should clamp to 1, got %v", got)
	}
	mid := watchedProgressRatio(67*time.Minute+30*time.Second, 135)
	if mid < 0.49 || mid > 0.51 {
		t.Fatalf("half runtime should be ~0.5, got %v", mid)
	}

	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routeMovie, id: 14537}
	app.titleProgress[titleProgressKey("movie", 14537, 0, 0)] = 42*time.Minute + 15*time.Second
	app.movie = &api.MovieDetails{
		ID:          14537,
		Title:       "Harakiri",
		ReleaseDate: "1962-09-16",
		Runtime:     135,
	}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()

	for _, want := range []string{"RESUME", "42:15 / 02:15:00"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on movie detail with progress bar, got texts: %v", want, tt.Texts())
		}
	}

	// >= 95% complete shows WATCHED label
	app.titleProgress[titleProgressKey("movie", 14537, 0, 0)] = 132 * time.Minute
	tt.Frame()
	if !tt.HasText("WATCHED") {
		t.Fatalf("expected WATCHED label when >= 95%% watched, got texts: %v", tt.Texts())
	}
}

func TestContinueWatchingFilterAndPlacementAboveNowPlaying(t *testing.T) {
	items := []streamer.CacheMeta{
		{InfoHash: "dead", Title: "Empty Attempt", Kind: "movie", MediaID: 1},
		{InfoHash: "shaw1", Title: "The Shawshank Redemption", Kind: "movie", MediaID: 278, ResumeSeconds: 18, BytesCompleted: 50 << 20, FileLength: 1000 << 20},
		{InfoHash: "shaw2", Title: "The Shawshank Redemption", Kind: "movie", MediaID: 278, ResumeSeconds: 5, BytesCompleted: 10 << 20, FileLength: 1000 << 20},
		{InfoHash: "bb1", Title: "Breaking Bad · S01E01", Kind: "episode", MediaID: 1396, Season: 1, Episode: 1, ResumeSeconds: 30, BytesCompleted: 100 << 20, FileLength: 900 << 20},
	}
	filtered := filterContinueWatching(items, 12)
	if len(filtered) != 2 {
		t.Fatalf("expected 2 deduplicated non-empty items, got %d: %+v", len(filtered), filtered)
	}
	if filtered[0].InfoHash != "shaw1" || filtered[1].InfoHash != "bb1" {
		t.Fatalf("unexpected filtered order: %+v", filtered)
	}

	app := NewApp(api.DefaultConfig(), nil, nil)
	app.home = &api.HomeCatalogResponse{
		Shelves: []api.ShelfPayload{
			{Slug: "now-playing", Title: "Now Playing", MediaType: "movie", Items: []api.SearchResult{{ID: 10, MediaType: "movie", Title: "Dune"}}},
		},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().Children(func() {
			app.viewContinueWatchingBand(c, filtered)
			app.viewHomeShelf(c, app.home.Shelves[0])
		})
	}, 1280, 900)
	tt.Frame()

	texts := tt.Texts()
	cwIdx, npIdx := -1, -1
	for i, txt := range texts {
		if txt == "Continue Watching" && cwIdx < 0 {
			cwIdx = i
		}
		if txt == "Now Playing" && npIdx < 0 {
			npIdx = i
		}
	}
	if cwIdx < 0 || npIdx < 0 || cwIdx >= npIdx {
		t.Fatalf("expected Continue Watching above Now Playing, got cwIdx=%d npIdx=%d texts=%v", cwIdx, npIdx, texts)
	}
}

func TestLibrarySeedingFilterAndHelpers(t *testing.T) {
	items := []streamer.CacheMeta{
		{InfoHash: "seed-active", Title: "Stalker", Pinned: true, FileLength: 1000, BytesCompleted: 1000},
		{InfoHash: "seed-paused-user", Title: "Solaris", Pinned: false, FileLength: 1000, BytesCompleted: 1000, SeedPaused: true},
		{InfoHash: "seed-forced", Title: "Mirror", Pinned: false, FileLength: 1000, BytesCompleted: 1000, SeedForced: true},
		{InfoHash: "seed-ratio-done", Title: "Nostalghia", Pinned: true, FileLength: 1000, BytesCompleted: 1000},
		{InfoHash: "downloading", Title: "Ivan", Pinned: false, FileLength: 1000, BytesCompleted: 500},
	}

	statuses := map[string]streamer.SeedItemStatus{
		"seed-active":      {InfoHash: "seed-active", State: "seeding", UploadRate: 420 * 1024},
		"seed-paused-user": {InfoHash: "seed-paused-user", State: "paused_user"},
		"seed-forced":      {InfoHash: "seed-forced", State: "queued"},
		"seed-ratio-done":  {InfoHash: "seed-ratio-done", State: "ratio_reached"},
		"downloading":      {InfoHash: "downloading", State: "idle"},
	}

	sum := streamer.SeedSummary{Enabled: true}
	itemByHash := make(map[string]streamer.CacheMeta, len(items))
	for _, it := range items {
		itemByHash[it.InfoHash] = it
	}

	seeding := filterLibraryItemsWithStatus(items, "seeding", func(hash string) bool {
		return isItemSeeding(itemByHash[hash], statuses[hash], sum)
	})
	if len(seeding) != 2 || seeding[0].InfoHash != "seed-active" || seeding[1].InfoHash != "seed-forced" {
		t.Fatalf("unexpected seeding filter result: %+v", seeding)
	}
	if got := len(filterLibraryItems(items, "saved")); got != 2 {
		t.Fatalf("filterLibraryItems(saved) = %d, want 2", got)
	}
	if got := len(filterLibraryItems(items, "cached")); got != 3 {
		t.Fatalf("filterLibraryItems(cached) = %d, want 3", got)
	}

	if !isSeedActionActive(statuses["seed-active"]) || !isSeedActionActive(statuses["seed-forced"]) {
		t.Fatalf("expected seeding and queued states to show Pause action")
	}
	if isSeedActionActive(statuses["seed-paused-user"]) || isSeedActionActive(statuses["seed-ratio-done"]) {
		t.Fatalf("expected paused_user and ratio_reached states to show Seed action")
	}

	if _, _, ok := formatSeedSummary(streamer.SeedSummary{}); ok {
		t.Fatalf("expected empty seed summary hidden")
	}
	if txt, _, ok := formatSeedSummary(streamer.SeedSummary{PausedForLeech: true, ActiveCount: 2}); !ok || txt != "Seeding paused" {
		t.Fatalf("paused summary = (%q, %v), want (Seeding paused, true)", txt, ok)
	}
	if txt, col, ok := formatSeedSummary(streamer.SeedSummary{ActiveCount: 2, UploadRate: 420 * 1024}); !ok || txt != "↑ 420 KB/s · 2 seeding" || col != accentGold {
		t.Fatalf("active summary with rate = (%q, %v, %v)", txt, col, ok)
	}
	if txt, _, ok := formatSeedSummary(streamer.SeedSummary{ActiveCount: 1}); !ok || txt != "1 seeding" {
		t.Fatalf("active summary without rate = (%q, %v), want (1 seeding, true)", txt, ok)
	}
	if txt, _, ok := formatSeedSummary(streamer.SeedSummary{TotalUploaded: 256 * 1024 * 1024}); !ok || txt != "↑ 256.0 MB" {
		t.Fatalf("uploaded summary = (%q, %v), want (↑ 256.0 MB, true)", txt, ok)
	}
}

func TestLibraryViewSeedingTabAndRowChipsRender(t *testing.T) {
	app := NewApp(api.DefaultConfig(), nil, nil)
	app.route = navEntry{kind: routeLibrary}

	tt := ui.NewTester(app.View, 1280, 800)
	tt.Frame()
	if !tt.HasText("SEEDING") {
		t.Fatalf("expected SEEDING tab on library view, got: %v", tt.Texts())
	}
	if err := tt.Click("SEEDING"); err != nil {
		t.Fatalf("click SEEDING tab: %v", err)
	}
	tt.Frame()
	if app.libraryFilter != "seeding" {
		t.Fatalf("libraryFilter = %q, want seeding", app.libraryFilter)
	}

	item := streamer.CacheMeta{
		InfoHash:       "abc123",
		Title:          "Stalker",
		FileLength:     1000,
		BytesCompleted: 1000,
		UploadedBytes:  1250,
	}
	st := streamer.SeedItemStatus{
		InfoHash:      "abc123",
		State:         "seeding",
		UploadRate:    512 * 1024,
		UploadedBytes: 1250,
		Ratio:         1.25,
	}
	ttRow := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Fill().Background(bgObsidian).Children(func() {
			app.viewLibraryRow(c, item, st, streamer.DownloadStatus{}, false)
		})
	}, 960, 200)
	ttRow.Frame()
	for _, want := range []string{"Stalker", "Seeding · ↑ 512 KB/s", "R 1.25"} {
		if !ttRow.HasText(want) {
			t.Fatalf("expected %q in library row, got: %v", want, ttRow.Texts())
		}
	}
}

func TestSettingsSeedingControlsAndSave(t *testing.T) {
	tmpCfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpCfg)
	t.Setenv("HOME", tmpCfg)

	cfg := api.DefaultConfig()
	app := NewApp(cfg, nil, nil)
	app.home = &api.HomeCatalogResponse{}

	tt := ui.NewTester(app.View, 960, 600)
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("click Settings: %v", err)
	}
	tt.Frame()

	for _, want := range []string{"Seeding", "Seed completed titles", "Upload limit", "256 KB/S", "1 MB/S", "Stop ratio", "1.5", "3.0", "Max active", "SAVE", "CANCEL"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in settings modal at 960x600, got: %v", want, tt.Texts())
		}
	}

	info, ok := tt.AccessByRole(ui.RoleButton, "Seed completed titles")
	if !ok {
		t.Fatalf("expected toggle button 'Seed completed titles' in accessibility tree")
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if !app.settingsSeedEnabled {
		t.Fatalf("expected settingsSeedEnabled=true after clicking toggle")
	}

	if err := tt.Click("2 MB/S"); err != nil {
		t.Fatalf("click 2 MB/S: %v", err)
	}
	if err := tt.Click("3.0"); err != nil {
		t.Fatalf("click 3.0: %v", err)
	}
	if err := tt.Click("5"); err != nil {
		t.Fatalf("click 5 max active: %v", err)
	}
	if err := tt.Click("SAVE"); err != nil {
		t.Fatalf("click SAVE at 960x600: %v", err)
	}
	tt.Frame()

	if !app.cfg.SeedEnabled || app.cfg.MaxUploadKBps != 2048 || app.cfg.MaxSeedRatio != 3.0 || app.cfg.MaxActiveSeeds != 5 {
		t.Fatalf("unexpected saved seed config: %+v", app.cfg)
	}
	if app.settingsOpen {
		t.Fatalf("expected settings modal closed after SAVE")
	}
}
