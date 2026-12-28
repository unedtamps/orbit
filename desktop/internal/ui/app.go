package ui

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/diag"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

type routeKind int

const (
	routeHome routeKind = iota
	routeShelf
	routeSearch
	routeDirectors
	routeLibrary
	routeMovie
	routeTV
	routePerson
	routePlayer
)

type navEntry struct {
	kind  routeKind
	slug  string
	title string
	query string
	tab   string
	page  int
	id    int
}

// App is the pure-native MyGo UI state for Orbit Desktop.
// All mutations from background goroutines go through App.update -> win.Update.
type App struct {
	win    *mygo.Window
	api    *api.Client
	engine *streamer.Engine
	cfg    api.Config

	ctx    context.Context
	cancel context.CancelFunc

	route   navEntry
	history []navEntry

	// Global chrome & settings
	navSearch              string
	searchHandle           ui.Handle
	searchPreviewOpen      bool
	searchPreviewLoading   bool
	searchPreviewQuery     string
	searchPreviewResults   []api.SearchResult
	searchPreviewGen       atomic.Uint64
	settingsOpen           bool
	settingsURL            string
	settingsCacheGB        int
	settingsPrefetchNext   bool
	settingsHardwareDecode bool
	settingsSeedEnabled    bool
	settingsUploadKBps     int
	settingsSeedRatio      float64
	settingsMaxSeeds       int
	settingsScroll         ui.ScrollState
	settingsStatus         string

	// Home catalog
	home           *api.HomeCatalogResponse
	homeLoading    bool
	homeErr        string
	heroIdx        int
	heroLastSwitch time.Time
	homeScroll     ui.ScrollState

	// Shelf browse
	shelf        *api.ShelfPayload
	shelfLoading bool
	shelfErr     string
	shelfScroll  ui.ScrollState

	// Search
	searchResp    *api.MultiSearchResponse
	searchLoading bool
	searchErr     string
	searchTab     string
	searchScroll  ui.ScrollState

	// Directors view
	directors            []api.DirectorCard
	directorsLoading     bool
	directorsLoadingMore bool
	directorsPage        int
	directorsHasMore     bool
	directorsEra         string
	directorsScroll      ui.ScrollState

	// Library view
	libraryScroll      ui.ScrollState
	libraryFilter      string // "all", "downloaded", "saved", "cached", "seeding"
	deleteConfirmOpen  bool
	deleteConfirmHash  string
	deleteConfirmTitle string
	deleteConfirmSize  int64
	watched            *api.WatchedStore

	// Detail views
	movie        *api.MovieDetails
	movieLoading bool
	movieErr     string
	movieMagnets []api.MagnetResult

	// Movie download picker state
	showDownloadMenu    bool
	downloadLoading     bool
	downloadErr         string
	downloadMenuMovieID int

	tv              *api.TVDetails
	tvLoading       bool
	tvErr           string
	selectedSeason  int
	season          *api.SeasonDetails
	seasonLoading   bool
	seasonErr       string
	selectedEpisode int

	person        *api.PersonResponse
	directorResp  *api.DirectorResponse
	personLoading bool
	personErr     string
	personTab     string
	detailScroll  ui.ScrollState

	// Streaming player state (fully abstracts sources from user)
	player             *ui.VideoPlayer
	playerURL          string
	playerKey          string // e.g. "movie:27205" or "tv:95396:s1e1"
	playerTitle        string
	playerKind         string // "movie" or "episode"
	playerPosterPath   string
	playerMediaID      int
	playerSeason       int
	playerEpisode      int
	playerBatchMode    bool
	playerShowName     string
	playerEpisodes     []api.Episode
	epMetaFetchedKey   string
	showEpisodeSidebar bool
	epSidebarScroll    ui.ScrollState
	playerCachedItem   *streamer.CacheMeta
	playerRemux        bool
	remuxAttempted     bool
	remuxOffset        time.Duration
	playerKnownDur     time.Duration
	playerErr          string
	playerNotice       string
	playerNoticeUntil  time.Time
	playerStarting     bool
	playerStartStatus  string
	streamOpenedAt     time.Time
	stallSince         time.Time
	stallPos           time.Duration
	lastNudgeAt        time.Time
	stallNudges        int
	playerPointerX     float32
	playerPointerY     float32
	playerPointerValid bool
	playerLastMoveAt   time.Time
	attemptIdx         int
	attemptTotal       int
	streamActive       bool
	streamGen          atomic.Uint64
	streamCancel       context.CancelFunc

	// Quality, server & seamless resume state
	sources         *sourcePlan
	activeQuality   string
	prevQuality     string
	activeCand      sourceCandidate
	resumePos       time.Duration
	pendingSeek     time.Duration
	titleProgress   map[string]time.Duration
	playbackRate    float64
	showSpeedMenu   bool
	showQualityMenu bool
	showServerMenu  bool
	showStreamStats bool

	// Subtitles state
	subtitles     []api.SubtitleItem
	subEnabled    bool
	subLoading    bool
	subIdx        int // -1 means Off, -2 means custom local file
	subTrack      *streamer.Track
	subStatus     string
	customSubName string
	subOffset     time.Duration
	subFontSize   float32
	subBottom     float32
	showSubMenu   bool

	// Monotonic tokens to discard stale async fetches
	detailGen atomic.Uint64
	searchGen atomic.Uint64
	shelfGen  atomic.Uint64
}

