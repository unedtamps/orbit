package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

const heroAutoAdvanceInterval = 9 * time.Second

func gridColumnsForWidth(w float32, minCard float32) int {
	if w <= 0 {
		return 5
	}
	usable := w - edgeGutter*2
	cols := int(math.Floor(float64(usable / (minCard + 18))))
	if cols < 2 {
		return 2
	}
	if cols > 6 {
		return 6
	}
	return cols
}

func isLandscapeShelf(slug string) bool {
	s := strings.ToLower(slug)
	return strings.Contains(s, "now-playing") ||
		strings.Contains(s, "essential-classics") ||
		strings.Contains(s, "world-cinema")
}

func (a *App) viewHome(c *ui.Context) {
	if a.homeLoading && a.home == nil {
		ui.Column(c).Fill().Center().Gap(12).Children(func() {
			ui.Spinner(c)
		})
		return
	}
	if a.homeErr != "" && a.home == nil {
		ui.Column(c).Fill().Center().Gap(14).Padding(36).Children(func() {
			ui.Text(c, "Unable to connect").FontSize(18).FontWeight(600).TextColor(inkPrimary)
			ui.Row(c).Gap(10).Children(func() {
				if editorialBtn(c, "home-retry", "Retry", true) {
					a.loadHome()
				}
				if editorialBtn(c, "home-settings", "Settings", false) {
					a.openSettings()
				}
			})
		})
		return
	}
	if a.home == nil {
		return
	}

	ui.Scroll(c).Fill().TrackScroll(&a.homeScroll).Children(func() {
		ui.Column(c).FillWidth().Children(func() {
			// Band I: Full-bleed Criterion Channel Spotlight hero dissolving into obsidian
			a.viewHeroBanner(c, a.home.Spotlight)

			// Band II: Continue Watching (always above Now Playing, tucked under the hero)
			if cw := a.continueWatchingItems(); len(cw) > 0 {
				a.viewContinueWatchingBand(c, cw)
			}

			// Band III: Lead dark shelf peeking smoothly under the hero (Now Playing preferred)
			leadIdx := -1
			for i, shelf := range a.home.Shelves {
				if len(shelf.Items) == 0 {
					continue
				}
				if leadIdx < 0 {
					leadIdx = i
				}
				slug := strings.ToLower(shelf.Slug)
				title := strings.ToLower(strings.TrimSpace(shelf.Title))
				if strings.Contains(slug, "now-playing") || title == "now playing" {
					leadIdx = i
					break
				}
			}
			if leadIdx >= 0 {
				a.viewHomeShelfLead(c, a.home.Shelves[leadIdx])
			}

			// Band IV: Remaining curated obsidian shelves
			for i, shelf := range a.home.Shelves {
				if i == leadIdx || len(shelf.Items) == 0 {
					continue
				}
				a.viewHomeShelf(c, shelf)
			}

			// Band V: Directors
			directors := a.home.Directors
			if len(a.directors) > 0 {
				directors = a.directors[:min(len(a.directors), 18)]
			}
			if len(directors) > 0 {
				a.viewDirectorsBand(c, directors)
			}
		})
	})
}

func (a *App) continueWatchingItems() []streamer.CacheMeta {
	if a.engine == nil {
		return nil
	}
	return filterContinueWatching(a.engine.ListCache(), 12)
}

func filterContinueWatching(items []streamer.CacheMeta, limit int) []streamer.CacheMeta {
	if len(items) == 0 || limit <= 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]streamer.CacheMeta, 0, min(len(items), limit))
	for _, it := range items {
		if it.ResumeSeconds <= 0 && it.BytesCompleted <= 0 && it.DiskBytes <= 0 {
			continue
		}
		dedupeKey := it.InfoHash
		if it.MediaID > 0 {
			kind := it.Kind
			if kind == "" {
				if it.Season > 0 || it.Episode > 0 {
					kind = "episode"
				} else {
					kind = "movie"
				}
			}
			dedupeKey = titleProgressKey(kind, it.MediaID, it.Season, it.Episode)
		}
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true
		out = append(out, it)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (a *App) viewContinueWatchingBand(c *ui.Context, items []streamer.CacheMeta) {
	ui.Column(c).
		FillWidth().
		Background(bgObsidian).
		Padding(16, edgeGutter, 12, edgeGutter).
		Gap(12).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(8).
				Children(func() {
					ui.Text(c, "Continue Watching").
						FontSize(20).
						FontWeight(600).
						LetterSpacing(0.2).
						TextColor(inkPrimary)
					if seeAllLink(c, "cw-see-all", "See All") {
						a.openLibrary()
					}
				})

			ui.ScrollHorizontal(c.Key("cw-row")).FillWidth().Children(func() {
				ui.Row(c).Gap(16).PaddingBottom(10).Children(func() {
					for _, entry := range items {
						item := entry
						if a.continueWatchingCard(c, item, 154) {
							a.playCachedItem(item)
						}
					}
				})
			})
		})
}

