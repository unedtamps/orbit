package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

func (a *App) viewMovie(c *ui.Context) {
	if a.movieLoading && a.movie == nil {
		ui.Column(c).Fill().Center().Children(func() {
			ui.Spinner(c)
		})
		return
	}
	if a.movieErr != "" && a.movie == nil {
		ui.Column(c).Fill().Center().Gap(14).Padding(36).Children(func() {
			ui.Text(c, "Unable to load film").FontSize(16).FontWeight(600).TextColor(inkPrimary)
			if editorialBtn(c, "mv-retry", "Retry", true) {
				a.loadMovie(a.route.id)
			}
		})
		return
	}
	if a.movie == nil {
		return
	}
	m := a.movie

	saved := a.titleProgress[titleProgressKey("movie", m.ID, 0, 0)]
	watchedRatio := watchedProgressRatio(saved, m.Runtime)
	watchedTotal := time.Duration(m.Runtime) * time.Minute
	playLabel := "Play"
	if saved > 5*time.Second {
		if watchedRatio > 0 {
			playLabel = "Resume"
		} else {
			playLabel = "Resume · " + formatDurationClock(saved)
		}
	}

	ui.Scroll(c).Fill().TrackScroll(&a.detailScroll).Children(func() {
		ui.Column(c).FillWidth().Children(func() {
			_, winH := c.Size()
			heroH := max(float32(520), min(winH-navHeight-130, float32(660)))
			a.viewDetailHero(c, detailHeroProps{
				height:       heroH,
				backdropPath: m.BackdropPath,
				posterPath:   m.PosterPath,
				title:        m.Title,
				tagline:      m.Tagline,
				year:         yearOf(m.ReleaseDate),
				runtime:      formatRuntime(m.Runtime),
				rating:       m.VoteAverage,
				genres:       m.Genres,
				overview:     m.Overview,
				director:     m.Director(),
				playLabel:    playLabel,
				watchedPos:   saved,
				watchedTotal: watchedTotal,
				watchedRatio: watchedRatio,
				download:     a.movieDownloadStatus(m.ID),
				onPlay: func() {
					a.playMovieWithPoster(m.ID, m.Title, m.PosterPath, a.movieMagnets)
				},
				onDownload: func() {
					a.handleMovieDownloadClick(m)
				},
			})

			if m.Credits != nil && len(m.Credits.Cast) > 0 {
				ui.Column(c).FillWidth().Padding(24, edgeGutter, 44, edgeGutter).Children(func() {
					a.viewCastStrip(c, m.Credits.Cast)
				})
			}
		})
	})

	a.viewDownloadPicker(c)
}