// NewApp constructs the Orbit Desktop UI controller.
func NewApp(cfg api.Config, client *api.Client, engine *streamer.Engine) *App {
	ctx, cancel := context.WithCancel(context.Background())
	if cfg.RingBufferMB <= 0 {
		cfg.RingBufferMB = 48
	}
	maxSeeds := cfg.MaxActiveSeeds
	if maxSeeds <= 0 {
		maxSeeds = 3
	}
	return &App{
		api:                    client,
		engine:                 engine,
		cfg:                    cfg,
		ctx:                    ctx,
		cancel:                 cancel,
		route:                  navEntry{kind: routeHome},
		searchTab:              "all",
		personTab:              "films",
		libraryFilter:          "all",
		directorsEra:           "all",
		watched:                api.LoadWatched(),
		subIdx:                 -1,
		subFontSize:            20,
		subBottom:              108,
		playbackRate:           1.0,
		settingsURL:            cfg.BaseURL,
		settingsCacheGB:        cfg.CacheMaxGB,
		settingsPrefetchNext:   cfg.PrefetchNextEpisode,
		settingsHardwareDecode: cfg.HardwareDecode,
		settingsSeedEnabled:    cfg.SeedEnabled,
		settingsUploadKBps:     cfg.MaxUploadKBps,
		settingsSeedRatio:      cfg.MaxSeedRatio,
		settingsMaxSeeds:       maxSeeds,
		titleProgress:          make(map[string]time.Duration),
	}
}

// SetWindow attaches the host mygo.Window used for thread-safe UI updates and fullscreen.
func (a *App) SetWindow(w *mygo.Window) {
	a.win = w
}

// Start kicks off initial home catalog loading and hydrates resume positions.
func (a *App) Start() {
	if a.engine != nil {
		for _, item := range a.engine.ListCache() {
			if item.ResumeSeconds > 0 && item.MediaID > 0 {
				kind := item.Kind
				if kind == "" {
					if item.Season > 0 || item.Episode > 0 {
						kind = "episode"
					} else {
						kind = "movie"
					}
				}
				key := titleProgressKey(kind, item.MediaID, item.Season, item.Episode)
				dur := time.Duration(item.ResumeSeconds * float64(time.Second))
				if dur > a.titleProgress[key] {
					a.titleProgress[key] = dur
				}
			}
		}
	}
	a.loadHome()
	a.loadDirectors()
}

// Shutdown releases player resources and cancels background requests.
func (a *App) Shutdown() {
	a.cancel()
	a.stopPlaybackKeepProgress()
}

// DebugSnapshot returns a JSON-serializable summary of current UI and player
// state for /debug/state.
func (a *App) DebugSnapshot() any {
	if a == nil {
		return nil
	}
	snap := map[string]any{
		"route":       a.route.kind,
		"route_id":    a.route.id,
		"api_url":     a.cfg.BaseURL,
		"cache_gb":    a.cfg.CacheMaxGB,
		"seed_on":     a.cfg.SeedEnabled,
		"prefetch_on": a.cfg.PrefetchNextEpisode,
		"player": map[string]any{
			"title":        a.playerTitle,
			"kind":         a.playerKind,
			"media_id":     a.playerMediaID,
			"season":       a.playerSeason,
			"episode":      a.playerEpisode,
			"batch_mode":   a.playerBatchMode,
			"quality":      a.activeQuality,
			"remux":        a.playerRemux,
			"starting":     a.playerStarting,
			"start_status": a.playerStartStatus,
			"err":          a.playerErr,
			"stall_nudges": a.stallNudges,
			"resume_s":     a.resumePos.Seconds(),
			"known_dur_s":  a.playerKnownDur.Seconds(),
		},
	}
	if a.player != nil {
		snap["video_player"] = map[string]any{
			"ready":     a.player.Ready(),
			"buffering": a.player.Buffering(),
			"playing":   a.player.Playing(),
			"pos_s":     a.player.Position().Seconds(),
			"dur_s":     a.player.Duration().Seconds(),
			"err":       fmt.Sprint(a.player.Err()),
		}
	}
	return snap
}

func (a *App) update(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	fn()
}

func (a *App) pushRoute(next navEntry) {
	if a.route.kind == next.kind &&
		a.route.id == next.id &&
		a.route.slug == next.slug &&
		a.route.query == next.query &&
		a.route.page == next.page {
		return
	}
	// Stop active download immediately when navigating away from the player
	// while keeping the exact timestamp so resuming continues seamlessly.
	a.closeSearchPreview()
	if a.route.kind == routePlayer && next.kind != routePlayer {
		a.stopPlaybackKeepProgress()
	}
	a.history = append(a.history, a.route)
	if len(a.history) > 40 {
		a.history = a.history[len(a.history)-40:]
	}
	a.route = next
	a.showSubMenu = false
	a.showSpeedMenu = false
	a.showQualityMenu = false
	a.showServerMenu = false
	a.showEpisodeSidebar = false
}

func (a *App) goBack() {
	if a.route.kind == routePlayer {
		if a.win != nil && a.win.IsFullScreen() {
			a.win.SetFullScreen(false)
			return
		}
		a.stopPlaybackKeepProgress()
	}
	if len(a.history) == 0 {
		a.route = navEntry{kind: routeHome}
		return
	}
	last := a.history[len(a.history)-1]
	a.history = a.history[:len(a.history)-1]
	a.route = last
	a.showSubMenu = false
	a.showSpeedMenu = false
	a.showQualityMenu = false
	a.showServerMenu = false
	a.showEpisodeSidebar = false
}