func (a *App) continueWatchingCard(c *ui.Context, item streamer.CacheMeta, width float32) bool {
	height := width * 1.5
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = strings.TrimSpace(item.FileName)
	}
	if title == "" {
		title = item.InfoHash
	}

	sub := "Ready"
	if item.ResumeSeconds >= 5 {
		sub = "Resume · " + formatDurationClock(time.Duration(item.ResumeSeconds*float64(time.Second)))
	} else if !item.Complete() {
		if pct := item.Percent(); pct > 0 {
			sub = fmt.Sprintf("%.0f%% cached", pct)
		}
	}

	barPct := item.Percent()
	if barPct < 0 {
		barPct = 0
	}
	if barPct > 100 {
		barPct = 100
	}

	card := ui.ButtonBase(c.Key("cw-" + item.InfoHash)).
		Column().
		Justify(ui.Start).
		AlignItems(ui.Stretch).
		Width(width).
		Gap(8).
		Shrink(0).
		Cursor(ui.CursorPointer).
		FocusRing(true).
		FocusRingColor(inkPrimary)
	hovered := card.Hovered()
	border := borderHairline
	scale := float32(1.0)
	titleCol := inkPrimary
	if hovered {
		border = ui.RGB(215, 215, 215)
		scale = 1.035
		titleCol = ctaBg
	}

	card.Children(func() {
		ui.Box(c).
			Size(width, height).
			Background(bgSurface).
			Border(1, border).
			Radius(cardRadius).
			Clip().
			Children(func() {
				if u := api.PosterURL(item.PosterPath, "w342"); u != "" {
					netimage.Image(c, u, netimage.Options{
						Placeholder: bgSurface,
						Fit:         ui.Cover,
						MaxSide:     320,
						NoFade:      true,
					}).Fill().TransformOrigin(0.5, 0.5).AnimatePose(ui.Pose{Scale: scale}, animHover)
				} else {
					ui.Box(c).Fill().Center().Padding(10).Children(func() {
						ui.Text(c, title).
							FontSize(12).
							FontWeight(600).
							TextColor(inkMuted).
							TextAlign(ui.Center).
							MaxLines(3)
					})
				}

				// Subtle centered play indicator on hover
				if hovered {
					ui.Box(c).
						Absolute().Top(0).Left(0).Right(0).Bottom(0).
						Background(ui.RGBA(0, 0, 0, 0.36)).
						Center().
						Children(func() {
							ui.Box(c).
								Size(42, 42).
								Radius(21).
								Background(ui.RGBA(245, 245, 245, 0.94)).
								Center().
								Children(func() {
									ui.Icon(c, iconPlaySVG).FontSize(16).TextColor(ctaInk)
								})
						})
				}

				// Criterion amber-gold bottom hairline bar
				if barPct > 0 {
					ui.Box(c).
						Absolute().Bottom(0).Left(0).Right(0).
						Height(3).
						Background(ui.RGBA(0, 0, 0, 0.55)).
						Children(func() {
							fillW := float32(barPct/100.0) * width
							if fillW < 6 {
								fillW = 6
							}
							ui.Box(c).Size(fillW, 3).Background(accentGold)
						})
				}
			})

		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, title).
				FontSize(12.5).
				FontWeight(600).
				TextColor(titleCol).
				SingleLine().
				Ellipsis("…")
			ui.Text(c, sub).
				FontSize(11).
				TextColor(inkMuted).
				FontFeatures("tnum").
				SingleLine().
				Ellipsis("…")
		})
	})
	return card.Clicked()
}