func (a *App) viewTV(c *ui.Context) {
	if a.tvLoading && a.tv == nil {
		ui.Column(c).Fill().Center().Children(func() {
			ui.Spinner(c)
		})
		return
	}
	if a.tvErr != "" && a.tv == nil {
		ui.Column(c).Fill().Center().Gap(14).Padding(36).Children(func() {
			ui.Text(c, "Unable to load series").FontSize(16).FontWeight(600).TextColor(inkPrimary)
			if editorialBtn(c, "tv-retry", "Retry", true) {
				a.loadTV(a.route.id)
			}
		})
		return
	}
	if a.tv == nil {
		return
	}
	tv := a.tv

	ui.Scroll(c).Fill().TrackScroll(&a.detailScroll).Children(func() {
		ui.Column(c).FillWidth().Children(func() {
			meta := ""
			if tv.NumberOfSeasons > 0 {
				meta = fmt.Sprintf("%d Seasons", tv.NumberOfSeasons)
			}
			a.viewDetailHero(c, detailHeroProps{
				backdropPath: tv.BackdropPath,
				posterPath:   tv.PosterPath,
				title:        tv.Name,
				tagline:      tv.Tagline,
				year:         yearOf(tv.FirstAirDate),
				runtime:      meta,
				rating:       tv.VoteAverage,
				genres:       tv.Genres,
				overview:     tv.Overview,
			})

			ui.Column(c).FillWidth().Padding(28, edgeGutter, 52, edgeGutter).Gap(28).Children(func() {
				// Clean Season Tabs
				ui.Column(c).Gap(12).Children(func() {
					ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.End).
						PaddingBottom(12).
						BorderWidth(0, 0, 1, 0).
						BorderColor(borderHairline).
						Children(func() {
							ui.Textf(c, "Season %d", a.selectedSeason).FontSize(22).FontWeight(600).TextColor(inkPrimary)
							if a.season != nil && len(a.season.Episodes) > 0 {
								if playPrimaryBtn(c, "tv-play-batch", "Play Season") {
									startEp := a.firstUnwatchedEpisode(tv.ID, a.selectedSeason, a.season.Episodes)
									a.playSeasonBatch(tv.ID, a.selectedSeason, startEp, tv.Name, tv.PosterPath, a.season.Episodes)
								}
							}
						})

					ui.ScrollHorizontal(c.Key("tv-seasons")).FillWidth().Children(func() {
						ui.Row(c).Gap(8).PaddingBottom(4).Children(func() {
							for _, s := range orderedSeasons(tv.Seasons) {
								label := fmt.Sprintf("S%02d", s.SeasonNumber)
								if s.SeasonNumber == 0 {
									label = "Specials"
								}
								if compactGhostBtn(c, fmt.Sprintf("s-tab-%d", s.SeasonNumber), label, a.selectedSeason == s.SeasonNumber) {
									a.loadSeason(tv.ID, s.SeasonNumber, 0)
								}
							}
						})
					})
				})

				// Clean Episode List with smooth animated hover & direct Play buttons
				a.viewEpisodeList(c, tv)

				if tv.Credits != nil && len(tv.Credits.Cast) > 0 {
					a.viewCastStrip(c, tv.Credits.Cast)
				}
			})
		})
	})
}