func (a *App) openHome() {
	if a.route.kind == routePlayer {
		a.stopPlaybackKeepProgress()
	}
	a.history = nil
	a.route = navEntry{kind: routeHome}
	a.settingsOpen = false
	if a.home == nil && !a.homeLoading {
		a.loadHome()
	}
}

func (a *App) openShelf(slug, title string, page int) {
	if page < 1 {
		page = 1
	}
	a.pushRoute(navEntry{kind: routeShelf, slug: slug, title: title, page: page})
	a.shelfScroll.Y = 0
	a.loadShelf(slug, page)
}

func (a *App) openSearch(query, tab string, page int) {
	query = strings.TrimSpace(query)
	if query == "" {
		return
	}
	if tab == "" {
		tab = "all"
	}
	if page < 1 {
		page = 1
	}
	a.navSearch = query
	a.searchTab = tab
	a.closeSearchPreview()
	a.pushRoute(navEntry{kind: routeSearch, query: query, tab: tab, page: page})
	a.searchScroll.Y = 0
	a.loadSearch(query, tab, page)
}

func (a *App) openDirectors() {
	a.pushRoute(navEntry{kind: routeDirectors})
	a.directorsScroll.Y = 0
	if (len(a.directors) == 0 || !a.directorsHasMore) && !a.directorsLoading {
		a.loadDirectors()
	}
}

func (a *App) openLibrary() {
	a.pushRoute(navEntry{kind: routeLibrary})
	a.libraryScroll.Y = 0
}

func (a *App) openMovie(id int) {
	a.pushRoute(navEntry{kind: routeMovie, id: id})
	a.detailScroll.Y = 0
	a.loadMovie(id)
}

func (a *App) openTV(id int) {
	a.pushRoute(navEntry{kind: routeTV, id: id})
	a.detailScroll.Y = 0
	a.loadTV(id)
}

func (a *App) openPerson(id int) {
	a.pushRoute(navEntry{kind: routePerson, id: id})
	a.detailScroll.Y = 0
	a.personTab = "films"
	a.loadPerson(id, false)
}

func (a *App) openDirector(id int) {
	a.pushRoute(navEntry{kind: routePerson, id: id, slug: "director"})
	a.detailScroll.Y = 0
	a.personTab = "films"
	a.loadPerson(id, true)
}

func (a *App) openSettings() {
	a.closeSearchPreview()
	a.settingsURL = a.cfg.BaseURL
	a.settingsCacheGB = a.cfg.CacheMaxGB
	a.settingsPrefetchNext = a.cfg.PrefetchNextEpisode
	a.settingsHardwareDecode = a.cfg.HardwareDecode
	a.settingsSeedEnabled = a.cfg.SeedEnabled
	a.settingsUploadKBps = a.cfg.MaxUploadKBps
	a.settingsSeedRatio = a.cfg.MaxSeedRatio
	a.settingsMaxSeeds = a.cfg.MaxActiveSeeds
	if a.settingsMaxSeeds <= 0 {
		a.settingsMaxSeeds = 3
	}
	a.settingsScroll.Y = 0
	a.settingsStatus = ""
	a.settingsOpen = true
}

func titleProgressKey(kind string, id, season, episode int) string {
	if kind == "episode" {
		return fmt.Sprintf("tv:%d:s%de%d", id, season, episode)
	}
	return fmt.Sprintf("movie:%d", id)
}

func (a *App) isEpisodeWatched(tvID, season, ep int) bool {
	if a.watched == nil || tvID <= 0 || ep <= 0 {
		return false
	}
	return a.watched.IsEpisodeWatched(tvID, season, ep)
}

func (a *App) markEpisodeWatched(tvID, season, ep int) {
	if a.watched == nil || tvID <= 0 || ep <= 0 {
		return
	}
	if a.watched.IsEpisodeWatched(tvID, season, ep) {
		return
	}
	_ = a.watched.MarkEpisodeWatched(tvID, season, ep)
}

