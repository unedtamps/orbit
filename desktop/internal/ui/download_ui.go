package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

var iconDownloadSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M4 20h16"/></svg>`))

// movieDownloadStatus returns the live download status for a movie, or nil
// when the movie has no tracked download.
func (a *App) movieDownloadStatus(movieID int) *streamer.DownloadStatus {
	if a.engine == nil || movieID <= 0 {
		return nil
	}
	st, ok := a.engine.DownloadForMedia("movie", movieID)
	if !ok {
		return nil
	}
	return &st
}

// handleMovieDownloadClick opens the quality picker by default, or jumps to
// the downloads view when a download is already active or completed.
func (a *App) handleMovieDownloadClick(m *api.MovieDetails) {
	if m == nil {
		return
	}
	if st := a.movieDownloadStatus(m.ID); st != nil {
		switch st.State {
		case "metadata", "downloading", "completed":
			a.openDownloadsLibrary()
			return
		}
	}
	a.openMovieDownloadPicker(m.ID)
}

func (a *App) openDownloadsLibrary() {
	a.showDownloadMenu = false
	a.libraryFilter = "downloaded"
	a.openLibrary()
}

// openMovieDownloadPicker opens the quality picker for movieID, lazily
// fetching sources when none are loaded yet.
func (a *App) openMovieDownloadPicker(movieID int) {
	if movieID <= 0 {
		return
	}
	a.showDownloadMenu = true
	a.downloadMenuMovieID = movieID
	a.downloadErr = ""
	if len(a.movieMagnets) == 0 && !a.downloadLoading {
		a.loadMovieMagnetsForDownload(movieID)
	}
}

func (a *App) loadMovieMagnetsForDownload(movieID int) {
	if a.api == nil || a.downloadLoading {
		return
	}
	gen := a.detailGen.Load()
	a.downloadLoading = true
	a.downloadErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		mags, err := a.api.GetMovieMagnets(ctx, movieID, false)
		a.update(func() {
			if a.detailGen.Load() != gen {
				return
			}
			if a.movie == nil || a.movie.ID != movieID {
				return
			}
			a.downloadLoading = false
			if err != nil {
				a.downloadErr = err.Error()
				return
			}
			a.movieMagnets = mags
		})
	}()
}

func (a *App) startMovieDownload(m *api.MovieDetails, quality string, best api.MagnetResult) {
	if m == nil {
		return
	}
	if a.engine == nil {
		a.downloadErr = "Enable disk cache"
		return
	}
	uri := strings.TrimSpace(best.MagnetURI)
	if uri == "" {
		uri = strings.TrimSpace(best.Link)
	}
	if uri == "" {
		a.downloadErr = "Unavailable"
		return
	}
	meta := streamer.CacheMeta{
		Title:      m.Title,
		Kind:       "movie",
		MediaID:    m.ID,
		PosterPath: m.PosterPath,
		Quality:    quality,
		Pinned:     true,
	}
	eng := a.engine
	a.downloadErr = ""
	a.showDownloadMenu = false
	a.downloadMenuMovieID = 0
	go func() {
		if _, err := eng.StartDownload(uri, meta); err != nil {
			a.update(func() {
				a.downloadErr = err.Error()
			})
			return
		}
		a.update(func() {})
	}()
}

// downloadHeroButton renders the compact ghost button placed beside Play on
// the movie detail hero. It reflects live download state and ticks while active.
func (a *App) downloadHeroButton(c *ui.Context, st *streamer.DownloadStatus, onDownload func()) {
	label := "DOWNLOAD"
	fgTarget := inkSecondary
	borderTarget := borderHairline
	bgTarget := ui.Transparent
	active := false

	if st != nil {
		switch st.State {
		case "metadata":
			label = "STARTING"
			fgTarget = accentGold
			borderTarget = accentGold.Alpha(0.45)
			active = true
		case "downloading":
			pct := st.Percent
			if pct <= 0 && st.FileLength > 0 && st.DownloadedBytes > 0 {
				pct = float64(st.DownloadedBytes) * 100 / float64(st.FileLength)
			}
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			label = fmt.Sprintf("%.0f%%", pct)
			fgTarget = accentGold
			borderTarget = accentGold.Alpha(0.45)
			active = true
		case "completed":
			label = "DOWNLOADED"
			fgTarget = accentGreen
			borderTarget = accentGreen.Alpha(0.45)
			bgTarget = accentGreen.Alpha(0.06)
		}
	}

	b := ui.ButtonBase(c.Key("detail-download")).
		Padding(10, 16).
		Gap(8).
		Radius(cardRadius).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Shrink(0)

	targetBg, targetBorder, targetFg := bgTarget, borderTarget, fgTarget
	if b.Pressed() {
		targetBg = bgSurfaceRaised
		if st != nil && st.State == "completed" {
			targetFg = accentGreen
		} else {
			targetFg = inkPrimary
		}
	} else if b.Hovered() {
		if st != nil && st.State == "completed" {
			targetBg = accentGreen.Alpha(0.12)
			targetBorder = accentGreen.Alpha(0.7)
			targetFg = accentGreen
		} else if st != nil && (st.State == "metadata" || st.State == "downloading") {
			targetBg = bgSurfaceHover
			targetBorder = accentGold
			targetFg = accentGold
		} else {
			targetBg = bgSurfaceHover
			targetBorder = borderStrong
			targetFg = inkPrimary
		}
	}

	b.Background(targetBg).Border(1, targetBorder).Children(func() {
		ui.Icon(c, iconDownloadSVG).FontSize(11.5).TextColor(targetFg)
		ui.Text(c, label).
			FontSize(11).
			FontWeight(700).
			LetterSpacing(1.5).
			TextColor(targetFg).
			FontFeatures("tnum").
			SingleLine()
	})

	if b.Clicked() && onDownload != nil {
		onDownload()
	}
	if active {
		c.After(1 * time.Second)
	}
}