func (a *App) viewEpisodeList(c *ui.Context, tv *api.TVDetails) {
	if a.seasonLoading {
		ui.Row(c).FillWidth().Center().Padding(32).Children(func() {
			ui.Spinner(c)
		})
		return
	}
	if a.seasonErr != "" {
		ui.Text(c, "Unable to load episodes.").FontSize(13).TextColor(accentRed)
		return
	}
	if a.season == nil || len(a.season.Episodes) == 0 {
		ui.Text(c, "No episodes available.").FontSize(13).TextColor(inkMuted)
		return
	}

	ui.Column(c).FillWidth().Gap(8).Children(func() {
		for _, episode := range a.season.Episodes {
			ep := episode
			epKey := titleProgressKey("episode", tv.ID, a.selectedSeason, ep.EpisodeNumber)
			saved := a.titleProgress[epKey]
			playLabel := "Play"
			if saved > 5*time.Second {
				playLabel = "Resume"
			}
			epWatched := a.isEpisodeWatched(tv.ID, a.selectedSeason, ep.EpisodeNumber)
			epRatio := watchedProgressRatio(saved, ep.Runtime)
			epTotal := time.Duration(ep.Runtime) * time.Minute

			row := ui.Row(c.Key(fmt.Sprintf("ep-%d-%d", ep.SeasonNumber, ep.EpisodeNumber))).
				FillWidth().
				Padding(12, 16).
				Gap(16).
				AlignItems(ui.Center).
				Radius(cardRadius)
			hovered := row.Hovered()
			rowBg := bgSurface
			rowBorder := borderHairline
			stillScale := float32(1.0)
			if hovered {
				rowBg = bgSurfaceHover
				rowBorder = borderStrong
				stillScale = 1.035
			}

			row.Background(rowBg).Border(1, rowBorder).Children(func() {
				// Episode still thumbnail
				if u := api.BackdropURL(ep.StillPath, "w300"); u != "" {
					ui.Box(c).Size(136, 76).Background(bgTrueBlack).Radius(cardRadius).Clip().Shrink(0).Children(func() {
						netimage.Image(c, u, netimage.Options{
							Placeholder: bgTrueBlack,
							Fit:         ui.Cover,
							MaxSide:     240,
							NoFade:      true,
						}).Fill().TransformOrigin(0.5, 0.5).AnimatePose(ui.Pose{Scale: stillScale}, animHover)
						if epRatio > 0 || epWatched {
							ui.Box(c).Absolute().Bottom(0).Left(0).Right(0).Height(3).Children(func() {
								watchedHairlineBar(c, 136, 3, epRatio, epWatched)
							})
						}
					})
				}

				ui.Column(c).Grow(1).Gap(4).Children(func() {
					ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
						ui.Textf(c, "%02d", ep.EpisodeNumber).
							FontSize(12).
							FontWeight(700).
							TextColor(inkMuted).
							FontFeatures("tnum")
						ui.Text(c, ep.Name).
							FontSize(14).
							FontWeight(600).
							TextColor(inkPrimary).
							SingleLine().
							Ellipsis("…").
							Grow(1)
						if epWatched {
							tagBadge(c, "Watched", accentGreen.Alpha(0.16), accentGreen, accentGreen.Alpha(0.45))
						} else if epRatio > 0 && epTotal > 0 {
							ui.Textf(c, "%s / %s", formatDurationClock(saved), formatDurationClock(epTotal)).
								FontSize(10.5).
								TextColor(accentGold).
								FontFeatures("tnum").
								Shrink(0)
						}
						if ep.Runtime > 0 {
							ui.Text(c, formatRuntime(ep.Runtime)).
								FontSize(11.5).
								TextColor(inkMuted).
								FontFeatures("tnum").
								Shrink(0)
						}
					})
					if ep.Overview != "" {
						ui.Text(c, ep.Overview).
							FontSize(12).
							LineHeight(1.42).
							TextColor(inkSecondary).
							MaxLines(2)
					}
				})

				if playPrimaryBtn(c, fmt.Sprintf("ep-play-%d-%d", a.selectedSeason, ep.EpisodeNumber), playLabel) {
					a.playerShowName = tv.Name
					a.playerEpisodes = append([]api.Episode(nil), a.season.Episodes...)
					epTitle := fmt.Sprintf("%s · S%02dE%02d", tv.Name, a.selectedSeason, ep.EpisodeNumber)
					if ep.Name != "" {
						epTitle += " — " + ep.Name
					}
					a.playEpisodeWithPoster(tv.ID, a.selectedSeason, ep.EpisodeNumber, epTitle, tv.PosterPath)
				}
			})
		}
	})
}