// View builds the full Orbit Desktop window frame.
func (a *App) View(c *ui.Context) {
	c.SetTheme(cachedTheme)
	c.Root().Background(bgObsidian)

	// Global keyboard shortcuts
	if c.Shortcut(ui.Cmd, ui.KeyK) || c.Shortcut(ui.Ctrl, ui.KeyK) {
		a.searchHandle.Focus()
	}
	if c.Shortcut(0, ui.KeyEscape) {
		switch {
		case a.deleteConfirmOpen:
			a.deleteConfirmOpen = false
		case a.settingsOpen:
			a.settingsOpen = false
		case a.searchPreviewOpen:
			a.closeSearchPreview()
		case a.showSubMenu:
			a.showSubMenu = false
		case a.showSpeedMenu:
			a.showSpeedMenu = false
		case a.showQualityMenu:
			a.showQualityMenu = false
		case a.showServerMenu:
			a.showServerMenu = false
		case a.showEpisodeSidebar:
			a.showEpisodeSidebar = false
		case a.route.kind == routePlayer && a.win != nil && a.win.IsFullScreen():
			a.win.SetFullScreen(false)
		case len(a.history) > 0:
			a.goBack()
		}
	}

	// Player-specific shortcuts when not typing in an input
	if a.route.kind == routePlayer && !c.FocusTakesText() {
		if c.Shortcut(0, ui.KeySpace) && a.player != nil {
			a.wakePlayerControls()
			if a.player.Playing() {
				a.player.Pause()
			} else {
				a.player.Play()
			}
		}
		if c.Shortcut(0, ui.KeyLeft) && a.player != nil {
			a.wakePlayerControls()
			a.seekBy(-10 * time.Second)
		}
		if c.Shortcut(0, ui.KeyRight) && a.player != nil {
			a.wakePlayerControls()
			a.seekBy(10 * time.Second)
		}
		if c.Shortcut(0, ui.KeyM) && a.player != nil {
			a.wakePlayerControls()
			a.player.SetMuted(!a.player.Muted())
		}
		if c.Shortcut(0, ui.KeyF) && a.win != nil {
			a.wakePlayerControls()
			a.win.SetFullScreen(!a.win.IsFullScreen())
		}
		if c.Shortcut(0, ui.KeyBracketLeft) {
			a.wakePlayerControls()
			a.stepPlaybackRate(-1)
		}
		if c.Shortcut(0, ui.KeyBracketRight) {
			a.wakePlayerControls()
			a.stepPlaybackRate(1)
		}
	}

	fullScreenPlayer := a.route.kind == routePlayer && a.win != nil && a.win.IsFullScreen()

	ui.Column(c).Fill().Background(bgObsidian).Children(func() {
		if !fullScreenPlayer && a.route.kind != routePlayer {
			a.viewTopNav(c)
		}
		ui.Box(c).Grow(1).FillWidth().Clip().Children(func() {
			if a.route.kind == routePlayer {
				a.viewPlayer(c)
				return
			}
			routeKey := fmt.Sprintf("route-%d-%d-%s-%s-%d", a.route.kind, a.route.id, a.route.slug, a.route.query, a.route.page)
			ui.Box(c.Key(routeKey)).Fill().Transition(animRouteEnter).Children(func() {
				switch a.route.kind {
				case routeHome:
					a.viewHome(c)
				case routeShelf:
					a.viewShelf(c)
				case routeSearch:
					a.viewSearch(c)
				case routeDirectors:
					a.viewDirectors(c)
				case routeLibrary:
					a.viewLibrary(c)
				case routeMovie:
					a.viewMovie(c)
				case routeTV:
					a.viewTV(c)
				case routePerson:
					a.viewPerson(c)
				}
			})
		})
	})

	if a.settingsOpen {
		a.viewSettingsModal(c)
	}
	a.viewSearchPreview(c)
}

func (a *App) viewTopNav(c *ui.Context) {
	ui.Row(c).
		Height(navHeight).
		FillWidth().
		PaddingX(24).
		Gap(18).
		AlignItems(ui.Center).
		Background(bgObsidian).
		BorderWidth(0, 0, 1, 0).
		BorderColor(borderNav).
		Shrink(0).
		Children(func() {
			// Back button when history exists
			if len(a.history) > 0 {
				back := ui.ButtonBase(c.Key("nav-back")).
					Size(30, 30).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Back")
				targetBg, targetBorder, targetFg := ui.Transparent, borderHairline, inkSecondary
				if back.Hovered() {
					targetBg = bgSurfaceHover
					targetBorder = borderStrong
					targetFg = inkPrimary
				}
				back.Background(targetBg).
					Border(1, targetBorder).
					Children(func() {
						ui.Icon(c, iconBackSVG).FontSize(14).TextColor(targetFg)
					})
				if back.Clicked() {
					a.goBack()
				}
			}

			// Brand mark: Orbit Criterion Ring SVG + ORBIT wordmark
			brand := ui.ButtonBase(c.Key("nav-brand")).
				Gap(10).
				Padding(4, 4).
				Cursor(ui.CursorPointer).
				Label("Orbit Home").
				FocusRingColor(inkPrimary)
			brand.Children(func() {
				ui.Image(c, orbitMarkSVG).Size(24, 24).Radius(4)
				ui.Text(c, "ORBIT").
					FontSize(13).
					FontWeight(800).
					LetterSpacing(2.6).
					TextColor(inkPrimary).
					SingleLine()
			})
			if brand.Clicked() {
				a.openHome()
			}

			// Primary nav links
			ui.Row(c).Gap(20).MarginLeft(10).AlignItems(ui.Center).Shrink(0).Children(func() {
				if navLink(c, "nav-catalog", "CATALOG", a.route.kind == routeHome || a.route.kind == routeShelf) {
					a.openHome()
				}
				if navLink(c, "nav-directors", "DIRECTORS", a.route.kind == routeDirectors) {
					a.openDirectors()
				}
				if navLink(c, "nav-library", "LIBRARY", a.route.kind == routeLibrary) {
					a.openLibrary()
				}
			})

			ui.Spacer(c)

			// Inline search input with smooth animated focus/hover border
			searchWrap := ui.Row(c.Key("nav-search-wrap")).
				Width(260).
				Height(34).
				PaddingX(10).
				Gap(8).
				AlignItems(ui.Center).
				Background(bgSurface).
				Radius(cardRadius)
			searchFocused := searchWrap.Focused()
			searchHovered := searchWrap.Hovered()
			targetSearchBorder := borderHairline
			if searchFocused {
				targetSearchBorder = ui.RGB(145, 145, 145)
			} else if searchHovered {
				targetSearchBorder = borderStrong
			}
			searchWrap.Border(1, targetSearchBorder).Children(func() {
				ui.Icon(c, iconSearchSVG).FontSize(13).TextColor(inkMuted)
				in := ui.TextInputBase(c.Key("nav-search"), &a.navSearch).
					Bind(&a.searchHandle).
					Grow(1).
					FontSize(12).
					TextColor(inkPrimary).
					Placeholder("Search…").
					PlaceholderColor(inkMuted).
					Label("Search Orbit")
				if in.Changed() {
					a.onNavSearchChanged()
				}
				if in.Submitted() {
					a.openSearch(a.navSearch, "all", 1)
				}
			})

			// Minimal icon-only settings button
			setBtn := ui.ButtonBase(c.Key("nav-settings")).
				Size(34, 34).
				Radius(cardRadius).
				Cursor(ui.CursorPointer).
				Label("Settings")
			targetSetBg, targetSetBorder, targetSetFg := ui.Transparent, borderHairline, inkSecondary
			if setBtn.Hovered() || a.settingsOpen {
				targetSetBg = bgSurfaceHover
				targetSetBorder = borderStrong
				targetSetFg = inkPrimary
			}
			setBtn.Background(targetSetBg).
				Border(1, targetSetBorder).
				Children(func() {
					ui.Icon(c, iconSettingsSVG).FontSize(14).TextColor(targetSetFg)
				})
			if setBtn.Clicked() {
				a.openSettings()
			}
		})
}