// viewDownloadPicker renders the compact Criterion-style quality modal for
// the current movie.
func (a *App) viewDownloadPicker(c *ui.Context) {
	if !a.showDownloadMenu || a.movie == nil {
		return
	}
	if a.downloadMenuMovieID != 0 && a.downloadMenuMovieID != a.movie.ID {
		return
	}
	m := a.movie

	ui.DialogBase(c, &a.showDownloadMenu, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.78)).Padding(20)
		panel.
			Width(320).
			Padding(14).
			Gap(8).
			Background(bgSurface).
			Border(1, borderStrong).
			Radius(cardRadius).
			Transition(animModalEnter)

		ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).
			PaddingBottom(8).
			BorderWidth(0, 0, 1, 0).
			BorderColor(borderHairline).
			Children(func() {
				ui.Text(c, "Download").FontSize(15).FontWeight(700).TextColor(inkPrimary)
				closeBtn := ui.ButtonBase(c.Key("dl-modal-close")).
					Size(24, 24).
					Border(1, borderHairline).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Close download")
				if closeBtn.Hovered() {
					closeBtn.Background(bgSurfaceHover).BorderColor(borderStrong)
				}
				closeBtn.Children(func() {
					ui.Icon(c, iconCloseSVG).FontSize(11).TextColor(inkSecondary)
				})
				if closeBtn.Clicked() {
					a.showDownloadMenu = false
				}
			})

		cacheEnabled := a.engine != nil && a.engine.CacheSummary().Enabled
		if !cacheEnabled {
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Enable disk cache").FontSize(12.5).TextColor(inkSecondary)
				if editorialBtn(c, "dl-settings", "Settings", false) {
					a.showDownloadMenu = false
					a.openSettings()
				}
			})
			return
		}

		if a.downloadLoading {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Gap(10).Padding(14, 0).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "Finding qualities…").FontSize(12).TextColor(inkSecondary)
			})
			return
		}

		plan := BuildSourcePlan(a.movieMagnets)
		qualities := plan.AvailableQualities()
		if len(a.movieMagnets) == 0 || len(qualities) == 0 {
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Unavailable").FontSize(12.5).TextColor(inkSecondary)
				if editorialBtn(c, "dl-retry", "Retry", false) {
					a.loadMovieMagnetsForDownload(m.ID)
				}
			})
			return
		}

		ui.Column(c).FillWidth().Gap(6).Children(func() {
			for _, q := range qualities {
				qual := q
				best := plan.Groups[qual][0]
				row := ui.ButtonBase(c.Key("dl-quality-"+qual)).
					FillWidth().
					Justify(ui.SpaceBetween).
					AlignItems(ui.Center).
					Padding(9, 10).
					Radius(cardRadius).
					Cursor(ui.CursorPointer)

				targetBg := ui.Transparent
				targetBorder := borderHairline
				if row.Hovered() {
					targetBg = bgSurfaceHover
					targetBorder = borderStrong
				}
				row.Background(targetBg).
					Border(1, targetBorder).
					Children(func() {
						ui.Text(c, qual).
							FontSize(13).
							FontWeight(700).
							TextColor(inkPrimary).
							SingleLine()
						if best.Size > 0 {
							ui.Text(c, formatBytes(int64(best.Size))).
								FontSize(11.5).
								TextColor(inkMuted).
								FontFeatures("tnum").
								SingleLine()
						}
					})
				if row.Clicked() {
					a.startMovieDownload(m, qual, best)
				}
			}
		})

		if a.downloadErr != "" {
			ui.Text(c, a.downloadErr).
				FontSize(11).
				TextColor(accentRed).
				SingleLine().
				Ellipsis("…")
		}
	})
}