func (a *App) viewHomeShelf(c *ui.Context, shelf api.ShelfPayload) {
	a.renderHomeShelf(c, shelf, 28)
}

// viewHomeShelfLead renders the first dark shelf with tight top padding so it
// peeks naturally right under the hero's obsidian fade.
func (a *App) viewHomeShelfLead(c *ui.Context, shelf api.ShelfPayload) {
	a.renderHomeShelf(c, shelf, 16)
}

func (a *App) renderHomeShelf(c *ui.Context, shelf api.ShelfPayload, topPad float32) {
	landscape := isLandscapeShelf(shelf.Slug)
	stripHeight := float32(286)
	if landscape {
		stripHeight = 218
	}

	ui.Column(c).
		FillWidth().
		Background(bgObsidian).
		Padding(topPad, edgeGutter, 12, edgeGutter).
		Gap(12).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(8).
				Children(func() {
					ui.Text(c, shelf.Title).
						FontSize(20).
						FontWeight(600).
						LetterSpacing(0.2).
						TextColor(inkPrimary)
					if seeAllLink(c, fmt.Sprintf("shelf-all-%s", shelf.Slug), "See All") {
						a.openShelf(shelf.Slug, shelf.Title, 1)
					}
				})

			rowBox := ui.Box(c.Key("shelf-strip-" + shelf.Slug)).
				FillWidth().
				MinHeight(stripHeight)
			showCards := rowBox.InViewMargin(360)
			rowBox.Children(func() {
				ui.ScrollHorizontal(c.Key("shelf-row-" + shelf.Slug)).FillWidth().Children(func() {
					if !showCards {
						return
					}
					ui.Row(c).Gap(16).PaddingBottom(10).Children(func() {
						for _, item := range shelf.Items {
							tag := ""
							if item.MediaType == "tv" {
								tag = "SERIES"
							}
							key := fmt.Sprintf("card-%s-%s-%d", shelf.Slug, item.MediaType, item.ID)
							if landscape {
								imgURL := api.BackdropURL(item.BackdropPath, "w500")
								if imgURL == "" {
									imgURL = api.PosterURL(item.PosterPath, "w500")
								}
								if landscapeCard(c, key, item.DisplayTitle(), item.DisplayYear(), tag, imgURL, item.VoteAverage, 280) {
									a.openResult(item)
								}
							} else {
								if posterCard(c, key, item.DisplayTitle(), item.DisplayYear(), tag,
									api.PosterURL(item.PosterPath, "w342"), item.VoteAverage, 156) {
									a.openResult(item)
								}
							}
						}
					})
				})
			})
		})
}

func (a *App) viewDirectorsBand(c *ui.Context, directors []api.DirectorCard) {
	ui.Column(c).
		FillWidth().
		Background(bgObsidian).
		Padding(28, edgeGutter, 48, edgeGutter).
		Gap(14).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(8).
				Children(func() {
					ui.Text(c, "Directors").
						FontSize(20).
						FontWeight(600).
						LetterSpacing(0.2).
						TextColor(inkPrimary)
					if seeAllLink(c, "directors-all", "See All") {
						a.openDirectors()
					}
				})

			ui.ScrollHorizontal(c.Key("directors-row")).FillWidth().Children(func() {
				ui.Row(c).Gap(18).PaddingBottom(8).Children(func() {
					for _, d := range directors {
						if directorPortraitCard(c, fmt.Sprintf("dir-%d", d.ID), d, 150) {
							a.openDirector(d.ID)
						}
					}
				})
			})
		})
}