func (a *App) viewPerson(c *ui.Context) {
	if a.personLoading && a.person == nil && a.directorResp == nil {
		ui.Column(c).Fill().Center().Children(func() {
			ui.Spinner(c)
		})
		return
	}
	if a.personErr != "" {
		ui.Column(c).Fill().Center().Gap(14).Padding(36).Children(func() {
			ui.Text(c, "Unable to load filmography").FontSize(16).FontWeight(600).TextColor(inkPrimary)
		})
		return
	}

	var details *api.PersonDetails
	var films, series, directing []api.PersonCredit
	var dirFilms []api.SearchResult
	isDirView := a.directorResp != nil

	if a.directorResp != nil {
		details = a.directorResp.Person
		dirFilms = a.directorResp.Films
	} else if a.person != nil {
		details = a.person.Person
		films, series = splitPersonCredits(a.person.Acting)
		directing = a.person.Directing
	}
	if details == nil {
		return
	}

	winW, _ := c.Size()
	cols := gridColumnsForWidth(winW, 154)

	ui.Scroll(c).Fill().TrackScroll(&a.detailScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(36, edgeGutter, 56, edgeGutter).Gap(32).Children(func() {
			ui.Row(c).Gap(32).AlignItems(ui.Start).Children(func() {
				ui.Box(c).Size(190, 266).Background(bgSurface).Border(1, borderHairline).Radius(cardRadius).Clip().Shrink(0).Children(func() {
					if u := api.ProfileURL(details.ProfilePath, "w342"); u != "" {
						netimage.Image(c, u, netimage.Options{
							Placeholder: bgSurface,
							Fit:         ui.Cover,
							MaxSide:     380,
							NoFade:      true,
						}).Fill()
					}
				})
				ui.Column(c).Grow(1).Gap(10).Children(func() {
					ui.Text(c, details.Name).FontSize(36).FontWeight(700).LetterSpacing(-0.6).TextColor(inkPrimary)
					var meta []string
					if details.Birthday != "" {
						b := details.Birthday
						if details.Deathday != "" {
							b += " — " + details.Deathday
						}
						meta = append(meta, b)
					}
					if details.PlaceOfBirth != "" {
						meta = append(meta, details.PlaceOfBirth)
					}
					if len(meta) > 0 {
						ui.Text(c, strings.Join(meta, " · ")).FontSize(12).TextColor(inkMuted).FontFeatures("tnum")
					}
					if details.Biography != "" {
						ui.Text(c, details.Biography).FontSize(13.5).LineHeight(1.6).TextColor(inkSecondary).MaxWidth(760).MaxLines(8)
					}
				})
			})

			if isDirView {
				ui.Row(c).PaddingBottom(12).BorderWidth(0, 0, 1, 0).BorderColor(borderHairline).Children(func() {
					ui.Textf(c, "Films (%d)", len(dirFilms)).FontSize(22).FontWeight(600).TextColor(inkPrimary).FontFeatures("tnum")
				})
				cardW := max(140, (winW-edgeGutter*2-float32(cols-1)*18)/float32(cols))
				ui.Grid(c).Columns(cols).GapX(18).GapY(26).FillWidth().Children(func() {
					for _, item := range dirFilms {
						if posterCard(c, fmt.Sprintf("df-%d", item.ID), item.DisplayTitle(), item.DisplayYear(), "",
							api.PosterURL(item.PosterPath, "w342"), item.VoteAverage, cardW) {
							a.openResult(item)
						}
					}
				})
				return
			}

			// Actor tabs: strictly Films and Series (plus Directing for non-actor directors)
			isActor := strings.Contains(strings.ToLower(details.KnownForDepartment), "act")
			ui.Row(c).Gap(10).PaddingBottom(12).BorderWidth(0, 0, 1, 0).BorderColor(borderHairline).Children(func() {
				if compactGhostBtn(c, "ptab-films", fmt.Sprintf("Films (%d)", len(films)), a.personTab == "films") {
					a.personTab = "films"
				}
				if compactGhostBtn(c, "ptab-series", fmt.Sprintf("Series (%d)", len(series)), a.personTab == "series") {
					a.personTab = "series"
				}
				if !isActor && len(directing) > 0 {
					if compactGhostBtn(c, "ptab-dir", fmt.Sprintf("Directing (%d)", len(directing)), a.personTab == "directing") {
						a.personTab = "directing"
					}
				}
			})

			var shown []api.PersonCredit
			switch a.personTab {
			case "series":
				shown = series
			case "directing":
				shown = directing
			default:
				shown = films
			}
			if len(shown) == 0 {
				ui.Text(c, "No credits.").FontSize(13).TextColor(inkMuted)
				return
			}
			cardW := max(140, (winW-edgeGutter*2-float32(cols-1)*18)/float32(cols))
			ui.Grid(c).Columns(cols).GapX(18).GapY(26).FillWidth().Children(func() {
				for _, cr := range shown {
					tag := ""
					if cr.MediaType == "tv" {
						tag = "SERIES"
					}
					if posterCard(c, fmt.Sprintf("pc-%s-%s-%d", a.personTab, cr.MediaType, cr.ID),
						cr.DisplayTitle(), cr.DisplayYear(), tag, api.PosterURL(cr.PosterPath, "w342"), cr.VoteAverage, cardW) {
						if cr.MediaType == "tv" {
							a.openTV(cr.ID)
						} else {
							a.openMovie(cr.ID)
						}
					}
				}
			})
		})
	})
}

