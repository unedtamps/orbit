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
			// Band I: Signature Criterion Channel Split-Panel Spotlight Hero
			a.viewHeroBanner(c, a.home.Spotlight)

			// Band II: Archival Ivory Criterion Collection Marquee Strip
			collectionItems := pickCollectionItems(a.home.Shelves)
			if len(collectionItems) > 0 {
				a.viewCollectionIvoryBand(c, collectionItems)
			}

			// Band II.5: Continue Watching (right above Now Playing)
			if cw := a.continueWatchingItems(); len(cw) > 0 {
				a.viewContinueWatchingBand(c, cw)
			}

			// Band III: Curated Obsidian Shelves (16:9 widescreen + portrait)
			for _, shelf := range a.home.Shelves {
				if len(shelf.Items) == 0 {
					continue
				}
				a.viewHomeShelf(c, shelf)
			}

			// Band IV: Directors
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

func (a *App) viewHeroBanner(c *ui.Context, items []api.SpotlightItem) {
	if len(items) == 0 {
		return
	}
	if a.heroIdx >= len(items) || a.heroIdx < 0 {
		a.heroIdx = 0
	}
	maxSwitch := min(len(items), 4)
	if a.heroLastSwitch.IsZero() {
		a.heroLastSwitch = time.Now()
	}

	hero := ui.Box(c.Key("criterion-hero")).
		FillWidth().
		Height(490).
		Background(bgTrueBlack).
		Clip()
	paused := hero.Hovered()

	elapsed := time.Since(a.heroLastSwitch)
	if !paused && maxSwitch > 1 && elapsed >= heroAutoAdvanceInterval {
		a.heroIdx = (a.heroIdx + 1) % maxSwitch
		a.heroLastSwitch = time.Now()
		elapsed = 0
	}
	progress := float32(elapsed.Seconds() / heroAutoAdvanceInterval.Seconds())
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	if !paused && maxSwitch > 1 {
		c.AnimationFrame()
	}

	active := items[a.heroIdx]

	hero.Children(func() {
		// Split-panel layout: 35% matte pure black editorial left + 65% unobstructed film frame right.
		ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
			// Left ~35% pure matte black editorial panel
			ui.Column(c).
				Grow(36).
				MinWidth(380).
				MaxWidth(520).
				FillHeight().
				Background(bgTrueBlack).
				Padding(42, 32, 32, edgeGutter).
				Justify(ui.SpaceBetween).
				Children(func() {
					// Top editorial eyebrow + animated content block
					ui.Column(c.Key(fmt.Sprintf("hero-copy-%d", a.heroIdx))).
						Grow(1).
						Justify(ui.Center).
						Gap(14).
						Transition(animHeroSwap).
						Children(func() {
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								ui.Box(c).Size(18, 1.5).Background(accentGold)
								ui.Textf(c, "SPOTLIGHT · %02d", a.heroIdx+1).
									FontSize(10).
									FontWeight(700).
									LetterSpacing(2.2).
									TextColor(accentGold).
									FontFeatures("tnum").
									SingleLine()
							})

							ui.Text(c, active.Title).
								FontSize(36).
								FontWeight(700).
								LineHeight(1.08).
								LetterSpacing(-0.6).
								TextColor(inkPrimary).
								MaxLines(2)

							ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
								if len(active.ReleaseDate) >= 4 {
									ui.Text(c, active.ReleaseDate[:4]).
										FontSize(12).
										FontWeight(600).
										TextColor(ui.RGB(154, 154, 154)).
										FontFeatures("tnum")
								}
								if active.VoteAverage > 0 {
									if len(active.ReleaseDate) >= 4 {
										ui.Text(c, "·").FontSize(12).TextColor(inkMuted)
									}
									ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
										ui.Icon(c, iconStarSVG).FontSize(10).TextColor(accentGold)
										ui.Textf(c, "%.1f", active.VoteAverage).
											FontSize(12).
											FontWeight(700).
											TextColor(ui.RGB(214, 214, 214)).
											FontFeatures("tnum")
									})
								}
							})

							if active.Overview != "" {
								ui.Text(c, active.Overview).
									FontSize(13).
									LineHeight(1.55).
									TextColor(ui.RGB(154, 154, 154)).
									MaxLines(2)
							}

							ui.Row(c).Gap(10).MarginTop(8).AlignItems(ui.Center).Children(func() {
								if active.MediaType != "tv" {
									if playPrimaryBtn(c, "hero-play", "Play") {
										a.playMovie(active.ID, active.Title, nil)
									}
									if editorialBtn(c, "hero-details", "Details", false) {
										a.openMovie(active.ID)
									}
								} else {
									if playPrimaryBtn(c, "hero-series", "Episodes") {
										a.openTV(active.ID)
									}
								}
							})
						})

					// Bottom-left minimal 01 02 03 04 slide indicators with Criterion amber-gold progress line
					ui.Row(c).Gap(14).AlignItems(ui.Center).Children(func() {
						for i := 0; i < maxSwitch; i++ {
							idx := i
							activeTab := idx == a.heroIdx
							btn := ui.ButtonBase(c.Key(fmt.Sprintf("hero-sw-%d", idx))).
								Column().
								AlignItems(ui.Start).
								Gap(5).
								Padding(4, 2).
								Cursor(ui.CursorPointer)
							targetFg := inkMuted
							if activeTab {
								targetFg = inkPrimary
							} else if btn.Hovered() {
								targetFg = inkSecondary
							}
							fg := btn.AnimateColor("fg", targetFg, animHover)
							btn.Children(func() {
								ui.Textf(c, "%02d", idx+1).
									FontSize(11).
									FontWeight(700).
									LetterSpacing(1.2).
									FontFeatures("tnum").
									TextColor(fg)
								// Thin progress track under each slide indicator
								ui.Box(c).Size(28, 2).Background(ui.RGBA(255, 255, 255, 0.14)).Clip().Children(func() {
									if activeTab {
										fillW := float32(28) * progress
										if maxSwitch <= 1 {
											fillW = 28
										}
										ui.Box(c).Size(fillW, 2).Background(accentGold)
									}
								})
							})
							if btn.Clicked() {
								a.heroIdx = idx
								a.heroLastSwitch = time.Now()
							}
						}
					})
				})

			// Right ~64% full-bleed widescreen film frame with left feather into pure black
			ui.Box(c).Grow(64).FillHeight().Background(bgTrueBlack).Clip().Children(func() {
				if u := api.BackdropURL(active.BackdropPath, "w1280"); u != "" {
					ui.Box(c.Key(fmt.Sprintf("hero-img-%d", a.heroIdx))).
						Fill().
						Transition(animBackdropSwap).
						Children(func() {
							netimage.Image(c, u, netimage.Options{
								Placeholder: bgTrueBlack,
								Fit:         ui.Cover,
								MaxSide:     1600,
							}).Fill()
						})
				}

				// Seamless left-edge linear gradient feather into #000000 editorial panel
				ui.Box(c).
					Absolute().Top(0).Left(0).Right(0).Bottom(0).
					LinearGradient(ui.LinearGradient{
						Angle: 90,
						Stops: []ui.GradientStop{
							{Color: bgTrueBlack, At: 0},
							{Color: ui.RGBA(0, 0, 0, 0.82), At: 0.14},
							{Color: ui.RGBA(0, 0, 0, 0.24), At: 0.36},
							{Color: ui.RGBA(0, 0, 0, 0), At: 0.62},
						},
					})

				// Subtle bottom vignette grounding into the shelf/band below
				ui.Box(c).
					Absolute().Top(0).Left(0).Right(0).Bottom(0).
					LinearGradient(ui.LinearGradient{
						Angle: 180,
						Stops: []ui.GradientStop{
							{Color: ui.RGBA(0, 0, 0, 0.18), At: 0},
							{Color: ui.RGBA(0, 0, 0, 0), At: 0.25},
							{Color: ui.RGBA(0, 0, 0, 0), At: 0.78},
							{Color: ui.RGBA(0, 0, 0, 0.55), At: 1},
						},
					})
			})
		})
	})
}