func navLink(c *ui.Context, key, label string, active bool) bool {
	b := ui.ButtonBase(c.Key(key)).
		Column().
		AlignItems(ui.Center).
		Gap(5).
		Padding(6, 2, 2, 2).
		Cursor(ui.CursorPointer)
	hovered := b.Hovered()

	targetCol := inkMuted
	targetUnderlineOp := float32(0.0)
	targetUnderlineScale := float32(0.0)
	targetUnderlineCol := inkPrimary
	if active {
		targetCol = inkPrimary
		targetUnderlineOp = 1.0
		targetUnderlineScale = 1.0
		targetUnderlineCol = inkPrimary
	} else if hovered {
		targetCol = inkPrimary
		targetUnderlineOp = 0.7
		targetUnderlineScale = 1.0
		targetUnderlineCol = inkSecondary
	}
	b.Children(func() {
		ui.Text(c, label).
			FontSize(10.5).
			FontWeight(700).
			LetterSpacing(1.6).
			TextColor(targetCol).
			SingleLine()
		ui.Box(c).
			FillWidth().
			Height(1.5).
			Background(targetUnderlineCol).
			Opacity(targetUnderlineOp).
			TransformOrigin(0.5, 0.5).
			Scale(targetUnderlineScale, 1)
	})
	return b.Clicked()
}

func animatedToggleRow(c *ui.Context, key, title, subtitle string, value *bool) {
	ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(16).Children(func() {
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(inkPrimary)
			if subtitle != "" {
				ui.Text(c, subtitle).FontSize(11).TextColor(inkMuted)
			}
		})
		toggle := ui.ButtonBase(c.Key(key)).
			Size(40, 22).
			Padding(2).
			Justify(ui.Start).
			AlignItems(ui.Center).
			Radius(11).
			Cursor(ui.CursorPointer).
			Label(title)
		targetTrack := bgSurfaceRaised
		targetBorder := borderStrong
		targetThumbX := float32(0)
		targetThumbCol := inkSecondary
		if *value {
			targetTrack = accentGold
			targetBorder = accentGold
			targetThumbX = 18
			targetThumbCol = bgTrueBlack
		} else if toggle.Hovered() {
			targetBorder = inkSecondary
			targetThumbCol = inkPrimary
		}
		trackBg := toggle.AnimateColor("track", targetTrack, animHover)
		trackBorder := toggle.AnimateColor("border", targetBorder, animHover)
		thumbX := toggle.AnimateTo("thumbX", targetThumbX, animSlide)
		thumbCol := toggle.AnimateColor("thumbCol", targetThumbCol, animHover)
		toggle.Background(trackBg).Border(1, trackBorder).Children(func() {
			ui.Box(c).
				Size(16, 16).
				Radius(8).
				Background(thumbCol).
				Translate(thumbX, 0)
		})
		if toggle.Clicked() {
			*value = !*value
		}
	})
}

