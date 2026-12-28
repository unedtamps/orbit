package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/unedtamps/orbit-desktop/internal/api"
)

const (
	searchPreviewMinChars = 2
	searchPreviewDebounce = 240 * time.Millisecond
	searchPreviewLimit    = 6
)

func (a *App) closeSearchPreview() {
	a.searchPreviewOpen = false
	a.searchPreviewLoading = false
	a.searchPreviewGen.Add(1)
}

func (a *App) onNavSearchChanged() {
	q := strings.TrimSpace(a.navSearch)
	if len([]rune(q)) < searchPreviewMinChars {
		a.searchPreviewOpen = false
		a.searchPreviewLoading = false
		a.searchPreviewQuery = ""
		a.searchPreviewResults = nil
		a.searchPreviewGen.Add(1)
		return
	}
	if a.route.kind == routeSearch && strings.EqualFold(q, strings.TrimSpace(a.route.query)) {
		a.closeSearchPreview()
		return
	}
	if a.api == nil {
		return
	}

	a.searchPreviewOpen = true
	a.searchPreviewLoading = true
	gen := a.searchPreviewGen.Add(1)
	go func() {
		timer := time.NewTimer(searchPreviewDebounce)
		defer timer.Stop()
		select {
		case <-a.ctx.Done():
			return
		case <-timer.C:
		}
		if a.searchPreviewGen.Load() != gen {
			return
		}
		ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
		defer cancel()
		resp, err := a.api.Search(ctx, q, "", 1)
		a.update(func() {
			if a.searchPreviewGen.Load() != gen {
				return
			}
			a.searchPreviewLoading = false
			a.searchPreviewQuery = q
			if err != nil || resp == nil {
				a.searchPreviewResults = nil
				return
			}
			if len(resp.Results) > searchPreviewLimit {
				a.searchPreviewResults = append([]api.SearchResult(nil), resp.Results[:searchPreviewLimit]...)
			} else {
				a.searchPreviewResults = append([]api.SearchResult(nil), resp.Results...)
			}
		})
	}()
}

func searchPreviewMeta(r api.SearchResult) string {
	var parts []string
	switch r.MediaType {
	case "tv":
		parts = append(parts, "Series")
	case "person":
		if isDirectorResult(r) {
			parts = append(parts, "Director")
		} else {
			parts = append(parts, "Person")
		}
	default:
		parts = append(parts, "Film")
	}
	if r.MediaType != "person" {
		if y := r.DisplayYear(); y != "" {
			parts = append(parts, y)
		}
		if r.VoteAverage > 0 {
			parts = append(parts, fmt.Sprintf("★ %.1f", r.VoteAverage))
		}
	}
	return strings.Join(parts, " · ")
}

func searchPreviewThumbURL(r api.SearchResult) string {
	if r.MediaType == "person" {
		return api.ProfileURL(r.ProfilePath, "w185")
	}
	return api.PosterURL(r.PosterPath, "w92")
}

func (a *App) viewSearchPreview(c *ui.Context) {
	if !a.searchPreviewOpen || a.route.kind == routePlayer {
		return
	}
	q := strings.TrimSpace(a.navSearch)
	if len([]rune(q)) < searchPreviewMinChars {
		return
	}

	// Click-outside dismiss layer below the dropdown (keeps the top nav search
	// input clickable so the user can keep typing seamlessly).
	backdrop := ui.ButtonBase(c.Key("nav-search-preview-backdrop")).
		Absolute().Top(navHeight).Left(0).Right(0).Bottom(0).
		Background(ui.Transparent).
		Label("Close search preview")
	if backdrop.Clicked() {
		a.closeSearchPreview()
	}

	// Right-aligned flush with the nav search box (24 padding + 34 settings + 18 gap = 76).
	ui.Column(c.Key("nav-search-preview")).
		Absolute().Top(navHeight+4).Right(76).
		Width(348).
		Padding(6).
		Gap(2).
		Background(ui.RGBA(14, 14, 14, 0.98)).
		Border(1, borderStrong).
		Radius(cardRadius).
		Clip().
		Transition(animModalEnter).
		Children(func() {
			if a.searchPreviewLoading && len(a.searchPreviewResults) == 0 {
				ui.Row(c).FillWidth().Center().Padding(20, 12).Children(func() {
					ui.Spinner(c)
				})
				return
			}

			if len(a.searchPreviewResults) == 0 {
				ui.Box(c).FillWidth().Center().Padding(18, 12).Children(func() {
					ui.Text(c, "No matches").FontSize(12).TextColor(inkMuted)
				})
				return
			}

			for i, item := range a.searchPreviewResults {
				r := item
				row := ui.ButtonBase(c.Key(fmt.Sprintf("sp-%d-%s-%d", i, r.MediaType, r.ID))).
					FillWidth().
					Padding(6, 8).
					Gap(10).
					AlignItems(ui.Center).
					Radius(cardRadius).
					Cursor(ui.CursorPointer)
				targetBg := ui.Transparent
				targetBd := ui.Transparent
				if row.Hovered() {
					targetBg = bgSurfaceHover
					targetBd = borderHairline
				}
				row.Background(targetBg).
					Border(1, targetBd).
					Children(func() {
						ui.Box(c).
							Size(32, 48).
							Background(bgTrueBlack).
							Border(1, borderHairline).
							Radius(cardRadius).
							Clip().
							Shrink(0).
							Children(func() {
								if u := searchPreviewThumbURL(r); u != "" {
									netimage.Image(c, u, netimage.Options{
										Placeholder: bgTrueBlack,
										Fit:         ui.Cover,
										MaxSide:     120,
										NoFade:      true,
									}).Fill()
								}
							})

						ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
							ui.Text(c, r.DisplayTitle()).
								FontSize(13).
								FontWeight(600).
								TextColor(inkPrimary).
								SingleLine().
								Ellipsis("…")
							ui.Text(c, searchPreviewMeta(r)).
								FontSize(11).
								TextColor(inkMuted).
								FontFeatures("tnum").
								SingleLine().
								Ellipsis("…")
						})
					})
				if row.Clicked() {
					a.closeSearchPreview()
					a.openResult(r)
				}
			}

			// Quiet footer action to open the full search grid
			ui.Box(c).FillWidth().PaddingTop(4).MarginTop(2).BorderWidth(1, 0, 0, 0).BorderColor(borderHairline).Children(func() {
				more := ui.ButtonBase(c.Key("sp-see-all")).
					FillWidth().
					Justify(ui.SpaceBetween).
					AlignItems(ui.Center).
					Padding(6, 8).
					Radius(cardRadius).
					Cursor(ui.CursorPointer)
				bgTarget := ui.Transparent
				fgTarget := inkSecondary
				if more.Hovered() {
					bgTarget = bgSurfaceHover
					fgTarget = accentGold
				}
				more.Background(bgTarget).Children(func() {
					ui.Text(c, "SEE ALL RESULTS").
						FontSize(10.5).
						FontWeight(700).
						LetterSpacing(1.2).
						TextColor(fgTarget).
						SingleLine()
					ui.Icon(c, iconChevronRightSVG).FontSize(12).TextColor(fgTarget)
				})
				if more.Clicked() {
					a.openSearch(a.navSearch, "all", 1)
				}
			})
		})
}
