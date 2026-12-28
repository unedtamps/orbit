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

func isItemSeeding(item streamer.CacheMeta, st streamer.SeedItemStatus, sum streamer.SeedSummary) bool {
	return st.State == "seeding" ||
		st.State == "paused_leech" ||
		st.State == "queued" ||
		item.SeedForced ||
		(sum.Enabled && item.Complete() && !item.SeedPaused && st.State != "ratio_reached")
}

func isSeedActionActive(st streamer.SeedItemStatus) bool {
	return st.State == "seeding" || st.State == "paused_leech" || st.State == "queued"
}

func formatSeedSummary(seedSum streamer.SeedSummary) (string, ui.Color, bool) {
	if seedSum.ActiveCount == 0 && !seedSum.PausedForLeech && seedSum.TotalUploaded == 0 {
		return "", inkMuted, false
	}
	if seedSum.PausedForLeech {
		return "Seeding paused", inkMuted, true
	}
	if seedSum.ActiveCount > 0 {
		if seedSum.UploadRate > 0 {
			return fmt.Sprintf("↑ %s · %d seeding", formatRate(seedSum.UploadRate), seedSum.ActiveCount), accentGold, true
		}
		return fmt.Sprintf("%d seeding", seedSum.ActiveCount), inkSecondary, true
	}
	return fmt.Sprintf("↑ %s", formatBytes(seedSum.TotalUploaded)), inkMuted, true
}

func filterLibraryItems(items []streamer.CacheMeta, filter string) []streamer.CacheMeta {
	return filterLibraryItemsWithStatus(items, filter, nil)
}

func isActiveDownloadState(state string) bool {
	return state == "metadata" || state == "downloading" || state == "queued"
}

func isLiveDownloadState(state string) bool {
	return isActiveDownloadState(state) || state == "failed"
}

func formatDownloadStatus(dl streamer.DownloadStatus) string {
	switch dl.State {
	case "metadata":
		return "Starting…"
	case "queued":
		return "Queued"
	case "failed":
		return "Failed"
	case "downloading":
		pct := dl.Percent
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		if dl.DownloadRate > 0 {
			return fmt.Sprintf("%.0f%% · %s", pct, formatRate(dl.DownloadRate))
		}
		return fmt.Sprintf("%.0f%%", pct)
	default:
		return ""
	}
}

func cacheMetaFromDownload(dl streamer.DownloadStatus) streamer.CacheMeta {
	return streamer.CacheMeta{
		InfoHash:       dl.InfoHash,
		Title:          dl.Title,
		Kind:           dl.Kind,
		MediaID:        dl.MediaID,
		PosterPath:     dl.PosterPath,
		Quality:        dl.Quality,
		FileLength:     dl.FileLength,
		BytesCompleted: dl.DownloadedBytes,
		Pinned:         true,
	}
}

func mergeActiveDownloads(items []streamer.CacheMeta, active []streamer.DownloadStatus) []streamer.CacheMeta {
	if len(active) == 0 {
		return items
	}
	seen := make(map[string]bool, len(items)+len(active))
	for _, it := range items {
		seen[it.InfoHash] = true
	}
	merged := make([]streamer.CacheMeta, 0, len(items)+len(active))
	for _, dl := range active {
		if !isLiveDownloadState(dl.State) || seen[dl.InfoHash] {
			continue
		}
		seen[dl.InfoHash] = true
		merged = append(merged, cacheMetaFromDownload(dl))
	}
	return append(merged, items...)
}

func filterLibraryItemsWithStatus(items []streamer.CacheMeta, filter string, isSeeding func(string) bool) []streamer.CacheMeta {
	switch filter {
	case "saved", "downloaded":
		var out []streamer.CacheMeta
		for _, it := range items {
			if it.Pinned {
				out = append(out, it)
			}
		}
		return out
	case "cached":
		var out []streamer.CacheMeta
		for _, it := range items {
			if !it.Pinned {
				out = append(out, it)
			}
		}
		return out
	case "seeding":
		var out []streamer.CacheMeta
		for _, it := range items {
			if isSeeding != nil && isSeeding(it.InfoHash) {
				out = append(out, it)
			}
		}
		return out
	default:
		return items
	}
}