func (a *App) viewSettingsModal(c *ui.Context) {
	ui.DialogBase(c, &a.settingsOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.78)).Padding(20)
		panel.
			Width(600).
			MaxHeight(564).
			Padding(16, 24).
			Gap(10).
			Background(bgSurface).
			Border(1, borderStrong).
			Radius(cardRadius).
			Transition(animModalEnter)

		ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.Center).
			PaddingBottom(10).
			BorderWidth(0, 0, 1, 0).
			BorderColor(borderHairline).
			Shrink(0).
			Children(func() {
				ui.Text(c, "Settings").FontSize(18).FontWeight(700).TextColor(inkPrimary)
				closeBtn := ui.ButtonBase(c.Key("set-close")).
					Size(28, 28).
					Border(1, borderHairline).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Close settings")
				if closeBtn.Hovered() {
					closeBtn.Background(bgSurfaceHover).BorderColor(borderStrong)
				}
				closeBtn.Children(func() {
					ui.Icon(c, iconCloseSVG).FontSize(13).TextColor(inkSecondary)
				})
				if closeBtn.Clicked() {
					a.settingsOpen = false
				}
			})

		ui.Scroll(c).FillWidth().Shrink(1).TrackScroll(&a.settingsScroll).Children(func() {
			ui.Column(c).FillWidth().Gap(12).Children(func() {
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, "Server").FontSize(12).FontWeight(600).TextColor(inkSecondary)
					ui.TextInput(c.Key("set-url"), &a.settingsURL).
						FillWidth().
						Placeholder("https://orbit.unedotampubolon.com").
						Label("Server URL")
					ui.Row(c).Gap(8).Wrap().Children(func() {
						if compactGhostBtn(c, "preset-local", "Localhost", a.settingsURL == "http://127.0.0.1:9999" || a.settingsURL == "http://localhost:9999") {
							a.settingsURL = "http://localhost:9999"
						}
						if compactGhostBtn(c, "preset-prod", "orbit.unedotampubolon.com", a.settingsURL == "https://orbit.unedotampubolon.com") {
							a.settingsURL = "https://orbit.unedotampubolon.com"
						}
					})
				})

				ui.Column(c).Gap(6).
					PaddingTop(10).
					BorderWidth(1, 0, 0, 0).
					BorderColor(borderHairline).
					Children(func() {
						ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "Cache").FontSize(12).FontWeight(600).TextColor(inkSecondary)
							if a.engine != nil {
								sum := a.engine.CacheSummary()
								usage := "RAM only"
								if sum.Enabled {
									usage = fmt.Sprintf("%s / %s", formatBytes(sum.UsedBytes), formatBytes(sum.CapBytes))
								}
								ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
									ui.Text(c, usage).FontSize(11).TextColor(inkMuted).FontFeatures("tnum")
									if sum.Enabled {
										if compactGhostBtn(c, "set-clear-cache", "Clear Cache", false) {
											eng := a.engine
											go func() {
												err := eng.ClearCache()
												a.update(func() {
													if err != nil {
														a.settingsStatus = err.Error()
													}
												})
											}()
										}
									}
								})
							}
						})
						ui.Row(c).Gap(8).Wrap().Children(func() {
							presets := []struct {
								gb    int
								label string
							}{
								{0, "Off (RAM)"},
								{2, "2 GB"},
								{5, "5 GB"},
								{10, "10 GB"},
								{20, "20 GB"},
							}
							for _, p := range presets {
								if compactGhostBtn(c, fmt.Sprintf("cache-%d", p.gb), p.label, a.settingsCacheGB == p.gb) {
									a.settingsCacheGB = p.gb
								}
							}
						})
						if (a.cfg.CacheMaxGB == 0) != (a.settingsCacheGB == 0) {
							ui.Text(c, "Restart required to switch between RAM and disk cache.").FontSize(11).TextColor(accentGold)
						}
					})

				// Playback section
				ui.Column(c).Gap(6).
					PaddingTop(10).
					BorderWidth(1, 0, 0, 0).
					BorderColor(borderHairline).
					Children(func() {
						ui.Text(c, "Playback").FontSize(12).FontWeight(600).TextColor(inkSecondary)
						animatedToggleRow(c, "set-prefetch-toggle", "Pre-download next TV episode", "Buffer next episode ahead of time in season packs", &a.settingsPrefetchNext)
						animatedToggleRow(c, "set-hwdecode-toggle", "Hardware decode (GPU)", "", &a.settingsHardwareDecode)
						if a.settingsHardwareDecode != a.cfg.HardwareDecode {
							ui.Text(c, "Restart to apply").FontSize(11).TextColor(inkMuted)
						}
					})

				// Seeding section
				ui.Column(c).Gap(7).
					PaddingTop(10).
					BorderWidth(1, 0, 0, 0).
					BorderColor(borderHairline).
					Children(func() {
						ui.Text(c, "Seeding").FontSize(12).FontWeight(600).TextColor(inkSecondary)
						animatedToggleRow(c, "set-seed-toggle", "Seed completed titles", "Auto-pauses while streaming or downloading", &a.settingsSeedEnabled)

						// Upload limit presets
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "Upload limit").Width(78).FontSize(11.5).TextColor(inkMuted).Shrink(0)
							ui.Row(c).Gap(6).Wrap().Grow(1).Children(func() {
								presets := []struct {
									kbps  int
									label string
								}{
									{256, "256 KB/s"},
									{512, "512 KB/s"},
									{1024, "1 MB/s"},
									{2048, "2 MB/s"},
									{0, "Unlimited"},
								}
								for _, p := range presets {
									if compactGhostBtn(c, fmt.Sprintf("seed-up-%d", p.kbps), p.label, a.settingsUploadKBps == p.kbps) {
										a.settingsUploadKBps = p.kbps
									}
								}
							})
						})

						// Stop ratio presets
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "Stop ratio").Width(78).FontSize(11.5).TextColor(inkMuted).Shrink(0)
							ui.Row(c).Gap(6).Wrap().Grow(1).Children(func() {
								presets := []struct {
									ratio float64
									label string
								}{
									{1.0, "1.0"},
									{1.5, "1.5"},
									{2.0, "2.0"},
									{3.0, "3.0"},
									{0, "Unlimited"},
								}
								for i, p := range presets {
									active := a.settingsSeedRatio == p.ratio
									if compactGhostBtn(c, fmt.Sprintf("seed-ratio-%d", i), p.label, active) {
										a.settingsSeedRatio = p.ratio
									}
								}
							})
						})

						// Max active seeds presets
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "Max active").Width(78).FontSize(11.5).TextColor(inkMuted).Shrink(0)
							ui.Row(c).Gap(6).Wrap().Grow(1).Children(func() {
								for _, n := range []int{1, 3, 5, 10} {
									if compactGhostBtn(c, fmt.Sprintf("seed-max-%d", n), fmt.Sprintf("%d", n), a.settingsMaxSeeds == n) {
										a.settingsMaxSeeds = n
									}
								}
							})
						})
					})
			})
		})

		ui.Column(c).FillWidth().Gap(8).Shrink(0).Children(func() {
			if a.settingsStatus != "" {
				statusCol := accentRed
				if strings.HasPrefix(a.settingsStatus, "Restart") {
					statusCol = accentGold
				}
				ui.Text(c, a.settingsStatus).FontSize(12).TextColor(statusCol)
			}

			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
				stamp := diag.BuildStamp()
				if diag.Enabled() {
					stamp += " · DEBUG"
				}
				ui.Text(c, stamp).
					FontSize(10.5).
					LetterSpacing(0.6).
					TextColor(inkMuted).
					FontFeatures("tnum").
					SingleLine()

				ui.Row(c).Gap(10).Children(func() {
					if editorialBtn(c, "set-cancel", "Cancel", false) {
						a.settingsOpen = false
					}
					if editorialBtn(c, "set-save", "Save", true) {
						a.saveSettings()
					}
				})
			})
		})
	})
}

