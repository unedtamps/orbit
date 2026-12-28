package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/unedtamps/orbit-desktop/internal/api"
)

// heroGoldPlayBtn renders the warm amber-gold primary spotlight CTA.
func heroGoldPlayBtn(c *ui.Context, key, label string) bool {
	b := ui.ButtonBase(c.Key(key)).
		Padding(11, 24).
		Gap(8).
		Radius(cardRadius).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Shrink(0)
	bg := accentGold
	if b.Pressed() {
		bg = ui.RGB(196, 146, 32)
	} else if b.Hovered() {
		bg = ui.RGB(228, 178, 59)
	}
	b.Background(bg).Border(1, bg).Children(func() {
		ui.Icon(c, iconPlaySVG).FontSize(11.5).TextColor(ctaInk)
		ui.Text(c, strings.ToUpper(label)).
			FontSize(11).
			FontWeight(700).
			LetterSpacing(1.6).
			TextColor(ctaInk).
			SingleLine()
	})
	return b.Clicked()
}

// viewHeroBanner renders the full-bleed Criterion Channel-style spotlight hero:
// unobstructed widescreen film frame, slow Ken Burns drift, scroll-linked
// dissolve into obsidian, minimal editorial copy, and centered dot indicators.
func (a *App) viewHeroBanner(c *ui.Context, items []api.SpotlightItem) {
	if len(items) == 0 {
		return
	}
	if a.heroIdx >= len(items) || a.heroIdx < 0 {
		a.heroIdx = 0
	}
	maxSwitch := min(len(items), 6)
	if a.heroLastSwitch.IsZero() {
		a.heroLastSwitch = time.Now()
	}

	_, winH := c.Size()
	heroH := max(float32(500), min(winH*0.76, float32(720)))

	hero := ui.Box(c.Key("criterion-hero")).
		FillWidth().
		Height(heroH).
		Background(bgObsidian).
		Clip()
	inView := hero.InView()
	paused := hero.Hovered()

	elapsed := time.Since(a.heroLastSwitch)
	if !paused && maxSwitch > 1 && elapsed >= heroAutoAdvanceInterval {
		a.heroIdx = (a.heroIdx + 1) % maxSwitch
		a.heroLastSwitch = time.Now()
		elapsed = 0
	}
	if inView && !paused && maxSwitch > 1 {
		remaining := heroAutoAdvanceInterval - elapsed
		if remaining < 50*time.Millisecond {
			remaining = 50 * time.Millisecond
		}
		c.After(remaining)
	}

	// One paint-only enter per slide: backdrop fades in, copy fades/lifts in,
	// and the still drifts on a slow Ken Burns zoom without rebuilding the view.
	slideInit := ui.Local(hero, "slide-init", func() int { return -1 })
	prevSlide := *slideInit
	slideStart := prevSlide != a.heroIdx
	if slideStart {
		*slideInit = a.heroIdx
		c.Invalidate()
	}
	backdropPose := ui.Pose{Fade: 0}
	zoomPose := ui.Pose{Scale: 1.045}
	copyPose := ui.Pose{}
	if slideStart {
		zoomPose = ui.Pose{Scale: 1.0}
		if prevSlide >= 0 {
			backdropPose = ui.Pose{Fade: 1}
			copyPose = ui.Pose{Y: 8, Fade: 1}
		}
	}

	active := items[a.heroIdx]
	heroSoft := ui.RGBA(245, 245, 245, 0.78)

	hero.Children(func() {
		// Full-bleed 100% width unobstructed film backdrop with slow Ken Burns drift
		imgBox := ui.Box(c.Key(fmt.Sprintf("hero-img-%d", a.heroIdx))).
			Fill().
			AnimatePose(backdropPose, animHeroBackdrop)
		if u := api.BackdropURL(active.BackdropPath, "w1280"); u != "" {
			imgBox.Children(func() {
				netimage.Image(c, u, netimage.Options{
					Placeholder: bgObsidian,
					Fit:         ui.Cover,
					MaxSide:     1280,
					NoFade:      true,
				}).Fill().
					TransformOrigin(0.5, 0.5).
					AnimatePose(zoomPose, ui.Animation{Duration: heroAutoAdvanceInterval, Ease: ui.EaseOut})
			})
		}

		// Gentle left reading gradient; the right 55%+ stays fully unobstructed
		ui.Box(c).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			PassThrough().
			LinearGradient(ui.LinearGradient{
				Angle: 90,
				Stops: []ui.GradientStop{
					{Color: ui.RGBA(10, 10, 10, 0.80), At: 0.0},
					{Color: ui.RGBA(10, 10, 10, 0.38), At: 0.32},
					{Color: ui.RGBA(10, 10, 10, 0.0), At: 0.58},
				},
			})

		// Silky bottom fade into obsidian #0a0a0a
		ui.Box(c).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			PassThrough().
			LinearGradient(ui.LinearGradient{
				Angle: 180,
				Stops: []ui.GradientStop{
					{Color: ui.RGBA(10, 10, 10, 0.18), At: 0.0},
					{Color: ui.RGBA(10, 10, 10, 0.0), At: 0.18},
					{Color: ui.RGBA(10, 10, 10, 0.0), At: 0.58},
					{Color: ui.RGBA(10, 10, 10, 0.58), At: 0.82},
					{Color: bgObsidian, At: 1.0},
				},
			})

		// Minimal editorial copy, bottom-left
		ui.Column(c).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			Padding(0, edgeGutter, 76, edgeGutter).
			Justify(ui.End).
			AlignItems(ui.Start).
			Children(func() {
				ui.Column(c.Key(fmt.Sprintf("hero-copy-%d", a.heroIdx))).
					MaxWidth(560).
					Gap(10).
					AnimatePose(copyPose, animHeroCopy).
					Children(func() {
						ui.Text(c, active.Title).
							FontSize(46).
							FontWeight(700).
							LineHeight(1.04).
							LetterSpacing(-0.8).
							TextColor(inkPrimary).
							MaxLines(2)

						// Quiet single-line year / rating meta
						if len(active.ReleaseDate) >= 4 || active.VoteAverage > 0 {
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								hasYear := len(active.ReleaseDate) >= 4
								if hasYear {
									ui.Text(c, active.ReleaseDate[:4]).
										FontSize(12).
										TextColor(heroSoft).
										FontFeatures("tnum").
										SingleLine()
								}
								if active.VoteAverage > 0 {
									if hasYear {
										ui.Text(c, "·").
											FontSize(12).
											TextColor(heroSoft).
											SingleLine()
									}
									ui.Textf(c, "★ %.1f", active.VoteAverage).
										FontSize(12).
										TextColor(heroSoft).
										FontFeatures("tnum").
										SingleLine()
								}
							})
						}

						if active.Overview != "" {
							ui.Text(c, active.Overview).
								FontSize(13.5).
								LineHeight(1.5).
								TextColor(heroSoft).
								MaxLines(2)
						}

						ui.Row(c).Gap(10).MarginTop(8).AlignItems(ui.Center).Children(func() {
							if active.MediaType != "tv" {
								if heroGoldPlayBtn(c, "hero-play", "Play") {
									a.playMovie(active.ID, active.Title, nil)
								}
								if editorialBtn(c, "hero-details", "Details", false) {
									a.openMovie(active.ID)
								}
							} else {
								if heroGoldPlayBtn(c, "hero-series", "Episodes") {
									a.openTV(active.ID)
								}
							}
						})
					})
			})

		// Centered minimal dot carousel indicators along the bottom edge
		ui.Row(c).
			Absolute().Bottom(24).Left(0).Right(0).
			Justify(ui.Center).
			AlignItems(ui.Center).
			Gap(4).
			Children(func() {
				for i := 0; i < maxSwitch; i++ {
					idx := i
					activeDot := idx == a.heroIdx
					w := float32(6)
					if activeDot && maxSwitch > 1 {
						w = 22
					}
					btn := ui.ButtonBase(c.Key(fmt.Sprintf("hero-sw-%d", idx))).
						Padding(8, 3).
						Justify(ui.Center).
						AlignItems(ui.Center).
						Cursor(ui.CursorPointer).
						Shrink(0).
						Label(fmt.Sprintf("Slide %d", idx+1))
					targetBg := ui.RGBA(245, 245, 245, 0.36)
					if activeDot {
						targetBg = ui.RGBA(245, 245, 245, 0.28)
					}
					if btn.Hovered() {
						if activeDot {
							targetBg = ui.RGBA(245, 245, 245, 0.44)
						} else {
							targetBg = ui.RGBA(245, 245, 245, 0.78)
						}
					}
					btn.Children(func() {
						dot := ui.Row(c).
							Size(w, 6).
							Radius(3).
							Clip().
							Justify(ui.Start).
							AlignItems(ui.Center).
							Background(targetBg)
						if activeDot {
							dot.Draw(func(p *ui.Painter, r ui.Rect) {
								if maxSwitch <= 1 || paused || !inView {
									return
								}
								p.AnimationFrameRate(20)
								prog := float32(p.Now().Sub(a.heroLastSwitch)) / float32(heroAutoAdvanceInterval)
								prog = min(float32(1), max(float32(0), prog))
								fillW := r.W * prog
								if fillW <= 0 {
									return
								}
								rad := min(float32(3), fillW/2)
								p.Fill(ui.Rect{X: r.X, Y: r.Y, W: fillW, H: r.H}, inkPrimary, rad)
							})
						}
					})
					if btn.Clicked() {
						a.heroIdx = idx
						a.heroLastSwitch = time.Now()
					}
				}
			})

		// Scroll-linked obsidian dissolve veil, painted without rebuilding the view.
		ui.Box(c.Key("hero-scroll-veil")).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			PassThrough().
			Draw(func(p *ui.Painter, r ui.Rect) {
				scrollY := max(float32(0), a.homeScroll.Y)
				frac := min(float32(1), scrollY/(heroH*0.78))
				if frac > 0.005 {
					p.Fill(r, bgObsidian.Alpha(frac*0.94), 0)
				}
			})
	})
}