func (a *App) viewLibrary(c *ui.Context) {
	var sum streamer.CacheSummary
	var seedSum streamer.SeedSummary
	var allItems []streamer.CacheMeta
	var activeDownloads []streamer.DownloadStatus
	var statusByHash map[string]streamer.SeedItemStatus
	var itemByHash map[string]streamer.CacheMeta
	if a.engine != nil {
		sum = a.engine.CacheSummary()
		allItems = a.engine.ListCache()
		seedSum = a.engine.SeedSummary()
		activeDownloads = a.engine.ActiveDownloads()
		statusByHash = make(map[string]streamer.SeedItemStatus, len(allItems))
		itemByHash = make(map[string]streamer.CacheMeta, len(allItems))
		for _, it := range allItems {
			itemByHash[it.InfoHash] = it
			statusByHash[it.InfoHash] = a.engine.SeedStatus(it.InfoHash)
		}
	}
	for _, dl := range activeDownloads {
		if isActiveDownloadState(dl.State) {
			c.After(1 * time.Second)
			break
		}
	}
	downloadByHash := make(map[string]streamer.DownloadStatus, len(activeDownloads))
	for _, dl := range activeDownloads {
		if isLiveDownloadState(dl.State) {
			downloadByHash[dl.InfoHash] = dl
		}
	}

	filter := a.libraryFilter
	if filter == "" {
		filter = "all"
	}
	items := filterLibraryItemsWithStatus(allItems, filter, func(hash string) bool {
		if itemByHash == nil {
			return false
		}
		it, ok := itemByHash[hash]
		if !ok {
			return false
		}
		return isItemSeeding(it, statusByHash[hash], seedSum)
	})
	if filter == "downloaded" {
		items = mergeActiveDownloads(items, activeDownloads)
	}

	ui.Scroll(c).Fill().TrackScroll(&a.libraryScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(36, edgeGutter, 56, edgeGutter).Gap(24).Children(func() {
			// Header row
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(14).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
				Children(func() {
					ui.Text(c, "Library").
						FontSize(30).
						FontWeight(700).
						LetterSpacing(-0.5).
						TextColor(inkPrimary)

					ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
						if a.engine != nil {
							if txt, col, ok := formatSeedSummary(seedSum); ok {
								ui.Text(c, txt).
									FontSize(12).
									FontWeight(600).
									TextColor(col).
									FontFeatures("tnum")
							}
						}
						if sum.Enabled {
							ui.Text(c, fmt.Sprintf("%s / %s", formatBytes(sum.UsedBytes), formatBytes(sum.CapBytes))).
								FontSize(12).
								FontWeight(600).
								TextColor(inkSecondary).
								FontFeatures("tnum")
						} else {
							ui.Text(c, "RAM only").
								FontSize(12).
								TextColor(inkMuted)
						}
						if a.engine != nil && (len(allItems) > 0 || sum.UsedBytes > 0) {
							if compactGhostBtn(c, "lib-clear", "Clear Cache", false) {
								eng := a.engine
								go func() {
									_ = eng.ClearCache()
									a.update(func() {})
								}()
							}
						}
					})
				})

			// Filter tabs
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if compactGhostBtn(c, "lib-filter-all", "All", filter == "all") {
					a.libraryFilter = "all"
				}
				if compactGhostBtn(c, "lib-filter-downloaded", "Downloaded", filter == "downloaded") {
					a.libraryFilter = "downloaded"
				}
				if compactGhostBtn(c, "lib-filter-saved", "Saved", filter == "saved") {
					a.libraryFilter = "saved"
				}
				if compactGhostBtn(c, "lib-filter-cached", "Cached", filter == "cached") {
					a.libraryFilter = "cached"
				}
				if compactGhostBtn(c, "lib-filter-seeding", "Seeding", filter == "seeding") {
					a.libraryFilter = "seeding"
				}
			})

			// Empty / disabled states
			if !sum.Enabled && len(allItems) == 0 && filter != "downloaded" {
				ui.Column(c).FillWidth().Center().Gap(14).Padding(64, 24).Children(func() {
					ui.Text(c, "Disk cache is off.").FontSize(15).TextColor(inkMuted)
					if editorialBtn(c, "lib-settings", "Settings", false) {
						a.openSettings()
					}
				})
				return
			}
			if len(items) == 0 {
				msg := "No cached titles yet."
				if filter == "downloaded" {
					msg = "No downloads yet."
				} else if filter == "seeding" {
					msg = "No seeding titles."
				} else if len(allItems) > 0 {
					if filter == "saved" {
						msg = "No saved titles."
					} else if filter == "cached" {
						msg = "No cached titles."
					}
				}
				ui.Column(c).FillWidth().Center().Padding(64, 24).Children(func() {
					ui.Text(c, msg).FontSize(15).TextColor(inkMuted)
				})
				return
			}

			// Cached item rows
			ui.Column(c).FillWidth().Gap(10).Children(func() {
				for _, entry := range items {
					dl, hasLive := downloadByHash[entry.InfoHash]
					if filter == "downloaded" && hasLive {
						a.viewDownloadRow(c, entry, dl)
						continue
					}
					if hasLive && !isActiveDownloadState(dl.State) {
						dl = streamer.DownloadStatus{}
						hasLive = false
					}
					a.viewLibraryRow(c, entry, statusByHash[entry.InfoHash], dl, hasLive)
				}
			})
		})
	})

	a.viewLibraryDeleteModal(c)
}