type detailHeroProps struct {
	height       float32
	backdropPath string
	posterPath   string
	title        string
	tagline      string
	year         string
	runtime      string
	rating       float64
	genres       []api.Genre
	overview     string
	director     *api.CrewMember
	playLabel    string
	watchedPos   time.Duration
	watchedTotal time.Duration
	watchedRatio float32
	download     *streamer.DownloadStatus
	onPlay       func()
	onDownload   func()
}

func (a *App) viewDetailHero(c *ui.Context, p detailHeroProps) {
	heroH := p.height
	if heroH <= 0 {
		heroH = 460
	}
	ui.Box(c).FillWidth().Height(heroH).Background(bgTrueBlack).Clip().Children(func() {
		if u := api.BackdropURL(p.backdropPath, "w1280"); u != "" {
			netimage.Image(c, u, netimage.Options{
				Placeholder: bgTrueBlack,
				Fit:         ui.Cover,
				MaxSide:     1280,
			}).Fill()
		}
		// Vertical cinema scrim
		ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).
			LinearGradient(ui.LinearGradient{
				Angle: 180,
				Stops: []ui.GradientStop{
					{Color: ui.RGBA(0, 0, 0, 0.36), At: 0},
					{Color: ui.RGBA(0, 0, 0, 0.64), At: 0.56},
					{Color: bgObsidian, At: 1},
				},
			})
		// Left editorial reading scrim
		ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).
			LinearGradient(ui.LinearGradient{
				Angle: 90,
				Stops: []ui.GradientStop{
					{Color: ui.RGBA(0, 0, 0, 0.90), At: 0},
					{Color: ui.RGBA(0, 0, 0, 0.48), At: 0.54},
					{Color: ui.RGBA(0, 0, 0, 0.10), At: 1},
				},
			})

		// Foreground hero content (positioned above backdrop & scrims)
		ui.Row(c).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			Padding(36, edgeGutter, 36, edgeGutter).
			Gap(32).
			AlignItems(ui.End).
			Children(func() {
				ui.Box(c).Size(188, 282).Background(bgSurface).Border(1, borderStrong).Radius(cardRadius).Clip().Shrink(0).Children(func() {
					if u := api.PosterURL(p.posterPath, "w342"); u != "" {
						netimage.Image(c, u, netimage.Options{
							Placeholder: bgSurface,
							Fit:         ui.Cover,
							MaxSide:     380,
						}).Fill()
					}
					if p.watchedRatio > 0 {
						ui.Box(c).Absolute().Bottom(0).Left(0).Right(0).Height(3).Children(func() {
							watchedHairlineBar(c, 188, 3, p.watchedRatio, p.watchedRatio >= 0.95)
						})
					}
				})

				ui.Column(c).Grow(1).Gap(12).MaxWidth(760).Children(func() {
					ui.Text(c, p.title).FontSize(40).FontWeight(700).LineHeight(1.05).LetterSpacing(-0.7).TextColor(inkPrimary)

					ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
						if p.year != "" {
							ui.Text(c, p.year).FontSize(13).FontWeight(600).TextColor(inkPrimary).FontFeatures("tnum")
						}
						if p.runtime != "" {
							ui.Text(c, p.runtime).FontSize(13).TextColor(inkSecondary).FontFeatures("tnum")
						}
						if p.rating > 0 {
							ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
								ui.Icon(c, iconStarSVG).FontSize(11).TextColor(accentGold)
								ui.Textf(c, "%.1f", p.rating).FontSize(13).FontWeight(700).TextColor(inkPrimary).FontFeatures("tnum")
							})
						}
						for _, g := range p.genres {
							tagBadge(c, g.Name, ui.RGBA(20, 20, 20, 0.8), inkSecondary, borderHairline)
						}
					})

					if p.director != nil {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "Directed by").FontSize(12.5).TextColor(inkMuted)
							dirBtn := ui.ButtonBase(c.Key("dir-link")).Cursor(ui.CursorPointer)
							targetCol := inkPrimary
							if dirBtn.Hovered() {
								targetCol = accentGold
								dirBtn.Underline()
							}
							dirBtn.Children(func() {
								ui.Text(c, p.director.Name).FontSize(12.5).FontWeight(700).TextColor(targetCol)
							})
							if dirBtn.Clicked() {
								a.openDirector(p.director.ID)
							}
						})
					}

					if p.tagline != "" {
						ui.Text(c, p.tagline).FontSize(13).Italic().TextColor(ui.RGBA(245, 245, 245, 0.62)).MaxLines(1).Ellipsis("…")
					}

					if p.overview != "" {
						ui.Text(c, p.overview).FontSize(13.5).LineHeight(1.55).TextColor(inkSecondary).MaxLines(4)
					}

					if p.onPlay != nil {
						lbl := p.playLabel
						if lbl == "" {
							lbl = "Play"
						}
						ui.Column(c).Gap(10).MarginTop(6).AlignItems(ui.Start).Children(func() {
							ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
								if playPrimaryBtn(c, "detail-play", lbl) {
									p.onPlay()
								}
								if p.onDownload != nil {
									a.downloadHeroButton(c, p.download, p.onDownload)
								}
							})
							if p.watchedRatio > 0 && p.watchedTotal > 0 {
								completed := p.watchedRatio >= 0.95
								meta := fmt.Sprintf("%s / %s", formatDurationClock(p.watchedPos), formatDurationClock(p.watchedTotal))
								metaCol := ui.RGBA(245, 245, 245, 0.58)
								if completed {
									meta = "WATCHED"
									metaCol = accentGreen
								}
								ui.Row(c.Key("detail-watched-bar")).Gap(12).AlignItems(ui.Center).Children(func() {
									watchedHairlineBar(c, 220, 2, p.watchedRatio, completed)
									ui.Text(c, meta).
										FontSize(10.5).
										FontWeight(600).
										LetterSpacing(0.8).
										TextColor(metaCol).
										FontFeatures("tnum").
										SingleLine()
								})
							}
						})
					}
				})
			})
	})
}