// directorPortraitCard renders an archival monochrome portrait that smoothly
// develops into rich color and gently zooms on hover, showing name and iconic titles.
func directorPortraitCard(c *ui.Context, key string, d api.DirectorCard, width float32) bool {
	card := ui.ButtonBase(c.Key(key)).
		Column().
		Justify(ui.Start).
		AlignItems(ui.Stretch).
		Width(width).
		Gap(8).
		Shrink(0).
		Cursor(ui.CursorPointer)
	hovered := card.Hovered()

	border := borderHairline
	titleCol := inkPrimary
	scale := float32(1.0)
	colorFade := float32(1.0)
	if hovered {
		border = ui.RGB(215, 215, 215)
		titleCol = ctaBg
		scale = 1.035
		colorFade = 0
	}

	card.Children(func() {
		ui.Box(c).
			Size(width, width*1.25).
			Background(bgSurface).
			Border(1, border).
			Radius(cardRadius).
			Clip().
			Children(func() {
				if u := api.ProfileURL(d.ProfilePath, "w342"); u != "" {
					// Archival monochrome base portrait
					netimage.Image(c, u, netimage.Options{
						Placeholder: bgSurface,
						Fit:         ui.Cover,
						MaxSide:     280,
						NoFade:      true,
					}).Fill().Grayscale().TransformOrigin(0.5, 0.5).AnimatePose(ui.Pose{Scale: scale}, animHover)
					// Color portrait always mounted, crossfading in smoothly on hover
					netimage.Image(c, u, netimage.Options{
						Placeholder: ui.Transparent,
						Fit:         ui.Cover,
						MaxSide:     280,
						NoFade:      true,
					}).Absolute().Top(0).Left(0).Right(0).Bottom(0).
						TransformOrigin(0.5, 0.5).
						AnimatePose(ui.Pose{Scale: scale, Fade: colorFade}, animHover)
				} else {
					ui.Box(c).Fill().Center().Children(func() {
						ui.Text(c, d.Name).FontSize(12).TextColor(inkMuted).TextAlign(ui.Center).Padding(8)
					})
				}
			})
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, d.Name).
				FontSize(12.5).
				FontWeight(600).
				TextColor(titleCol).
				SingleLine().
				Ellipsis("…")
			if kf := strings.TrimSpace(d.KnownFor); kf != "" {
				ui.Text(c, kf).
					FontSize(10.5).
					TextColor(inkMuted).
					SingleLine().
					Ellipsis("…")
			}
		})
	})
	return card.Clicked()
}

func (a *App) viewShelf(c *ui.Context) {
	winW, _ := c.Size()
	cols := gridColumnsForWidth(winW, 160)

	ui.Scroll(c).Fill().TrackScroll(&a.shelfScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(32, edgeGutter, 48, edgeGutter).Gap(24).Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(14).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
				Children(func() {
					title := a.route.title
					if a.shelf != nil && a.shelf.Title != "" {
						title = a.shelf.Title
					}
					ui.Text(c, title).FontSize(28).FontWeight(700).LetterSpacing(-0.4).TextColor(inkPrimary)
					if a.shelf != nil && a.shelf.TotalPages > 1 {
						ui.Textf(c, "%d / %d", a.shelf.Page, a.shelf.TotalPages).
							FontSize(12).FontWeight(600).TextColor(inkMuted).FontFeatures("tnum")
					}
				})

			if a.shelfLoading {
				ui.Row(c).FillWidth().Center().Padding(48).Children(func() {
					ui.Spinner(c)
				})
				return
			}
			if a.shelfErr != "" {
				ui.Text(c, "Unable to load titles.").FontSize(13).TextColor(accentRed)
				return
			}
			if a.shelf == nil || len(a.shelf.Items) == 0 {
				ui.Text(c, "No titles found.").FontSize(13).TextColor(inkMuted)
				return
			}

			cardW := max(140, (winW-edgeGutter*2-float32(cols-1)*18)/float32(cols))
			ui.Grid(c).Columns(cols).GapX(18).GapY(26).FillWidth().Children(func() {
				for _, item := range a.shelf.Items {
					tag := ""
					if item.MediaType == "tv" {
						tag = "SERIES"
					}
					if posterCard(c, fmt.Sprintf("grid-%s-%d", item.MediaType, item.ID),
						item.DisplayTitle(), item.DisplayYear(), tag,
						api.PosterURL(item.PosterPath, "w342"), item.VoteAverage, cardW) {
						a.openResult(item)
					}
				}
			})

			if a.shelf.TotalPages > 1 {
				a.viewPagination(c, a.shelf.Page, a.shelf.TotalPages, func(p int) {
					a.openShelf(a.route.slug, a.route.title, p)
				})
			}
		})
	})
}