func (a *App) openDeleteConfirm(hash, title string, sizeBytes int64) {
	a.deleteConfirmOpen = true
	a.deleteConfirmHash = hash
	a.deleteConfirmTitle = title
	a.deleteConfirmSize = sizeBytes
}

func (a *App) viewLibraryDeleteModal(c *ui.Context) {
	if !a.deleteConfirmOpen || a.deleteConfirmHash == "" {
		return
	}
	hash := a.deleteConfirmHash
	title := a.deleteConfirmTitle
	if title == "" {
		title = hash
	}
	sub := "Removed permanently from disk."
	if a.deleteConfirmSize > 0 {
		sub = fmt.Sprintf("%s will be removed from disk.", formatBytes(a.deleteConfirmSize))
	}

	ui.DialogBase(c, &a.deleteConfirmOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.78)).Padding(20)
		panel.
			Width(360).
			Padding(18).
			Gap(14).
			Background(bgSurface).
			Border(1, borderStrong).
			Radius(cardRadius).
			Transition(animModalEnter)

		ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).
			PaddingBottom(10).
			BorderWidth(0, 0, 1, 0).
			BorderColor(borderHairline).
			Children(func() {
				ui.Text(c, "Delete file?").FontSize(15).FontWeight(700).TextColor(inkPrimary)
				closeBtn := ui.ButtonBase(c.Key("lib-del-modal-close")).
					Size(24, 24).
					Border(1, borderHairline).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Close delete warning")
				if closeBtn.Hovered() {
					closeBtn.Background(bgSurfaceHover).BorderColor(borderStrong)
				}
				closeBtn.Children(func() {
					ui.Icon(c, iconCloseSVG).FontSize(11).TextColor(inkSecondary)
				})
				if closeBtn.Clicked() {
					a.deleteConfirmOpen = false
				}
			})

		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.Text(c, title).
				FontSize(13.5).
				FontWeight(600).
				TextColor(inkPrimary).
				MaxLines(2).
				Ellipsis("…")
			ui.Text(c, sub).
				FontSize(12).
				TextColor(inkMuted).
				FontFeatures("tnum")
		})

		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).MarginTop(2).Children(func() {
			if editorialBtn(c, "lib-del-cancel", "Cancel", false) {
				a.deleteConfirmOpen = false
			}

			delBtn := ui.ButtonBase(c.Key("lib-del-confirm")).
				Padding(9, 18).
				Radius(cardRadius).
				Cursor(ui.CursorPointer).
				Shrink(0)
			delBg := accentRed
			if delBtn.Pressed() {
				delBg = ui.RGB(196, 72, 72)
			} else if delBtn.Hovered() {
				delBg = ui.RGB(236, 108, 108)
			}
			delBtn.Background(delBg).Border(1, delBg).Children(func() {
				ui.Text(c, "DELETE").
					FontSize(11).
					FontWeight(700).
					LetterSpacing(1.5).
					TextColor(ui.RGB(255, 255, 255)).
					SingleLine()
			})
			if delBtn.Clicked() {
				a.deleteConfirmOpen = false
				a.deleteConfirmHash = ""
				if a.engine != nil {
					eng := a.engine
					go func() {
						_ = eng.DeleteCacheItem(hash)
						a.update(func() {})
					}()
				}
			}
		})
	})
}