func (a *App) saveSettings() {
	urlStr := strings.TrimRight(strings.TrimSpace(a.settingsURL), "/")
	if urlStr == "" {
		a.settingsStatus = "Enter a valid server URL."
		return
	}
	prevURL := a.cfg.BaseURL
	prevCacheGB := a.cfg.CacheMaxGB
	if a.settingsCacheGB < 0 {
		a.settingsCacheGB = 0
	}
	if a.settingsUploadKBps < 0 {
		a.settingsUploadKBps = 0
	}
	if a.settingsSeedRatio < 0 {
		a.settingsSeedRatio = 0
	}
	if a.settingsMaxSeeds <= 0 {
		a.settingsMaxSeeds = 3
	}
	a.cfg.BaseURL = urlStr
	a.cfg.CacheMaxGB = a.settingsCacheGB
	a.cfg.PrefetchNextEpisode = a.settingsPrefetchNext
	a.cfg.HardwareDecode = a.settingsHardwareDecode
	api.ConfigureVideoDecoderEnv(a.cfg.HardwareDecode)
	a.cfg.SeedEnabled = a.settingsSeedEnabled
	a.cfg.MaxUploadKBps = a.settingsUploadKBps
	a.cfg.MaxSeedRatio = a.settingsSeedRatio
	a.cfg.MaxActiveSeeds = a.settingsMaxSeeds
	if a.api != nil {
		a.api.SetBaseURL(urlStr)
	}
	if a.engine != nil {
		eng := a.engine
		cacheGB := a.settingsCacheGB
		prefetchNext := a.settingsPrefetchNext
		seedCfg := streamer.SeedConfig{
			Enabled:        a.cfg.SeedEnabled,
			MaxUploadKBps:  a.cfg.MaxUploadKBps,
			MaxSeedRatio:   a.cfg.MaxSeedRatio,
			MaxActiveSeeds: a.cfg.MaxActiveSeeds,
		}
		go func() {
			eng.SetCacheCapBytes(int64(cacheGB) * 1024 * 1024 * 1024)
			if !prefetchNext {
				if sess := eng.Active(); sess != nil {
					sess.ClearPrefetch()
				}
			}
			eng.SetSeedConfig(seedCfg)
			a.update(func() {})
		}()
	}
	if err := api.SaveConfig(a.cfg); err != nil {
		a.settingsStatus = err.Error()
		return
	}
	if prevURL != urlStr {
		a.loadHome()
	}
	if (prevCacheGB == 0) != (a.settingsCacheGB == 0) {
		a.settingsStatus = "Restart to switch cache mode."
		return
	}
	a.settingsStatus = ""
	a.settingsOpen = false
}

// Async data loaders
func (a *App) loadHome() {
	if a.api == nil {
		return
	}
	a.homeLoading = true
	a.homeErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		resp, err := a.api.GetHomeCatalog(ctx)
		a.update(func() {
			a.homeLoading = false
			if err != nil {
				a.homeErr = err.Error()
				return
			}
			a.home = resp
			a.heroIdx = 0
			a.heroLastSwitch = time.Now()
		})
	}()
}

func (a *App) loadDirectors() {
	if a.api == nil {
		return
	}
	a.directorsLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		dirs, err := a.api.GetDirectors(ctx)
		a.update(func() {
			a.directorsLoading = false
			if err != nil || len(dirs) == 0 {
				a.directorsHasMore = false
				if len(a.directors) == 0 && a.home != nil && len(a.home.Directors) > 0 {
					a.directors = a.home.Directors
				}
				return
			}
			a.directors = dirs
			a.directorsPage = 1
			a.directorsHasMore = true
		})
	}()
}

func (a *App) loadMoreDirectors() {
	if a.api == nil || a.directorsLoadingMore {
		return
	}
	nextPage := a.directorsPage + 1
	if nextPage < 2 {
		nextPage = 2
	}
	era := a.directorsEra
	a.directorsLoadingMore = true
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
		defer cancel()
		more, err := a.api.GetDirectorsPage(ctx, era, nextPage)
		a.update(func() {
			a.directorsLoadingMore = false
			if err != nil {
				a.directorsHasMore = false
				return
			}
			a.directorsPage = nextPage
			if len(more) == 0 {
				a.directorsHasMore = false
				return
			}
			seen := make(map[int]bool, len(a.directors))
			for _, d := range a.directors {
				seen[d.ID] = true
			}
			for _, d := range more {
				if !seen[d.ID] {
					seen[d.ID] = true
					a.directors = append(a.directors, d)
				}
			}
		})
	}()
}