func (a *App) viewSearch(c *ui.Context) {
	winW, _ := c.Size()
	cols := gridColumnsForWidth(winW, 160)

	ui.Scroll(c).Fill().TrackScroll(&a.searchScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(32, edgeGutter, 48, edgeGutter).Gap(22).Children(func() {
			ui.Row(c).PaddingBottom(14).BorderWidth(0, 0, 1, 0).BorderColor(borderHairline).Children(func() {
				ui.Textf(c, "“%s”", a.route.query).FontSize(28).FontWeight(700).LetterSpacing(-0.4).TextColor(inkPrimary)
			})

			tabs := []struct{ id, label string }{
				{"all", "All"},
				{"films", "Films"},
				{"series", "Series"},
				{"actors", "Actors"},
				{"directors", "Directors"},
				{"artists", "Artists"},
			}
			ui.Row(c).Gap(8).Wrap().Children(func() {
				for _, t := range tabs {
					if compactGhostBtn(c, "stab-"+t.id, t.label, a.searchTab == t.id) {
						a.searchTab = t.id
						a.loadSearch(a.route.query, t.id, 1)
					}
				}
			})

			if a.searchLoading {
				ui.Row(c).FillWidth().Center().Padding(48).Children(func() {
					ui.Spinner(c)
				})
				return
			}
			if a.searchErr != "" {
				ui.Text(c, "Search unavailable.").FontSize(13).TextColor(accentRed)
				return
			}
			if a.searchResp == nil {
				return
			}
			filtered := filterSearchResults(a.searchResp.Results, a.searchTab)
			if len(filtered) == 0 {
				ui.Text(c, "No results.").FontSize(13).TextColor(inkMuted)
				return
			}

			cardW := max(140, (winW-edgeGutter*2-float32(cols-1)*18)/float32(cols))
			ui.Grid(c).Columns(cols).GapX(18).GapY(26).FillWidth().Children(func() {
				for _, item := range filtered {
					imgURL := api.PosterURL(item.PosterPath, "w342")
					meta := item.DisplayYear()
					tag := ""
					if item.MediaType == "person" {
						imgURL = api.ProfileURL(item.ProfilePath, "w185")
						meta = item.KnownForDepartment
					} else if item.MediaType == "tv" {
						tag = "SERIES"
					}
					if posterCard(c, fmt.Sprintf("sr-%s-%d", item.MediaType, item.ID),
						item.DisplayTitle(), meta, tag, imgURL, item.VoteAverage, cardW) {
						a.openResult(item)
					}
				}
			})

			if a.searchResp.TotalPages > 1 {
				a.viewPagination(c, a.searchResp.Page, a.searchResp.TotalPages, func(p int) {
					a.loadSearch(a.route.query, a.searchTab, p)
				})
			}
		})
	})
}