func (a *App) viewLibraryRow(c *ui.Context, item streamer.CacheMeta, st streamer.SeedItemStatus, liveDL streamer.DownloadStatus, hasLive bool) {
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = strings.TrimSpace(item.FileName)
	}
	if title == "" {
		title = item.InfoHash
	}

	sizeBytes := item.DiskBytes
	if sizeBytes <= 0 {
		sizeBytes = item.BytesCompleted
	}
	pct := item.Percent()
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	complete := item.Complete()
	if hasLive {
		pct = liveDL.Percent
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
	}

	row := ui.Row(c.Key("lib-"+item.InfoHash)).
		FillWidth().
		Padding(12, 16).
		Gap(16).
		AlignItems(ui.Center).
		Radius(cardRadius)
	rowBg := bgSurface
	rowBorder := borderHairline
	posterScale := float32(1.0)
	if row.Hovered() {
		rowBg = bgSurfaceHover
		rowBorder = borderStrong
		posterScale = 1.04
	}

	row.Background(rowBg).Border(1, rowBorder).Children(func() {
		// Poster thumbnail (54x80)
		ui.Box(c).Size(54, 80).Background(bgTrueBlack).Border(1, borderHairline).Radius(cardRadius).Clip().Shrink(0).Children(func() {
			if u := api.PosterURL(item.PosterPath, "w185"); u != "" {
				netimage.Image(c, u, netimage.Options{
					Placeholder: bgTrueBlack,
					Fit:         ui.Cover,
					MaxSide:     160,
					NoFade:      true,
				}).Fill().TransformOrigin(0.5, 0.5).AnimatePose(ui.Pose{Scale: posterScale}, animHover)
			}
		})

		// Title + metadata + optional thin progress bar
		ui.Column(c).Grow(1).Gap(6).Children(func() {
			ui.Text(c, title).
				FontSize(15).
				FontWeight(600).
				TextColor(inkPrimary).
				SingleLine().
				Ellipsis("…")

			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				if item.Quality != "" {
					tagBadge(c, formatQualityLabel(item.Quality), ui.RGBA(20, 20, 20, 0.9), inkSecondary, borderHairline)
				}
				if item.Pinned {
					ui.Text(c, "Saved").FontSize(11.5).FontWeight(700).TextColor(accentGold)
				} else {
					ui.Text(c, "Cached").FontSize(11.5).TextColor(inkMuted)
				}
				if sizeBytes > 0 {
					ui.Text(c, formatBytes(sizeBytes)).FontSize(11.5).TextColor(inkSecondary).FontFeatures("tnum")
				}
				if hasLive {
					statusCol := accentGold
					if liveDL.State == "metadata" {
						statusCol = inkSecondary
					}
					ui.Text(c, formatDownloadStatus(liveDL)).FontSize(11.5).FontWeight(600).TextColor(statusCol).FontFeatures("tnum")
				} else if complete {
					ui.Text(c, "Ready").FontSize(11.5).FontWeight(600).TextColor(inkPrimary)
				} else {
					ui.Text(c, fmt.Sprintf("%.0f%%", pct)).FontSize(11.5).TextColor(inkMuted).FontFeatures("tnum")
				}
				switch st.State {
				case "seeding":
					label := "Seeding"
					if st.UploadRate > 0 {
						label = fmt.Sprintf("Seeding · ↑ %s", formatRate(st.UploadRate))
					}
					ui.Text(c, label).FontSize(11.5).FontWeight(600).TextColor(accentGold).FontFeatures("tnum")
				case "paused_leech":
					ui.Text(c, "Paused (leech)").FontSize(11.5).TextColor(inkMuted)
				case "queued":
					ui.Text(c, "Queued").FontSize(11.5).TextColor(inkMuted)
				case "ratio_reached":
					ui.Text(c, "Ratio reached").FontSize(11.5).TextColor(inkMuted)
				}
				if st.UploadedBytes > 0 || item.UploadedBytes > 0 {
					ratio := st.Ratio
					if ratio <= 0 {
						ratio = item.SeedRatio()
					}
					ui.Text(c, fmt.Sprintf("R %.2f", ratio)).FontSize(11.5).TextColor(inkSecondary).FontFeatures("tnum")
				}
			})

			if !complete || hasLive {
				filled := float32(pct)
				rest := float32(100.0 - pct)
				ui.Row(c).FillWidth().MaxWidth(320).Height(2).Background(ui.RGBA(255, 255, 255, 0.12)).Children(func() {
					if filled > 0 {
						ui.Box(c).Height(2).Grow(filled).Background(accentGold)
					}
					if rest > 0 {
						ui.Box(c).Height(2).Grow(rest)
					}
				})
			}
		})

		// Actions
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
			playLabel := "Play"
			if item.ResumeSeconds > 5 {
				playLabel = "Resume"
			}
			if playPrimaryBtn(c, "lib-play-"+item.InfoHash, playLabel) {
				a.playCachedItem(item)
			}

			if complete && a.engine != nil {
				seedActive := isSeedActionActive(st)
				seedLabel := "Seed"
				if seedActive {
					seedLabel = "Pause"
				}
				if compactGhostBtn(c, "lib-seed-"+item.InfoHash, seedLabel, seedActive) {
					eng := a.engine
					hash := item.InfoHash
					go func() {
						_, _ = eng.ToggleItemSeed(hash)
						a.update(func() {})
					}()
				}
			}

			keepLabel := "Keep"
			if item.Pinned {
				keepLabel = "Saved"
			}
			if hasLive {
				if compactGhostBtn(c, "lib-cancel-"+item.InfoHash, "Cancel", false) && a.engine != nil {
					eng := a.engine
					hash := item.InfoHash
					go func() {
						_ = eng.CancelDownload(hash)
						a.update(func() {})
					}()
				}
			} else if !complete && item.Pinned && strings.TrimSpace(item.MagnetURI) != "" && a.engine != nil {
				dlBtn := ui.ButtonBase(c.Key("lib-resume-dl-"+item.InfoHash)).
					Padding(5, 10).
					Gap(5).
					Radius(cardRadius).
					AlignItems(ui.Center).
					Cursor(ui.CursorPointer).
					Shrink(0).
					Label("Resume download")
				dlBg := ui.Transparent
				dlBorder := accentGold.Alpha(0.55)
				dlFg := accentGold
				if dlBtn.Hovered() {
					dlBg = accentGold.Alpha(0.14)
					dlBorder = accentGold
				}
				dlBtn.
					Background(dlBg).
					Border(1, dlBorder).
					Children(func() {
						ui.Icon(c, iconDownloadSVG).FontSize(10.5).TextColor(dlFg)
						ui.Text(c, "RESUME").
							FontSize(10).
							FontWeight(700).
							LetterSpacing(1.4).
							TextColor(dlFg).
							SingleLine()
					})
				if dlBtn.Clicked() {
					eng := a.engine
					magnet := item.MagnetURI
					meta := item
					go func() {
						_, _ = eng.StartDownload(magnet, meta)
						a.update(func() {})
					}()
				}
			}

			if compactGhostBtn(c, "lib-pin-"+item.InfoHash, keepLabel, item.Pinned) && a.engine != nil {
				eng := a.engine
				hash := item.InfoHash
				pinned := !item.Pinned
				go func() {
					_ = eng.SetPinned(hash, pinned)
					a.update(func() {})
				}()
			}

			if compactGhostBtn(c, "lib-del-"+item.InfoHash, "Delete", false) && a.engine != nil {
				a.openDeleteConfirm(item.InfoHash, title, sizeBytes)
			}
		})
	})
}