func (a *App) viewCastStrip(c *ui.Context, cast []api.CastMember) {
	limit := min(len(cast), 18)
	if limit == 0 {
		return
	}
	ui.Column(c).FillWidth().Gap(12).PaddingTop(14).BorderWidth(1, 0, 0, 0).BorderColor(borderHairline).Children(func() {
		eyebrowText(c, "Cast", false)
		ui.Row(c).FillWidth().Wrap().GapX(10).GapY(8).AlignItems(ui.Center).Children(func() {
			for i, cm := range cast[:limit] {
				member := cm
				btn := ui.ButtonBase(c.Key(fmt.Sprintf("cast-%d", member.ID))).
					Padding(2, 0).
					Cursor(ui.CursorPointer)
				targetCol := ui.RGBA(245, 245, 245, 0.86)
				if btn.Hovered() {
					targetCol = accentGold
					btn.Underline()
				}
				btn.Children(func() {
					ui.Text(c, member.Name).
						FontSize(13.5).
						FontWeight(500).
						LetterSpacing(0.15).
						TextColor(targetCol).
						SingleLine()
				})
				if btn.Clicked() {
					a.openPerson(member.ID)
				}
				if i < limit-1 {
					ui.Text(c, "·").FontSize(13).TextColor(ui.RGBA(245, 245, 245, 0.24)).SingleLine()
				}
			}
		})
	})
}

func (a *App) firstUnwatchedEpisode(tvID, season int, episodes []api.Episode) int {
	if len(episodes) == 0 {
		return 1
	}
	for _, ep := range episodes {
		if !a.isEpisodeWatched(tvID, season, ep.EpisodeNumber) {
			return ep.EpisodeNumber
		}
	}
	return episodes[0].EpisodeNumber
}

func orderedSeasons(seasons []api.SeasonSummary) []api.SeasonSummary {
	var regular, specials []api.SeasonSummary
	for _, s := range seasons {
		if s.SeasonNumber == 0 {
			specials = append(specials, s)
		} else {
			regular = append(regular, s)
		}
	}
	return append(regular, specials...)
}

func yearOf(date string) string {
	if len(date) >= 4 {
		return date[:4]
	}
	return ""
}