func (a *App) viewDirectors(c *ui.Context) {
	winW, _ := c.Size()
	cols := gridColumnsForWidth(winW, 160)

	all := a.directors
	if len(all) == 0 && a.home != nil {
		all = a.home.Directors
	}

	era := a.directorsEra
	if era == "" {
		era = "all"
	}

	var shown []api.DirectorCard
	for _, d := range all {
		switch era {
		case "classic":
			if strings.EqualFold(strings.TrimSpace(d.Era), "classic") {
				shown = append(shown, d)
			}
		case "contemporary":
			if strings.EqualFold(strings.TrimSpace(d.Era), "contemporary") {
				shown = append(shown, d)
			}
		default:
			shown = append(shown, d)
		}
	}

	ui.Scroll(c).Fill().TrackScroll(&a.directorsScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(32, edgeGutter, 52, edgeGutter).Gap(22).Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(14).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
				Children(func() {
					ui.Row(c).Gap(12).AlignItems(ui.End).Children(func() {
						ui.Text(c, "Directors").FontSize(28).FontWeight(700).LetterSpacing(-0.4).TextColor(inkPrimary)
						if len(shown) > 0 {
							tagBadge(c, fmt.Sprintf("%d", len(shown)), bgSurface, inkSecondary, borderHairline)
						}
					})
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						if compactGhostBtn(c, "dir-era-all", "All", era == "all") {
							a.directorsEra = "all"
						}
						if compactGhostBtn(c, "dir-era-classic", "Classics", era == "classic") {
							a.directorsEra = "classic"
						}
						if compactGhostBtn(c, "dir-era-contemp", "Contemporary", era == "contemporary") {
							a.directorsEra = "contemporary"
						}
					})
				})

			if a.directorsLoading && len(all) == 0 {
				ui.Row(c).FillWidth().Center().Padding(48).Children(func() {
					ui.Spinner(c)
				})
				return
			}
			if len(shown) == 0 {
				msg := "No directors available."
				if len(all) > 0 && era != "all" {
					msg = "No directors in this era."
				}
				ui.Text(c, msg).FontSize(13).TextColor(inkMuted)
				return
			}
			cardW := max(145, (winW-edgeGutter*2-float32(cols-1)*20)/float32(cols))
			ui.Grid(c).Columns(cols).GapX(20).GapY(28).FillWidth().Children(func() {
				for _, d := range shown {
					if directorPortraitCard(c, fmt.Sprintf("dgrid-%d", d.ID), d, cardW) {
						a.openDirector(d.ID)
					}
				}
			})

			if a.directorsHasMore || a.directorsLoadingMore {
				ui.Row(c).FillWidth().Justify(ui.Center).MarginTop(12).Children(func() {
					if a.directorsLoadingMore {
						ui.Spinner(c)
					} else if editorialBtn(c, "dir-load-more", "Load More", false) {
						a.loadMoreDirectors()
					}
				})
			}
		})
	})
}

func (a *App) viewPagination(c *ui.Context, page, total int, onPage func(int)) {
	ui.Row(c).FillWidth().Justify(ui.Center).AlignItems(ui.Center).Gap(14).MarginTop(14).Children(func() {
		if page > 1 {
			prev := ui.ButtonBase(c.Key("pg-prev")).
				Padding(8, 16).
				Gap(6).
				AlignItems(ui.Center).
				Radius(cardRadius).
				Cursor(ui.CursorPointer)
			bg, borderCol, fg := ui.Transparent, borderStrong, inkSecondary
			if prev.Hovered() {
				bg = ui.RGBA(245, 245, 245, 0.08)
				borderCol = inkPrimary
				fg = inkPrimary
			}
			prev.Background(bg).
				Border(1, borderCol).
				Children(func() {
					ui.Icon(c, iconChevronLeftSVG).FontSize(12).TextColor(fg)
					ui.Text(c, "PREV").FontSize(10.5).FontWeight(700).LetterSpacing(1.5).TextColor(fg)
				})
			if prev.Clicked() {
				onPage(page - 1)
			}
		}
		ui.Textf(c, "%d / %d", page, total).
			FontSize(12).
			FontWeight(700).
			TextColor(inkSecondary).
			FontFeatures("tnum")
		if page < total {
			next := ui.ButtonBase(c.Key("pg-next")).
				Padding(8, 16).
				Gap(6).
				AlignItems(ui.Center).
				Radius(cardRadius).
				Cursor(ui.CursorPointer)
			bg, borderCol, fg := ui.Transparent, borderStrong, inkSecondary
			if next.Hovered() {
				bg = ui.RGBA(245, 245, 245, 0.08)
				borderCol = inkPrimary
				fg = inkPrimary
			}
			next.Background(bg).
				Border(1, borderCol).
				Children(func() {
					ui.Text(c, "NEXT").FontSize(10.5).FontWeight(700).LetterSpacing(1.5).TextColor(fg)
					ui.Icon(c, iconChevronRightSVG).FontSize(12).TextColor(fg)
				})
			if next.Clicked() {
				onPage(page + 1)
			}
		}
	})
}

func (a *App) openResult(r api.SearchResult) {
	switch r.MediaType {
	case "tv":
		a.openTV(r.ID)
	case "person":
		if isDirectorResult(r) {
			a.openDirector(r.ID)
		} else {
			a.openPerson(r.ID)
		}
	default:
		a.openMovie(r.ID)
	}
}