func pickCollectionItems(shelves []api.ShelfPayload) []api.SearchResult {
	for _, s := range shelves {
		slug := strings.ToLower(s.Slug)
		if strings.Contains(slug, "acclaim") || strings.Contains(slug, "top") || strings.Contains(slug, "classic") {
			if len(s.Items) >= 4 {
				return s.Items[:min(len(s.Items), 10)]
			}
		}
	}
	if len(shelves) > 0 && len(shelves[0].Items) > 0 {
		return shelves[0].Items[:min(len(shelves[0].Items), 10)]
	}
	return nil
}

// Archival Ivory Criterion Collection band with smooth auto-rolling marquee
// (pauses automatically on hover so clicking any edition feels effortless).
func (a *App) viewCollectionIvoryBand(c *ui.Context, items []api.SearchResult) {
	const (
		cardW        float32 = 158
		cardGap      float32 = 18
		marqueeSpeed float32 = 32 // DIPs per second
	)

	ui.Column(c).
		FillWidth().
		Background(ivoryBg).
		Padding(40, 0, 44, 0).
		Gap(24).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				MarginX(edgeGutter).
				PaddingBottom(14).
				BorderWidth(0, 0, 1, 0).
				BorderColor(ivoryRule).
				Children(func() {
					ui.Text(c, "The Collection").
						FontSize(32).
						FontWeight(400).
						Italic().
						LetterSpacing(-0.5).
						TextColor(ivoryInk)
					ui.Textf(c, "001 — %03d", len(items)).
						FontSize(11).
						FontWeight(700).
						LetterSpacing(1.6).
						TextColor(ivoryMuted).
						FontFeatures("tnum")
				})

			viewport := ui.Box(c.Key("ivory-marquee")).
				FillWidth().
				PaddingX(edgeGutter).
				Clip()

			paused := viewport.Hovered()
			now := time.Now()
			cycleW := float32(len(items)) * (cardW + cardGap)
			if cycleW > 0 {
				if !a.marqueeLast.IsZero() && !paused {
					dt := now.Sub(a.marqueeLast)
					if dt > 50*time.Millisecond {
						dt = 50 * time.Millisecond
					}
					if dt > 0 {
						a.marqueeOffset += float32(dt.Seconds()) * marqueeSpeed
						for a.marqueeOffset >= cycleW {
							a.marqueeOffset -= cycleW
						}
					}
				}
				a.marqueeLast = now
				if !paused {
					c.AnimationFrame()
				}
			}

			viewport.Children(func() {
				ui.Row(c).
					Gap(cardGap).
					PaddingBottom(4).
					Translate(-a.marqueeOffset, 0).
					Children(func() {
						for copyIdx := 0; copyIdx < 2; copyIdx++ {
							for i, item := range items {
								key := fmt.Sprintf("spine-%d-%d-%s-%d", copyIdx, i, item.MediaType, item.ID)
								if spineCard(c, key, i+1, item, cardW) {
									a.openResult(item)
								}
							}
						}
					})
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
		Padding(34, edgeGutter, 12, edgeGutter).
		Gap(16).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(12).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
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
	targetBorder := borderHairline
	targetScale := float32(1.0)
	targetTitle := inkPrimary
	targetHover := float32(0)
	if hovered {
		targetBorder = ui.RGB(215, 215, 215)
		targetScale = 1.035
		targetTitle = ctaBg
		targetHover = 1
	}
	border := card.AnimateColor("border", targetBorder, animHover)
	scale := card.AnimateTo("zoom", targetScale, animHover)
	titleCol := card.AnimateColor("title", targetTitle, animHover)
	hoverOp := card.AnimateTo("hover-play", targetHover, animHover)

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
						MaxSide:     540,
					}).Fill().TransformOrigin(0.5, 0.5).Scale(scale, scale)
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
				if hoverOp > 0.02 {
					ui.Box(c).
						Absolute().Top(0).Left(0).Right(0).Bottom(0).
						Background(ui.RGBA(0, 0, 0, 0.36*hoverOp)).
						Center().
						Opacity(hoverOp).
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
	landscape := isLandscapeShelf(shelf.Slug)

	ui.Column(c).
		FillWidth().
		Background(bgObsidian).
		Padding(34, edgeGutter, 12, edgeGutter).
		Gap(16).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(12).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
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

			ui.ScrollHorizontal(c.Key("shelf-row-" + shelf.Slug)).FillWidth().Children(func() {
				ui.Row(c).Gap(16).PaddingBottom(10).Children(func() {
					for _, item := range shelf.Items {
						tag := ""
						if item.MediaType == "tv" {
							tag = "SERIES"
						}
						key := fmt.Sprintf("card-%s-%s-%d", shelf.Slug, item.MediaType, item.ID)
						if landscape {
							imgURL := api.BackdropURL(item.BackdropPath, "w780")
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
}

func (a *App) viewDirectorsBand(c *ui.Context, directors []api.DirectorCard) {
	ui.Column(c).
		FillWidth().
		Background(bgObsidian).
		Padding(38, edgeGutter, 52, edgeGutter).
		Gap(18).
		BorderWidth(1, 0, 0, 0).
		BorderColor(borderHairline).
		Children(func() {
			ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(12).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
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

	targetBorder := borderHairline
	targetTitle := inkPrimary
	targetScale := float32(1.0)
	targetColorOp := float32(0.0)
	if hovered {
		targetBorder = ui.RGB(215, 215, 215)
		targetTitle = ctaBg
		targetScale = 1.035
		targetColorOp = 1.0
	}
	border := card.AnimateColor("border", targetBorder, animHover)
	titleCol := card.AnimateColor("title", targetTitle, animHover)
	scale := card.AnimateTo("zoom", targetScale, animHover)
	colorOp := card.AnimateTo("color", targetColorOp, ui.Animation{
		Duration:  220 * time.Millisecond,
		Ease:      ui.EaseOut,
		NonMotion: true,
	})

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
						MaxSide:     420,
					}).Fill().Grayscale().TransformOrigin(0.5, 0.5).Scale(scale, scale)
					// Color portrait crossfading in smoothly on hover
					if colorOp > 0.01 {
						netimage.Image(c, u, netimage.Options{
							Placeholder: ui.Transparent,
							Fit:         ui.Cover,
							MaxSide:     420,
						}).Absolute().Top(0).Left(0).Right(0).Bottom(0).
							Opacity(colorOp).
							TransformOrigin(0.5, 0.5).
							Scale(scale, scale)
					}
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
			targetBg, targetBorder, targetFg := ui.Transparent, borderStrong, inkSecondary
			if prev.Hovered() {
				targetBg = ui.RGBA(245, 245, 245, 0.08)
				targetBorder = inkPrimary
				targetFg = inkPrimary
			}
			prev.Background(prev.AnimateColor("bg", targetBg, animHover)).
				Border(1, prev.AnimateColor("border", targetBorder, animHover)).
				Children(func() {
					fg := prev.AnimateColor("fg", targetFg, animHover)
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
			targetBg, targetBorder, targetFg := ui.Transparent, borderStrong, inkSecondary
			if next.Hovered() {
				targetBg = ui.RGBA(245, 245, 245, 0.08)
				targetBorder = inkPrimary
				targetFg = inkPrimary
			}
			next.Background(next.AnimateColor("bg", targetBg, animHover)).
				Border(1, next.AnimateColor("border", targetBorder, animHover)).
				Children(func() {
					fg := next.AnimateColor("fg", targetFg, animHover)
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