func (a *App) loadShelf(slug string, page int) {
	if a.api == nil {
		return
	}
	gen := a.shelfGen.Add(1)
	a.shelfLoading = true
	a.shelfErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		resp, err := a.api.GetShelf(ctx, slug, page)
		a.update(func() {
			if a.shelfGen.Load() != gen {
				return
			}
			a.shelfLoading = false
			if err != nil {
				a.shelfErr = err.Error()
				return
			}
			a.shelf = resp
		})
	}()
}

func (a *App) loadSearch(query, tab string, page int) {
	if a.api == nil {
		return
	}
	gen := a.searchGen.Add(1)
	a.searchLoading = true
	a.searchErr = ""
	mediaType := ""
	switch tab {
	case "movie", "films":
		mediaType = "movie"
	case "tv", "series":
		mediaType = "tv"
	case "actors", "directors", "artists":
		mediaType = "person"
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		resp, err := a.api.Search(ctx, query, mediaType, page)
		a.update(func() {
			if a.searchGen.Load() != gen {
				return
			}
			a.searchLoading = false
			if err != nil {
				a.searchErr = err.Error()
				return
			}
			a.searchResp = resp
		})
	}()
}

func (a *App) loadMovie(id int) {
	if a.api == nil {
		return
	}
	gen := a.detailGen.Add(1)
	a.movie = nil
	a.movieLoading = true
	a.movieErr = ""
	a.movieMagnets = nil
	a.showDownloadMenu = false
	a.downloadLoading = false
	a.downloadErr = ""
	a.downloadMenuMovieID = 0

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		m, err := a.api.GetMovie(ctx, id)
		a.update(func() {
			if a.detailGen.Load() != gen {
				return
			}
			a.movieLoading = false
			if err != nil {
				a.movieErr = err.Error()
				return
			}
			a.movie = m
		})
	}()

	// Pre-warm sources quietly in the background so clicking Play starts faster.
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		mags, err := a.api.GetMovieMagnets(ctx, id, false)
		if err != nil {
			return
		}
		a.update(func() {
			if a.detailGen.Load() != gen {
				return
			}
			a.movieMagnets = mags
		})
	}()
}

func (a *App) loadTV(id int) {
	if a.api == nil {
		return
	}
	gen := a.detailGen.Add(1)
	a.tv = nil
	a.tvLoading = true
	a.tvErr = ""
	a.season = nil
	a.selectedSeason = 1
	a.selectedEpisode = 1

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		tv, err := a.api.GetTV(ctx, id)
		if err != nil {
			a.update(func() {
				if a.detailGen.Load() != gen {
					return
				}
				a.tvLoading = false
				a.tvErr = err.Error()
			})
			return
		}
		firstSeason := 1
		if len(tv.Seasons) > 0 {
			foundRegular := false
			for _, s := range tv.Seasons {
				if s.SeasonNumber > 0 {
					firstSeason = s.SeasonNumber
					foundRegular = true
					break
				}
			}
			if !foundRegular {
				firstSeason = tv.Seasons[0].SeasonNumber
			}
		}
		a.update(func() {
			if a.detailGen.Load() != gen {
				return
			}
			a.tv = tv
			a.tvLoading = false
			a.selectedSeason = firstSeason
		})
		a.loadSeason(id, firstSeason, gen)
	}()
}

func (a *App) loadSeason(tvID, seasonNum int, gen uint64) {
	if a.api == nil {
		return
	}
	if gen == 0 {
		gen = a.detailGen.Load()
	}
	a.selectedSeason = seasonNum
	a.season = nil
	a.seasonLoading = true
	a.seasonErr = ""

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		sd, err := a.api.GetSeason(ctx, tvID, seasonNum)
		a.update(func() {
			if a.detailGen.Load() != gen {
				return
			}
			a.seasonLoading = false
			if err != nil {
				a.seasonErr = err.Error()
				return
			}
			a.season = sd
			if len(sd.Episodes) > 0 {
				a.selectedEpisode = sd.Episodes[0].EpisodeNumber
			}
		})
	}()
}

func (a *App) loadPerson(id int, isDirector bool) {
	if a.api == nil {
		return
	}
	gen := a.detailGen.Add(1)
	a.person = nil
	a.directorResp = nil
	a.personLoading = true
	a.personErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		if isDirector {
			dr, err := a.api.GetDirector(ctx, id)
			a.update(func() {
				if a.detailGen.Load() != gen {
					return
				}
				a.personLoading = false
				if err != nil {
					a.personErr = err.Error()
					return
				}
				a.directorResp = dr
			})
			return
		}
		pr, err := a.api.GetPerson(ctx, id)
		a.update(func() {
			if a.detailGen.Load() != gen {
				return
			}
			a.personLoading = false
			if err != nil {
				a.personErr = err.Error()
				return
			}
			a.person = pr
			if pr != nil && len(pr.Acting) == 0 && len(pr.Directing) > 0 {
				a.personTab = "directing"
			} else {
				a.personTab = "films"
			}
		})
	}()
}