func (a *App) viewDownloadRow(c *ui.Context, item streamer.CacheMeta, dl streamer.DownloadStatus) {
	hash := dl.InfoHash
	if hash == "" {
		hash = item.InfoHash
	}
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = strings.TrimSpace(dl.Title)
	}
	if title == "" {
		title = strings.TrimSpace(item.FileName)
	}
	if title == "" {
		title = hash
	}
	posterPath := item.PosterPath
	if posterPath == "" {
		posterPath = dl.PosterPath
	}
	quality := item.Quality
	if quality == "" {
		quality = dl.Quality
	}
	pct := dl.Percent
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	failed := dl.State == "failed"

	row := ui.Row(c.Key("lib-dl-"+hash)).
		FillWidth().
		Padding(12, 16).
		Gap(16).
		AlignItems(ui.Center).
		Radius(cardRadius)
	rowBg := bgSurface
	rowBorder := borderHairline
	posterScale := float32(1.0)
	if row.Hovered() {
		rowBg = bgSurfaceHover
		rowBorder = borderStrong
		posterScale = 1.04
	}

	row.Background(rowBg).Border(1, rowBorder).Children(func() {
		// Poster thumbnail (54x80)
		ui.Box(c).Size(54, 80).Background(bgTrueBlack).Border(1, borderHairline).Radius(cardRadius).Clip().Shrink(0).Children(func() {
			if u := api.PosterURL(posterPath, "w185"); u != "" {
				netimage.Image(c, u, netimage.Options{
					Placeholder: bgTrueBlack,
					Fit:         ui.Cover,
					MaxSide:     160,
					NoFade:      true,
				}).Fill().TransformOrigin(0.5, 0.5).AnimatePose(ui.Pose{Scale: posterScale}, animHover)
			}
		})

		// Title + quality + crisp status + thin progress bar
		ui.Column(c).Grow(1).Gap(6).Children(func() {
			ui.Text(c, title).
				FontSize(15).
				FontWeight(600).
				TextColor(inkPrimary).
				SingleLine().
				Ellipsis("…")

			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				if quality != "" {
					tagBadge(c, formatQualityLabel(quality), ui.RGBA(20, 20, 20, 0.9), inkSecondary, borderHairline)
				}
				statusCol := accentGold
				if failed {
					statusCol = accentRed
				} else if dl.State == "metadata" {
					statusCol = inkSecondary
				}
				ui.Text(c, formatDownloadStatus(dl)).
					FontSize(11.5).
					FontWeight(600).
					TextColor(statusCol).
					FontFeatures("tnum")
			})

			ui.Row(c).FillWidth().MaxWidth(320).Height(2).Background(ui.RGBA(255, 255, 255, 0.12)).Children(func() {
				if pct > 0 {
					ui.Box(c).Height(2).Grow(float32(pct)).Background(accentGold)
				}
				if pct < 100 {
					ui.Box(c).Height(2).Grow(float32(100 - pct))
				}
			})
		})

		// Actions
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
			if failed {
				if compactGhostBtn(c, "lib-del-"+hash, "Delete", false) && a.engine != nil {
					sizeBytes := item.DiskBytes
					if sizeBytes <= 0 {
						sizeBytes = dl.DownloadedBytes
					}
					a.openDeleteConfirm(hash, title, sizeBytes)
				}
			} else if isActiveDownloadState(dl.State) {
				if compactGhostBtn(c, "lib-cancel-"+hash, "Cancel", false) && a.engine != nil {
					eng := a.engine
					go func() {
						_ = eng.CancelDownload(hash)
						a.update(func() {})
					}()
				}
			}
		})
	})
}
