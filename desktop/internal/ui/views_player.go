package ui

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/egoist/mygo/ui/video"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/diag"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

const (
	perSourceConnectTimeout     = 18 * time.Second
	slowStreamWarnDelay         = 10 * time.Second
	slowStreamMinRateBytes      = 40 * 1024  // < 40 KB/s before first frame = zombie trickle
	slowStreamMinTotalBytes     = 512 * 1024 // < 512 KB total before first frame
	stallFreezeNudgeDelay       = 2 * time.Second
	stallBufferNudgeDelay       = 3 * time.Second
	stallNudgeCooldown          = 5 * time.Second
	stallMaxNudges              = 3
	stallMinContiguousBytes     = 4 << 20 // 4 MiB contiguous ahead of playhead
	stallRemuxContiguousBytes   = 8 << 20 // 8 MiB contiguous ahead before auto-remux fallback
	stallLoadingRemuxDelay      = 12 * time.Second
	stallLoadingContiguousBytes = 16 << 20 // 16 MiB contiguous from byte 0 while still !Ready
)

// playMovie starts streaming a movie using automatic 1080p-first, highest-seed
// selection and seamless failover across sources.
func (a *App) playMovie(id int, title string, preloaded []api.MagnetResult) {
	a.beginTitlePlayback("movie", id, 0, 0, title, "", preloaded)
}

func (a *App) playMovieWithPoster(id int, title, posterPath string, preloaded []api.MagnetResult) {
	a.beginTitlePlayback("movie", id, 0, 0, title, posterPath, preloaded)
}

// playEpisode starts streaming a TV episode using automatic 1080p-first,
// highest-seed selection and seamless failover across sources.
func (a *App) playEpisode(tvID, season, episode int, title string) {
	a.beginTitlePlayback("episode", tvID, season, episode, title, "", nil)
}

func (a *App) playEpisodeWithPoster(tvID, season, episode int, title, posterPath string) {
	a.beginTitlePlayback("episode", tvID, season, episode, title, posterPath, nil)
}

func (a *App) lookupPosterPath(kind string, id int) string {
	if kind == "episode" {
		if a.tv != nil && a.tv.ID == id && a.tv.PosterPath != "" {
			return a.tv.PosterPath
		}
	} else {
		if a.movie != nil && a.movie.ID == id && a.movie.PosterPath != "" {
			return a.movie.PosterPath
		}
	}
	if a.home != nil {
		for _, shelf := range a.home.Shelves {
			for _, it := range shelf.Items {
				if it.ID == id && it.PosterPath != "" {
					return it.PosterPath
				}
			}
		}
	}
	if a.searchResp != nil {
		for _, it := range a.searchResp.Results {
			if it.ID == id && it.PosterPath != "" {
				return it.PosterPath
			}
		}
	}
	return ""
}

func (a *App) beginTitlePlayback(kind string, id, season, episode int, title, posterPath string, preloaded []api.MagnetResult) {
	if posterPath == "" {
		posterPath = a.lookupPosterPath(kind, id)
	}
	if posterPath == "" && a.playerKind == kind && a.playerMediaID == id {
		posterPath = a.playerPosterPath
	}

	a.stopPlaybackKeepProgress()
	a.pushRoute(navEntry{kind: routePlayer})

	key := titleProgressKey(kind, id, season, episode)
	saved := a.titleProgress[key]

	a.playerKey = key
	a.playerKind = kind
	a.playerMediaID = id
	a.playerSeason = season
	a.playerEpisode = episode
	a.playerBatchMode = false
	if kind != "episode" {
		a.playerShowName = ""
		a.playerEpisodes = nil
		a.epMetaFetchedKey = ""
		a.showEpisodeSidebar = false
	} else if a.playerMediaID != id || a.playerSeason != season {
		a.playerEpisodes = nil
		a.epMetaFetchedKey = ""
	}
	a.playerTitle = title
	a.playerPosterPath = posterPath
	a.playerCachedItem = nil
	a.playerErr = ""
	a.playerNotice = ""
	a.playerStarting = true
	a.playerStartStatus = "Finding sources…"
	a.attemptIdx = 0
	a.attemptTotal = 0
	a.sources = nil
	a.activeQuality = ""
	a.prevQuality = ""
	a.activeCand = sourceCandidate{}
	a.resumePos = saved
	a.pendingSeek = saved
	a.remuxOffset = 0
	a.playerKnownDur = 0
	a.playerRemux = false
	a.remuxAttempted = false
	a.showQualityMenu = false
	a.showServerMenu = false
	a.showSpeedMenu = false
	a.showSubMenu = false
	a.showStreamStats = false
	a.subtitles = nil
	a.subTrack = nil
	a.subIdx = -1
	a.subStatus = ""
	a.customSubName = ""
	a.subOffset = 0

	a.loadSubtitles(kind, id, season, episode)

	gen := a.streamGen.Add(1)
	ctx, cancel := context.WithCancel(a.ctx)
	a.streamCancel = cancel

	go func() {
		mags := preloaded
		if len(mags) == 0 {
			if a.api == nil {
				a.failPlayback(gen, "Cannot play this title.")
				return
			}
			fctx, fcancel := context.WithTimeout(ctx, 50*time.Second)
			var err error
			if kind == "episode" {
				mags, err = a.api.GetEpisodeMagnets(fctx, id, season, episode, false)
			} else {
				mags, err = a.api.GetMovieMagnets(fctx, id, false)
			}
			fcancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				a.failPlayback(gen, "Cannot play this title.")
				return
			}
		}

		plan := BuildSourcePlan(mags)
		defaultQ := plan.DefaultQuality()
		if defaultQ == "" {
			a.failPlayback(gen, "Cannot play this title.")
			return
		}

		// If we already have cached data on disk for one of these sources,
		// prefer that working server first so Resume reuses cached pieces
		// immediately instead of retrying a dead Server 1.
		if cachedQ, cachedCand, ok := a.findCachedCandidate(plan, kind, id, season, episode); ok {
			plan.MarkWorking(cachedCand)
			defaultQ = cachedQ
		}

		a.update(func() {
			if a.streamGen.Load() != gen {
				return
			}
			a.sources = plan
			a.activeQuality = defaultQ
		})

		a.runFailoverQueue(gen, ctx, plan, defaultQ, true, saved, "")
	}()
}

// switchQuality immediately stops the old resolution's download (saving
// bandwidth), preserves the exact playback timestamp, starts the new
// resolution (highest seeds first / previously proven source first), and
// resumes seamlessly from where the user left off.
func (a *App) switchQuality(targetQuality string) {
	a.showQualityMenu = false
	a.showServerMenu = false
	if a.sources == nil || targetQuality == "" || targetQuality == a.activeQuality {
		return
	}

	pos := a.currentPlayPos()
	a.resumePos = pos
	if a.playerKey != "" && pos > 0 {
		a.titleProgress[a.playerKey] = pos
	}

	prevQ := a.activeQuality
	plan := a.sources

	// Immediately kill the old quality leech so zero bandwidth is wasted.
	gen := a.streamGen.Add(1)
	if a.streamCancel != nil {
		a.streamCancel()
		a.streamCancel = nil
	}
	if a.player != nil {
		a.player.Close()
		a.player = nil
	}
	if a.engine != nil {
		a.saveActiveResume(pos)
		a.engine.Stop()
	}

	a.streamActive = false
	a.playerURL = ""
	a.playerErr = ""
	a.playerRemux = false
	a.remuxAttempted = false
	a.remuxOffset = 0
	a.pendingSeek = pos
	a.prevQuality = prevQ
	a.activeQuality = targetQuality
	a.activeCand = sourceCandidate{}
	a.attemptIdx = 0
	a.attemptTotal = 0
	a.playerStarting = true
	a.playerStartStatus = "Switching to " + targetQuality + "…"

	ctx, cancel := context.WithCancel(a.ctx)
	a.streamCancel = cancel

	go a.runFailoverQueue(gen, ctx, plan, targetQuality, false, pos, prevQ)
}

// switchServer switches to a specific source (magnet URL) within the same
// quality tier, stopping the old download immediately and resuming from the
// exact saved playback position.
func (a *App) switchServer(target sourceCandidate) {
	a.showServerMenu = false
	a.showQualityMenu = false
	a.showSubMenu = false
	if a.sources == nil || target.Key == "" {
		return
	}
	if target.Key == a.activeCand.Key && a.streamActive && !a.playerStarting {
		return
	}

	pos := a.currentPlayPos()
	a.resumePos = pos
	if a.playerKey != "" && pos > 0 {
		a.titleProgress[a.playerKey] = pos
	}

	plan := a.sources
	quality := target.Quality
	if quality == "" {
		quality = a.activeQuality
	}
	queue := plan.QueueFromCandidate(quality, target.Key)
	if len(queue) == 0 {
		return
	}

	gen := a.streamGen.Add(1)
	if a.streamCancel != nil {
		a.streamCancel()
		a.streamCancel = nil
	}
	if a.player != nil {
		a.player.Close()
		a.player = nil
	}
	if a.engine != nil {
		a.saveActiveResume(pos)
		a.engine.Stop()
	}

	num, _ := plan.ServerNumber(quality, target.Key)
	status := "Switching server…"
	if num > 0 {
		status = fmt.Sprintf("Switching to Server %d…", num)
	}

	a.streamActive = false
	a.playerURL = ""
	a.playerErr = ""
	a.playerRemux = false
	a.remuxAttempted = false
	a.remuxOffset = 0
	a.pendingSeek = pos
	a.activeQuality = quality
	a.activeCand = target
	a.attemptIdx = 1
	a.attemptTotal = len(queue)
	a.playerStarting = true
	a.playerStartStatus = status

	ctx, cancel := context.WithCancel(a.ctx)
	a.streamCancel = cancel

	go a.runFailoverQueueCandidates(gen, ctx, plan, queue, quality, pos, "")
}

// switchNextServer advances immediately to the next server in the active
// quality tier (or falls over to the next available quality tier if the active
// tier has no more candidates), keeping playback progress intact.
func (a *App) switchNextServer() {
	next, ok := a.nextAvailableServer()
	if !ok {
		return
	}
	a.switchServer(next)
}

func (a *App) nextAvailableServer() (sourceCandidate, bool) {
	if a.sources == nil {
		return sourceCandidate{}, false
	}
	q := a.activeQuality
	if q == "" {
		q = a.sources.DefaultQuality()
	}
	if next, ok := a.sources.NextCandidateInQuality(q, a.activeCand.Key); ok {
		return next, true
	}
	// If all servers in the current quality are exhausted, step to the next
	// available non-failed quality tier.
	for _, cand := range a.sources.Queue(q, true) {
		if cand.Key != a.activeCand.Key {
			return cand, true
		}
	}
	return sourceCandidate{}, false
}

func (a *App) hasNextServerInQuality() bool {
	_, ok := a.nextAvailableServer()
	return ok
}

func (a *App) runFailoverQueue(
	gen uint64,
	ctx context.Context,
	plan *sourcePlan,
	preferredQuality string,
	allowCrossQuality bool,
	resumeAt time.Duration,
	restoreOnFailure string,
) {
	queue := plan.Queue(preferredQuality, allowCrossQuality)
	a.runFailoverQueueCandidates(gen, ctx, plan, queue, preferredQuality, resumeAt, restoreOnFailure)
}

func (a *App) runFailoverQueueCandidates(
	gen uint64,
	ctx context.Context,
	plan *sourcePlan,
	queue []sourceCandidate,
	preferredQuality string,
	resumeAt time.Duration,
	restoreOnFailure string,
) {
	if a.engine == nil || len(queue) == 0 {
		a.failPlayback(gen, "Cannot play this title.")
		return
	}

	// Connect ONLY to the selected server (queue[0]) — never silently auto-switch
	// away while a server might be working. If this server cannot respond, show a
	// clear error state with Retry and Next Server controls.
	cand := queue[0]
	total := len(queue)
	if ctx.Err() != nil || a.streamGen.Load() != gen {
		return
	}

	a.update(func() {
		if a.streamGen.Load() != gen {
			return
		}
		a.attemptIdx = 1
		a.attemptTotal = total
		a.activeCand = cand
		a.activeQuality = cand.Quality
		a.playerStartStatus = "Connecting…"
	})

	failServer := func() {
		if ctx.Err() != nil || a.streamGen.Load() != gen {
			return
		}
		a.engine.Stop()
		plan.MarkFailed(cand)
		msg := "Server could not respond."
		if len(plan.Queue(cand.Quality, true)) == 0 {
			msg = "Cannot play this title."
		}
		a.failPlayback(gen, msg)
	}

	// Resolve proxy link to magnet URI if needed.
	raw := strings.TrimSpace(cand.Magnet.MagnetURI)
	if raw == "" {
		raw = strings.TrimSpace(cand.Magnet.Link)
	}
	magnetURI := raw
	if !strings.HasPrefix(strings.ToLower(magnetURI), "magnet:") {
		if a.api == nil {
			failServer()
			return
		}
		rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
		resolved, err := a.api.ResolveMagnet(rctx, magnetURI)
		rcancel()
		if err != nil || strings.TrimSpace(resolved) == "" {
			failServer()
			return
		}
		magnetURI = resolved
	}

	if ctx.Err() != nil || a.streamGen.Load() != gen {
		return
	}

	sess, err := a.engine.StartMagnetWithMeta(ctx, magnetURI, streamer.CacheMeta{
		Title:      a.playerTitle,
		Kind:       a.playerKind,
		MediaID:    a.playerMediaID,
		Season:     a.playerSeason,
		Episode:    a.playerEpisode,
		PosterPath: a.playerPosterPath,
		Quality:    cand.Quality,
		MagnetURI:  magnetURI,
	})
	if err != nil {
		failServer()
		return
	}

	pctx, pcancel := context.WithTimeout(ctx, perSourceConnectTimeout)
	err = sess.WaitPlayable(pctx)
	pcancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		failedIH := sess.Stats().InfoHash
		a.engine.Stop()
		a.engine.PruneEmptyCacheItem(failedIH)
		plan.MarkFailed(cand)
		msg := "Server could not respond."
		if len(plan.Queue(cand.Quality, true)) == 0 {
			msg = "Cannot play this title."
		}
		a.failPlayback(gen, msg)
		return
	}

	if ctx.Err() != nil || a.streamGen.Load() != gen {
		return
	}

	plan.MarkWorking(cand)
	a.update(func() {
		if a.streamGen.Load() != gen {
			return
		}
		a.activeCand = cand
		a.activeQuality = cand.Quality
		a.remuxAttempted = false
		a.playerRemux = false
		a.remuxOffset = 0
		a.pendingSeek = resumeAt
		a.openStreamForSession(sess, false, resumeAt)
		a.streamActive = true
		a.playerStarting = false
		a.playerStartStatus = ""
	})
}

func (a *App) failPlayback(gen uint64, msg string) {
	diag.Warn("player", "playback failed", "title", a.playerTitle, "msg", msg)
	a.update(func() {
		if a.streamGen.Load() != gen {
			return
		}
		a.playerStarting = false
		a.playerStartStatus = ""
		a.streamActive = false
		a.playerErr = msg
	})
}

func (a *App) setPlayerNotice(msg string) {
	a.playerNotice = msg
	a.playerNoticeUntil = time.Now().Add(3 * time.Second)
}

func (a *App) openStreamForSession(sess *streamer.Session, remux bool, startAt time.Duration) {
	if a.player != nil {
		a.player.Close()
		a.player = nil
	}
	var (
		p         *ui.VideoPlayer
		err       error
		streamURL string
	)
	// For completed local Library files, open directly via file:// so GStreamer
	// bypasses HTTP and its 32 MiB download buffer for instant (<0.2s) startup.
	if !remux && sess.LocalPath() != "" {
		streamURL = sess.LocalPath()
		p, err = video.Open(streamURL)
	} else {
		streamURL = sess.StreamURLAt(remux, startAt)
		p, err = video.OpenURL(streamURL)
	}
	if err != nil {
		a.playerErr = "Cannot play this title."
		return
	}
	a.playerURL = streamURL
	a.playerRemux = remux
	a.streamOpenedAt = time.Now()
	a.resetStallWatchdog()
	if remux {
		a.remuxOffset = startAt
		a.pendingSeek = 0
	} else {
		a.remuxOffset = 0
		a.pendingSeek = startAt
	}
	a.playerErr = ""
	a.player = p
	diag.Info("player", "stream opened", "title", a.playerTitle, "remux", remux, "local", !remux && sess.LocalPath() != "", "start_s", startAt.Seconds(), "quality", a.activeQuality)
	if a.playbackRate > 0 && a.playbackRate != 1 {
		p.SetRate(a.playbackRate)
	}
	p.Play()
}

// playSeasonBatch streams a TV season pack magnet so switching episodes inside
// the collapsible player sidebar swaps files instantaneously without reconnecting.
func (a *App) playSeasonBatch(tvID, season, startEp int, showName, posterPath string, episodes []api.Episode) {
	if posterPath == "" {
		posterPath = a.lookupPosterPath("episode", tvID)
	}
	if startEp <= 0 {
		startEp = 1
	}

	a.stopPlaybackKeepProgress()
	a.pushRoute(navEntry{kind: routePlayer})

	key := titleProgressKey("episode", tvID, season, startEp)
	saved := a.titleProgress[key]

	a.playerBatchMode = true
	a.playerShowName = showName
	a.playerEpisodes = append([]api.Episode(nil), episodes...)
	a.epMetaFetchedKey = ""
	a.playerKey = key
	a.playerKind = "episode"
	a.playerMediaID = tvID
	a.playerSeason = season
	a.playerEpisode = startEp
	a.playerTitle = a.formatEpisodeTitle(showName, season, startEp, "")
	a.playerPosterPath = posterPath
	a.playerCachedItem = nil
	a.playerErr = ""
	a.playerNotice = ""
	a.playerStarting = true
	a.playerStartStatus = "Finding season sources…"
	a.attemptIdx = 0
	a.attemptTotal = 0
	a.sources = nil
	a.activeQuality = ""
	a.prevQuality = ""
	a.activeCand = sourceCandidate{}
	a.resumePos = saved
	a.pendingSeek = saved
	a.remuxOffset = 0
	a.playerKnownDur = 0
	a.playerRemux = false
	a.remuxAttempted = false
	a.showQualityMenu = false
	a.showServerMenu = false
	a.showSpeedMenu = false
	a.showSubMenu = false
	a.showStreamStats = false
	a.showEpisodeSidebar = false
	a.subtitles = nil
	a.subTrack = nil
	a.subIdx = -1
	a.subStatus = ""
	a.customSubName = ""
	a.subOffset = 0

	a.loadSubtitles("episode", tvID, season, startEp)

	gen := a.streamGen.Add(1)
	ctx, cancel := context.WithCancel(a.ctx)
	a.streamCancel = cancel

	go func() {
		if a.api == nil {
			a.failPlayback(gen, "Cannot play this title.")
			return
		}
		fctx, fcancel := context.WithTimeout(ctx, 50*time.Second)
		mags, err := a.api.GetSeasonPackMagnets(fctx, tvID, season, false)
		fcancel()
		if (err != nil || len(mags) == 0) && ctx.Err() == nil {
			fctx2, fcancel2 := context.WithTimeout(ctx, 50*time.Second)
			mags, err = a.api.GetSeasonMagnets(fctx2, tvID, season, false)
			fcancel2()
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.failPlayback(gen, "Cannot play this title.")
			return
		}

		plan := BuildSourcePlan(mags)
		defaultQ := plan.DefaultQuality()
		if defaultQ == "" {
			a.failPlayback(gen, "Cannot play this title.")
			return
		}

		if cachedQ, cachedCand, ok := a.findCachedCandidate(plan, "episode", tvID, season, startEp); ok {
			plan.MarkWorking(cachedCand)
			defaultQ = cachedQ
		}

		a.update(func() {
			if a.streamGen.Load() != gen {
				return
			}
			a.sources = plan
			a.activeQuality = defaultQ
		})

		a.runFailoverQueue(gen, ctx, plan, defaultQ, true, saved, "")
	}()
}

func (a *App) formatEpisodeTitle(showName string, season, epNum int, fallback string) string {
	epName := ""
	for _, ep := range a.playerEpisodes {
		if ep.EpisodeNumber == epNum {
			epName = strings.TrimSpace(ep.Name)
			break
		}
	}
	if epName == "" {
		epName = strings.TrimSpace(fallback)
	}
	var prefix string
	if showName != "" && epNum > 0 {
		prefix = fmt.Sprintf("%s · S%02dE%02d", showName, season, epNum)
	} else if epNum > 0 {
		prefix = fmt.Sprintf("S%02dE%02d", season, epNum)
	} else if showName != "" {
		prefix = showName
	}
	if prefix != "" && epName != "" {
		return prefix + " — " + epName
	}
	if prefix != "" {
		return prefix
	}
	return epName
}

func (a *App) switchBatchEpisode(be streamer.BatchEpisode) {
	if a.engine == nil {
		return
	}
	sess := a.engine.Active()
	if sess == nil {
		return
	}

	pos := a.currentPlayPos()
	if a.playerKey != "" && pos > 0 {
		a.titleProgress[a.playerKey] = pos
	}
	a.saveActiveResume(pos)

	if err := sess.SelectFile(be.FileIndex); err != nil {
		a.setPlayerNotice("Cannot switch episode")
		return
	}

	epNum := be.Episode
	a.playerEpisode = epNum
	var saved time.Duration
	if epNum > 0 {
		a.playerKey = titleProgressKey("episode", a.playerMediaID, a.playerSeason, epNum)
		saved = a.titleProgress[a.playerKey]
	} else {
		a.playerKey = ""
	}
	a.playerTitle = a.formatEpisodeTitle(a.playerShowName, a.playerSeason, epNum, be.FileName)
	a.resumePos = saved
	a.pendingSeek = saved
	a.remuxOffset = 0
	a.playerKnownDur = 0
	a.playerRemux = false
	a.remuxAttempted = false
	a.playerErr = ""
	a.subtitles = nil
	a.subTrack = nil
	a.subIdx = -1
	a.subStatus = ""
	a.customSubName = ""
	a.subOffset = 0

	if epNum > 0 {
		a.loadSubtitles("episode", a.playerMediaID, a.playerSeason, epNum)
	}
	a.openStreamForSession(sess, false, saved)
	a.streamActive = true
	a.playerStarting = false
	a.playerStartStatus = ""
}

func (a *App) playEpisodeFromSidebar(ep api.Episode) {
	if ep.EpisodeNumber == a.playerEpisode && a.streamActive && !a.playerStarting {
		return
	}
	if a.playerBatchMode && a.engine != nil {
		if sess := a.engine.Active(); sess != nil {
			for _, be := range sess.BatchEpisodes(a.playerSeason) {
				if be.Episode == ep.EpisodeNumber {
					a.switchBatchEpisode(be)
					return
				}
			}
		}
	}
	epTitle := a.formatEpisodeTitle(a.playerShowName, a.playerSeason, ep.EpisodeNumber, ep.Name)
	a.playEpisodeWithPoster(a.playerMediaID, a.playerSeason, ep.EpisodeNumber, epTitle, a.playerPosterPath)
}

// currentPlayPos returns the best known playback position (surviving quality
// switches and buffering transitions without ever resetting to 0:00).
func (a *App) currentPlayPos() time.Duration {
	if a.player != nil && a.player.Ready() {
		pos := a.remuxOffset + a.player.Position()
		if pos > 0 {
			return pos
		}
	}
	if a.pendingSeek > 0 {
		return a.pendingSeek
	}
	return a.resumePos
}

// playCachedItem opens a locally cached or partially cached title directly
// from disk cache so complete files play offline and partial files resume.
func (a *App) playCachedItem(item streamer.CacheMeta) {
	if a.engine == nil || strings.TrimSpace(item.InfoHash) == "" {
		return
	}
	a.stopPlaybackKeepProgress()
	a.pushRoute(navEntry{kind: routePlayer})

	kind := item.Kind
	if kind == "" {
		if item.Season > 0 || item.Episode > 0 {
			kind = "episode"
		} else {
			kind = "movie"
		}
	}

	var key string
	if item.MediaID > 0 {
		key = titleProgressKey(kind, item.MediaID, item.Season, item.Episode)
	}
	saved := time.Duration(item.ResumeSeconds * float64(time.Second))
	if key != "" && a.titleProgress[key] > saved {
		saved = a.titleProgress[key]
	}

	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = strings.TrimSpace(item.FileName)
	}
	if title == "" {
		title = item.InfoHash
	}

	itemCopy := item
	a.playerKey = key
	a.playerKind = kind
	a.playerMediaID = item.MediaID
	a.playerSeason = item.Season
	a.playerEpisode = item.Episode
	a.playerBatchMode = false
	if kind != "episode" {
		a.playerShowName = ""
		a.playerEpisodes = nil
		a.epMetaFetchedKey = ""
		a.showEpisodeSidebar = false
	} else if a.playerMediaID != item.MediaID || a.playerSeason != item.Season {
		a.playerEpisodes = nil
		a.epMetaFetchedKey = ""
	}
	a.playerTitle = title
	a.playerPosterPath = item.PosterPath
	a.playerCachedItem = &itemCopy
	a.playerErr = ""
	a.playerNotice = ""
	a.playerStarting = true
	a.playerStartStatus = "Opening from Library…"
	a.attemptIdx = 0
	a.attemptTotal = 0
	a.sources = nil
	a.activeQuality = item.Quality
	a.prevQuality = ""
	a.activeCand = sourceCandidate{}
	a.resumePos = saved
	a.pendingSeek = saved
	a.remuxOffset = 0
	a.playerKnownDur = 0
	a.playerRemux = false
	a.remuxAttempted = false
	a.showQualityMenu = false
	a.showServerMenu = false
	a.showSpeedMenu = false
	a.showSubMenu = false
	a.showStreamStats = false
	a.subtitles = nil
	a.subTrack = nil
	a.subIdx = -1
	a.subStatus = ""
	a.customSubName = ""
	a.subOffset = 0

	if item.MediaID > 0 {
		a.loadSubtitles(kind, item.MediaID, item.Season, item.Episode)
	}

	gen := a.streamGen.Add(1)
	ctx, cancel := context.WithCancel(a.ctx)
	a.streamCancel = cancel
	infoHash := item.InfoHash
	quality := item.Quality

	// Quietly load available qualities/servers in the background so Quality and
	// Server switchers stay usable even when launched from Library.
	if item.MediaID > 0 && a.api != nil {
		go a.loadSourcesForCachedItem(gen, ctx, kind, item.MediaID, item.Season, item.Episode, infoHash, quality)
	}

	go func() {
		sess, err := a.engine.StartLocalFile(ctx, infoHash)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.failPlayback(gen, "Cannot play this title.")
			return
		}

		pctx, pcancel := context.WithTimeout(ctx, perSourceConnectTimeout)
		err = sess.WaitPlayable(pctx)
		pcancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.engine.Stop()
			a.engine.PruneEmptyCacheItem(infoHash)
			a.failPlayback(gen, "Server could not respond.")
			return
		}

		if ctx.Err() != nil || a.streamGen.Load() != gen {
			return
		}

		a.update(func() {
			if a.streamGen.Load() != gen {
				return
			}
			a.activeQuality = quality
			a.remuxAttempted = false
			a.playerRemux = false
			a.remuxOffset = 0
			a.pendingSeek = saved
			a.openStreamForSession(sess, false, saved)
			a.streamActive = true
			a.playerStarting = false
			a.playerStartStatus = ""
		})
	}()
}

func (a *App) findCachedCandidate(plan *sourcePlan, kind string, mediaID, season, episode int) (string, sourceCandidate, bool) {
	if a.engine == nil || plan == nil || mediaID <= 0 {
		return "", sourceCandidate{}, false
	}
	for _, item := range a.engine.ListCache() {
		if item.MediaID != mediaID || item.DiskBytes <= 0 && item.BytesCompleted <= 0 {
			continue
		}
		if kind == "episode" && (item.Season != season || item.Episode != episode) {
			continue
		}
		wantIH := strings.ToLower(strings.TrimSpace(item.InfoHash))
		if wantIH == "" {
			continue
		}
		for _, q := range plan.Qualities {
			for idx, m := range plan.Groups[q] {
				if strings.EqualFold(strings.TrimSpace(m.InfoHash), wantIH) ||
					strings.Contains(strings.ToLower(m.MagnetURI), wantIH) ||
					strings.Contains(strings.ToLower(m.Link), wantIH) {
					return q, sourceCandidate{
						Quality: q,
						Index:   idx,
						Key:     candidateKey(m),
						Magnet:  m,
					}, true
				}
			}
		}
	}
	return "", sourceCandidate{}, false
}

func (a *App) loadSourcesForCachedItem(gen uint64, ctx context.Context, kind string, id, season, episode int, infoHash, quality string) {
	fctx, fcancel := context.WithTimeout(ctx, 25*time.Second)
	defer fcancel()
	var (
		mags []api.MagnetResult
		err  error
	)
	if kind == "episode" {
		mags, err = a.api.GetEpisodeMagnets(fctx, id, season, episode, false)
	} else {
		mags, err = a.api.GetMovieMagnets(fctx, id, false)
	}
	if err != nil || len(mags) == 0 || ctx.Err() != nil {
		return
	}
	plan := BuildSourcePlan(mags)
	wantIH := strings.ToLower(strings.TrimSpace(infoHash))
	var matched sourceCandidate
	var found bool
	for _, q := range plan.Qualities {
		for idx, m := range plan.Groups[q] {
			if strings.EqualFold(strings.TrimSpace(m.InfoHash), wantIH) ||
				strings.Contains(strings.ToLower(m.MagnetURI), wantIH) ||
				strings.Contains(strings.ToLower(m.Link), wantIH) {
				matched = sourceCandidate{
					Quality: q,
					Index:   idx,
					Key:     candidateKey(m),
					Magnet:  m,
				}
				plan.MarkWorking(matched)
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	a.update(func() {
		if a.streamGen.Load() != gen {
			return
		}
		a.sources = plan
		if found {
			a.activeCand = matched
			if a.activeQuality == "" {
				a.activeQuality = matched.Quality
			}
		} else if a.activeQuality == "" && quality != "" {
			a.activeQuality = quality
		}
	})
}

func (a *App) saveActiveResume(pos time.Duration) {
	if a.engine == nil || pos <= 0 {
		return
	}
	sess := a.engine.Active()
	if sess == nil {
		return
	}
	if ih := sess.Stats().InfoHash; ih != "" {
		a.engine.SaveResume(ih, pos)
	}
}

// stopPlaybackKeepProgress saves the current timestamp and stops all active
// downloading immediately so zero bandwidth is wasted while not watching.
func (a *App) stopPlaybackKeepProgress() {
	pos := a.currentPlayPos()
	if a.playerKey != "" && pos > 0 {
		a.resumePos = pos
		a.titleProgress[a.playerKey] = pos
	}

	a.streamGen.Add(1)
	if a.streamCancel != nil {
		a.streamCancel()
		a.streamCancel = nil
	}
	if a.player != nil {
		a.player.Close()
		a.player = nil
	}
	if a.engine != nil {
		a.saveActiveResume(pos)
		a.engine.Stop()
	}
	a.streamActive = false
	a.playerStarting = false
	a.playerStartStatus = ""
	a.attemptIdx = 0
	a.attemptTotal = 0
	a.playerURL = ""
	a.showSubMenu = false
	a.showSpeedMenu = false
	a.showQualityMenu = false
	a.showServerMenu = false
	a.showStreamStats = false
	a.showEpisodeSidebar = false
	a.subTrack = nil
	a.subIdx = -1
	a.subStatus = ""
	a.customSubName = ""
	a.playerPointerValid = false
	a.playerLastMoveAt = time.Time{}
}

func (a *App) handleDecoderFailure() {
	pos := a.currentPlayPos()
	a.resumePos = pos
	if a.playerKey != "" && pos > 0 {
		a.titleProgress[a.playerKey] = pos
	}

	// First fallback: silently switch the active source to FFmpeg remux if available.
	if !a.remuxAttempted && a.engine != nil && a.engine.HasFFmpeg() {
		if sess := a.engine.Active(); sess != nil {
			a.remuxAttempted = true
			a.openStreamForSession(sess, true, pos)
			return
		}
	}

	// Second fallback: mark current source failed and inform the user clearly
	// with Retry / Next Server options instead of silently switching.
	if a.sources != nil && a.activeCand.Key != "" {
		a.sources.MarkFailed(a.activeCand)
	}
	if a.player != nil {
		a.player.Close()
		a.player = nil
	}
	if a.engine != nil {
		a.engine.Stop()
	}
	a.streamActive = false
	a.playerStarting = false
	if a.hasNextServerInQuality() {
		a.playerErr = "Server could not respond."
	} else {
		a.playerErr = "Cannot play this title."
	}
}

func (a *App) retryCurrentTitle() {
	if a.sources != nil && a.activeCand.Key != "" {
		delete(a.sources.FailedKeys, a.activeCand.Key)
		a.switchServer(a.activeCand)
		return
	}
	if a.playerCachedItem != nil {
		item := *a.playerCachedItem
		a.playCachedItem(item)
		return
	}
	if a.playerKind == "episode" {
		a.playEpisodeWithPoster(a.playerMediaID, a.playerSeason, a.playerEpisode, a.playerTitle, a.playerPosterPath)
	} else if a.playerMediaID > 0 {
		a.playMovieWithPoster(a.playerMediaID, a.playerTitle, a.playerPosterPath, nil)
	}
}

func (a *App) loadSubtitles(kind string, id, season, ep int) {
	if a.api == nil || id <= 0 {
		return
	}
	a.subLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		var resp *api.SubtitleSearchResponse
		var err error
		if kind == "episode" {
			resp, err = a.api.GetEpisodeSubtitles(ctx, id, season, ep)
		} else {
			resp, err = a.api.GetMovieSubtitles(ctx, id)
		}
		a.update(func() {
			a.subLoading = false
			if err != nil || resp == nil {
				return
			}
			a.subEnabled = resp.Enabled
			a.subtitles = resp.Subtitles
		})
	}()
}

func (a *App) selectSubtitle(idx int) {
	a.showSubMenu = false
	if idx < 0 || idx >= len(a.subtitles) {
		a.subIdx = -1
		a.subTrack = nil
		a.subStatus = ""
		return
	}
	item := a.subtitles[idx]
	a.subIdx = idx
	a.subStatus = "Loading…"
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		vtt, err := a.api.FetchVTT(ctx, item.VTTURL)
		a.update(func() {
			if a.subIdx != idx {
				return
			}
			if err != nil {
				a.subStatus = ""
				return
			}
			a.subTrack = streamer.ParseVTT(vtt)
			a.subStatus = ""
		})
	}()
}

func (a *App) loadCustomSubtitleFile(path string) {
	track, err := streamer.ParseSubtitleFile(path)
	if err != nil || track == nil {
		a.setPlayerNotice("Failed to load subtitle")
		return
	}
	name := filepath.Base(path)
	a.subTrack = track
	a.customSubName = name
	a.subIdx = -2
	a.subStatus = ""
	a.showSubMenu = false
	a.setPlayerNotice("Subtitle: " + name)
}

func (a *App) openSubtitleFilePicker() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win,
			Title:  "Open Subtitle File",
			Filters: []mygo.FileFilter{
				{Name: "Subtitles", Extensions: []string{"srt", "vtt", "ass", "ssa"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		a.update(func() {
			if !streamer.IsSubtitleFile(chosen) {
				a.setPlayerNotice("Unsupported subtitle file")
				return
			}
			a.loadCustomSubtitleFile(chosen)
		})
	}()
}

var playbackRatePresets = []float64{0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 3, 4, 5}

func (a *App) setPlaybackRate(r float64) {
	if r < 0.25 {
		r = 0.25
	}
	if r > 5.0 {
		r = 5.0
	}
	r = math.Round(r*20) / 20
	a.playbackRate = r
	if a.player != nil {
		a.player.SetRate(r)
	}
}

func (a *App) stepPlaybackRate(dir int) {
	cur := a.playbackRate
	if cur <= 0 {
		cur = 1.0
	}
	if dir > 0 {
		for _, p := range playbackRatePresets {
			if p > cur+0.001 {
				a.setPlaybackRate(p)
				a.setPlayerNotice("Speed " + formatRateLabel(p))
				return
			}
		}
		a.setPlaybackRate(playbackRatePresets[len(playbackRatePresets)-1])
	} else if dir < 0 {
		for i := len(playbackRatePresets) - 1; i >= 0; i-- {
			if playbackRatePresets[i] < cur-0.001 {
				a.setPlaybackRate(playbackRatePresets[i])
				a.setPlayerNotice("Speed " + formatRateLabel(playbackRatePresets[i]))
				return
			}
		}
		a.setPlaybackRate(playbackRatePresets[0])
	}
}

func formatRateLabel(r float64) string {
	if r <= 0 {
		r = 1
	}
	s := strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", r), "0"), ".")
	return s + "x"
}

func formatSubOffset(d time.Duration) string {
	sec := d.Seconds()
	if math.Abs(sec) < 0.01 {
		return "0.0s"
	}
	return fmt.Sprintf("%+.1fs", sec)
}

func shouldPrefetchNextEpisode(enabled, batchMode, activeComplete bool, dlPct float64, curPos, dur time.Duration) bool {
	if !enabled || !batchMode {
		return false
	}
	if activeComplete || dlPct >= 75.0 {
		return true
	}
	return dur > 0 && curPos >= dur*7/10
}

const playerControlsIdleTimeout = 2500 * time.Millisecond

func (a *App) wakePlayerControls() {
	a.playerLastMoveAt = time.Now()
}

// updatePlayerPointerActivity tracks real pointer movement (instead of
// permanent Hover) so controls and cursor auto-hide after idle playback.
func (a *App) updatePlayerPointerActivity(c *ui.Context, playerBox ui.Element, now time.Time, playingAndClear bool) bool {
	if a.playerLastMoveAt.IsZero() {
		a.playerLastMoveAt = now
	}
	if px, py, over := playerBox.PointerPosition(); over {
		if !a.playerPointerValid ||
			math.Abs(float64(px-a.playerPointerX)) >= 1.5 ||
			math.Abs(float64(py-a.playerPointerY)) >= 1.5 {
			a.playerPointerX = px
			a.playerPointerY = py
			a.playerPointerValid = true
			a.playerLastMoveAt = now
		}
	} else {
		a.playerPointerValid = false
	}

	elapsed := now.Sub(a.playerLastMoveAt)
	if elapsed < playerControlsIdleTimeout {
		if playingAndClear {
			remaining := playerControlsIdleTimeout - elapsed
			if remaining < 50*time.Millisecond {
				remaining = 50 * time.Millisecond
			}
			c.After(remaining)
		}
		return true
	}
	return false
}

func shouldShowCenterTransport(hasPlayer, ready, buffering, hasErr, starting, playing, active, menusOpen bool) bool {
	if !hasPlayer || !ready || buffering || hasErr || starting || menusOpen {
		return false
	}
	return !playing || active
}

func boolToFloat(v bool) float32 {
	if v {
		return 1
	}
	return 0
}

func (a *App) seekBy(delta time.Duration) {
	cur := a.currentPlayPos()
	target := cur + delta
	if target < 0 {
		target = 0
	}
	if a.player != nil {
		dur := a.player.Duration()
		if dur <= 0 {
			dur = a.playerKnownDur
		}
		if dur > 0 {
			if a.remuxOffset > 0 && dur < cur {
				dur = cur
			}
			if target > dur {
				target = dur
			}
		}
	}
	a.resumePos = target
	if a.playerKey != "" {
		a.titleProgress[a.playerKey] = target
	}
	if a.player != nil && a.player.Ready() {
		a.resetStallWatchdog()
		if !a.playerRemux {
			a.player.Seek(target)
		} else if a.engine != nil {
			if sess := a.engine.Active(); sess != nil {
				a.openStreamForSession(sess, true, target)
			}
		}
	}
}

func (a *App) resetStallWatchdog() {
	a.stallSince = time.Time{}
	a.stallPos = 0
	a.lastNudgeAt = time.Time{}
	a.stallNudges = 0
}

type stallRecoveryAction int

const (
	stallActionNone stallRecoveryAction = iota
	stallActionNudge
	stallActionRemux
)

// evaluatePlaybackStall decides whether GStreamer's HTTP downloadbuffer is
// wedged despite contiguous bytes already sitting in the torrent cache.
func evaluatePlaybackStall(
	ready, buffering, playing, isRemux, remuxAttempted, hasFFmpeg bool,
	openedFor, stalledFor, sinceLastNudge time.Duration,
	nudges int,
	contiguousAhead int64,
) stallRecoveryAction {
	if isRemux || !playing {
		return stallActionNone
	}
	if !ready {
		if !remuxAttempted && hasFFmpeg &&
			openedFor >= stallLoadingRemuxDelay &&
			contiguousAhead >= stallLoadingContiguousBytes {
			return stallActionRemux
		}
		return stallActionNone
	}

	if contiguousAhead < stallMinContiguousBytes {
		return stallActionNone
	}

	threshold := stallFreezeNudgeDelay
	if buffering {
		threshold = stallBufferNudgeDelay
	}
	if stalledFor < threshold {
		return stallActionNone
	}
	if nudges > 0 && sinceLastNudge < stallNudgeCooldown {
		return stallActionNone
	}
	if nudges >= stallMaxNudges {
		if !remuxAttempted && hasFFmpeg && contiguousAhead >= stallRemuxContiguousBytes {
			return stallActionRemux
		}
		return stallActionNone
	}
	return stallActionNudge
}

func (a *App) maybeRecoverPlaybackStall(now time.Time) {
	p := a.player
	if p == nil || a.playerStarting || a.playerErr != "" || a.playerRemux || a.engine == nil {
		a.resetStallWatchdog()
		return
	}
	sess := a.engine.Active()
	if sess == nil || sess.LocalPath() != "" {
		a.resetStallWatchdog()
		return
	}
	if !p.Playing() {
		a.stallSince = time.Time{}
		return
	}

	ready := p.Ready()
	buffering := p.Buffering()
	curPos := p.Position()
	dur := p.Duration()
	st := sess.Stats()

	var estOffset int64
	if st.FileLength > 0 && dur > 0 && curPos > 0 {
		ratio := float64(curPos) / float64(dur)
		if ratio > 0.99 {
			ratio = 0.99
		}
		estOffset = int64(float64(st.FileLength) * ratio)
	}
	contiguousAhead := sess.ContiguousAheadBytes(estOffset)

	if ready {
		if buffering || curPos == a.stallPos {
			if a.stallSince.IsZero() {
				a.stallSince = now
				a.stallPos = curPos
			}
		} else {
			a.stallSince = time.Time{}
			a.stallPos = curPos
			a.stallNudges = 0
		}
	}

	var openedFor, stalledFor, sinceLastNudge time.Duration
	if !a.streamOpenedAt.IsZero() {
		openedFor = now.Sub(a.streamOpenedAt)
	}
	if !a.stallSince.IsZero() {
		stalledFor = now.Sub(a.stallSince)
	}
	if !a.lastNudgeAt.IsZero() {
		sinceLastNudge = now.Sub(a.lastNudgeAt)
	}

	switch evaluatePlaybackStall(
		ready, buffering, true, a.playerRemux, a.remuxAttempted, a.engine.HasFFmpeg(),
		openedFor, stalledFor, sinceLastNudge, a.stallNudges, contiguousAhead,
	) {
	case stallActionNudge:
		a.stallNudges++
		a.lastNudgeAt = now
		a.stallSince = now
		diag.Warn("player", "stall watchdog nudge", "nudge", a.stallNudges, "pos_s", curPos.Seconds(), "buffering", buffering, "contiguous_mb", contiguousAhead/(1<<20))
		p.Seek(curPos)
		p.Play()
	case stallActionRemux:
		a.remuxAttempted = true
		resumeAt := curPos
		if resumeAt <= 0 {
			resumeAt = a.resumePos
		}
		diag.Warn("player", "stall watchdog remux fallback", "pos_s", resumeAt.Seconds(), "ready", ready, "contiguous_mb", contiguousAhead/(1<<20))
		a.openStreamForSession(sess, true, resumeAt)
	}
}

func (a *App) ensureEpisodeMetadata() {
	if a.playerKind != "episode" || len(a.playerEpisodes) > 0 || a.api == nil || a.playerMediaID <= 0 || a.playerSeason <= 0 {
		return
	}
	fetchKey := fmt.Sprintf("%d:%d", a.playerMediaID, a.playerSeason)
	if a.epMetaFetchedKey == fetchKey {
		return
	}
	a.epMetaFetchedKey = fetchKey
	tvID := a.playerMediaID
	season := a.playerSeason
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		sd, err := a.api.GetSeason(ctx, tvID, season)
		if err != nil || sd == nil || len(sd.Episodes) == 0 {
			return
		}
		a.update(func() {
			if a.playerKind != "episode" || a.playerMediaID != tvID || a.playerSeason != season {
				return
			}
			if len(a.playerEpisodes) == 0 {
				a.playerEpisodes = append([]api.Episode(nil), sd.Episodes...)
			}
		})
	}()
}

func (a *App) viewPlayer(c *ui.Context) {
	// Auto-mark watched when download reaches 100%, and optionally prefetch
	// the next episode ahead of time when enabled in settings.
	if a.playerKind == "episode" && a.playerMediaID > 0 && a.engine != nil {
		if sess := a.engine.Active(); sess != nil {
			if a.playerBatchMode {
				for _, be := range sess.BatchEpisodes(a.playerSeason) {
					if be.Complete() && be.Episode > 0 {
						a.markEpisodeWatched(a.playerMediaID, a.playerSeason, be.Episode)
					}
				}
				if a.cfg.PrefetchNextEpisode {
					st := sess.Stats()
					var curPos, dur time.Duration
					if a.player != nil && a.player.Ready() {
						curPos = a.remuxOffset + a.player.Position()
						dur = a.player.Duration()
						if dur > 0 && a.remuxOffset > 0 && dur < curPos {
							dur = curPos
						}
					}
					if shouldPrefetchNextEpisode(true, true, sess.ActiveFileComplete(), streamProgressPercent(st), curPos, dur) {
						if next, ok := sess.NextBatchEpisode(a.playerSeason, a.playerEpisode); ok {
							sess.PrefetchFile(next.FileIndex)
						}
					}
				}
			} else if sess.ActiveFileComplete() {
				a.markEpisodeWatched(a.playerMediaID, a.playerSeason, a.playerEpisode)
			}
		}
	}

	// Seamless resume seek once the direct video player becomes ready.
	if a.player != nil && a.player.Ready() {
		if d := a.player.Duration(); d > 0 {
			a.playerKnownDur = d
		}
		if a.pendingSeek > 0 && !a.playerRemux {
			target := a.pendingSeek
			a.pendingSeek = 0
			a.resetStallWatchdog()
			a.player.Seek(target)
		} else if pos := a.remuxOffset + a.player.Position(); pos > 0 {
			a.resumePos = pos
			if a.playerKey != "" {
				a.titleProgress[a.playerKey] = pos
			}
		}
	}

	// Recover from GStreamer downloadbuffer wedges when contiguous bytes are
	// already buffered ahead of the playhead.
	a.maybeRecoverPlaybackStall(time.Now())

	// Silent auto-remux / auto-failover if native decoder hits a codec issue.
	if a.player != nil && a.player.Err() != nil && !a.playerStarting {
		a.handleDecoderFailure()
	}

	if a.player != nil || a.playerStarting || a.streamActive {
		ready := a.player != nil && a.player.Ready()
		playing := a.player != nil && a.player.Playing()
		buffering := a.player != nil && a.player.Buffering()
		active := a.playerStarting || !ready || buffering || playing || a.showStreamStats
		if active {
			c.After(250 * time.Millisecond)
		} else if a.streamActive {
			c.After(1 * time.Second)
		}
	}

	playerBox := ui.Box(c).Fill().Background(ui.RGB(0, 0, 0)).Clip()
	if files := playerBox.DroppedFiles(); len(files) > 0 {
		loaded := false
		for _, p := range files {
			if streamer.IsSubtitleFile(p) {
				a.loadCustomSubtitleFile(p)
				loaded = true
				break
			}
		}
		if !loaded {
			a.setPlayerNotice("Unsupported subtitle file")
		}
	}
	dragOver := playerBox.FileDragOver()
	dismissOpen := a.showSubMenu || a.showSpeedMenu || a.showServerMenu || a.showQualityMenu || a.showEpisodeSidebar
	hasPlayer := a.player != nil
	ready := hasPlayer && a.player.Ready()
	buffering := hasPlayer && a.player.Buffering()
	playing := hasPlayer && a.player.Playing()
	playingAndClear := hasPlayer && ready && !buffering && playing && !a.playerStarting && a.playerErr == "" && !dismissOpen && !a.showStreamStats
	controlsActive := a.updatePlayerPointerActivity(c, playerBox, time.Now(), playingAndClear)
	showChrome := !playingAndClear || controlsActive
	if !showChrome {
		playerBox.Cursor(ui.CursorNone)
	}

	playerBox.Children(func() {
		// Native GPU video surface
		if a.player != nil {
			ui.Video(c, a.player).Fill().Fit(ui.Contain).Label("Video Player")
		}

		// Live subtitle overlay
		if a.player != nil && a.subTrack != nil {
			if cue := a.subTrack.CueAt(a.remuxOffset + a.player.Position() + a.subOffset); cue != "" {
				bottomPos := a.subBottom
				if bottomPos <= 0 {
					bottomPos = 108
				}
				fontSize := a.subFontSize
				if fontSize <= 0 {
					fontSize = 20
				}
				ui.Box(c).
					Absolute().
					Left(48).
					Right(48).
					Bottom(bottomPos).
					Justify(ui.Center).
					AlignItems(ui.Center).
					PassThrough().
					Children(func() {
						ui.Box(c).
							Padding(6, 16).
							Background(ui.RGBA(0, 0, 0, 0.78)).
							Radius(cardRadius).
							MaxWidth(920).
							Children(func() {
								ui.Text(c, cue).
									FontSize(fontSize).
									FontWeight(600).
									LineHeight(1.3).
									TextColor(ui.RGB(255, 255, 255)).
									TextAlign(ui.Center)
							})
					})
			}
		}

		// Brief non-intrusive notice pill (e.g. quality unavailable or subtitle loaded)
		if a.playerNotice != "" && time.Now().Before(a.playerNoticeUntil) {
			ui.Box(c).
				Absolute().Top(76).Left(0).Right(0).
				Justify(ui.Center).AlignItems(ui.Center).
				PassThrough().
				Children(func() {
					ui.Box(c).
						Padding(6, 14).
						Background(ui.RGBA(10, 10, 10, 0.90)).
						Border(1, borderStrong).
						Radius(cardRadius).
						Children(func() {
							ui.Text(c, a.playerNotice).FontSize(12).TextColor(inkPrimary)
						})
				})
		}

		// Centered loading or error state
		a.viewPlayerCenterState(c)

		// Criterion Channel minimal center transport overlay (-10s · ▶/❚❚ · +10s)
		showCenter := shouldShowCenterTransport(
			hasPlayer,
			ready,
			buffering,
			a.playerErr != "",
			a.playerStarting,
			playing,
			controlsActive,
			dismissOpen,
		)
		a.viewPlayerCenterTransport(c, showCenter)

		// Ultra-clean top bar (Close + quiet title + corner stream progress)
		a.viewPlayerTopBar(c, showChrome)

		// Smoothly fading dim layer under the episode sidebar (PassThrough so it never traps input)
		if a.playerKind == "episode" {
			dimBox := ui.Box(c.Key("ep-sidebar-dim")).
				Absolute().Top(0).Left(0).Right(0).Bottom(0).
				PassThrough()
			dim := dimBox.AnimateTo("dim", boolToFloat(a.showEpisodeSidebar), ui.Animation{
				Duration: 220 * time.Millisecond,
				Ease:     ui.EaseOut,
			})
			if dim > 0.005 {
				dimBox.Background(ui.RGBA(0, 0, 0, 0.36*dim))
			}
		}

		// Click-outside dismiss layer when any player popup or the episode sidebar is open.
		// Placed BEFORE bottom bar, sidebar, and popups so clicking inside them does NOT dismiss.
		if dismissOpen {
			dismiss := ui.ButtonBase(c.Key("pl-menu-backdrop")).
				Absolute().Top(0).Left(0).Right(0).Bottom(0).
				Background(ui.Transparent).
				Label("Dismiss menu")
			if dismiss.Clicked() {
				a.closePlayerMenus()
				a.showEpisodeSidebar = false
			}
		}

		// Criterion minimal bottom control bar + amber-gold scrub rail
		if a.player != nil {
			a.viewPlayerBottomBar(c, showChrome)
		}

		// Collapsible animated TV episode sidebar (batch + single-episode modes)
		if a.playerKind == "episode" {
			a.viewEpisodeSidebar(c)
		}

		// Smoothly animated Criterion popups anchored above bottom-right controls
		a.viewSubtitlesPanel(c)
		a.viewSpeedPanel(c)
		a.viewServerPanel(c)
		a.viewQualityPanel(c)

		// Sleek Criterion translucent drag-and-drop subtitle overlay
		if dragOver {
			ui.Box(c).
				Absolute().Top(0).Left(0).Right(0).Bottom(0).
				Padding(28).
				Background(ui.RGBA(10, 10, 10, 0.72)).
				Center().
				Children(func() {
					ui.Column(c).
						Padding(28, 42).
						Gap(10).
						AlignItems(ui.Center).
						Background(ui.RGBA(14, 14, 14, 0.92)).
						Border(1, inkPrimary).
						Radius(cardRadius).
						Children(func() {
							ui.Icon(c, iconSubtitlesSVG).FontSize(28).TextColor(inkPrimary)
							ui.Text(c, "Drop subtitle file (.srt, .vtt, .ass)").
								FontSize(14).
								FontWeight(600).
								LetterSpacing(0.3).
								TextColor(inkPrimary)
						})
				})
		}
	})
}

func (a *App) viewPlayerCenterTransport(c *ui.Context, show bool) {
	animFade := ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}
	targetFade := float32(1)
	targetScale := float32(0.96)
	if show {
		targetFade = 0
		targetScale = 1
	}
	wrap := ui.Box(c.Key("pl-center-transport")).
		Absolute().Top(68).Left(0).Right(0).Bottom(86).
		Center().
		PassThrough().
		AnimatePose(ui.Pose{Fade: targetFade}, animFade)

	wrap.Children(func() {
		cluster := ui.Row(c.Key("pl-center-cluster")).
			Gap(28).
			AlignItems(ui.Center).
			TransformOrigin(0.5, 0.5).
			AnimatePose(ui.Pose{Scale: targetScale}, animFade).
			IgnoreInput(!show)
		cluster.Children(func() {
			// -10s seek back
			backBtn := ui.ButtonBase(c.Key("pl-seek-back")).
				Size(48, 48).
				Radius(24).
				Justify(ui.Center).
				AlignItems(ui.Center).
				Cursor(ui.CursorPointer).
				Label("Seek back 10 seconds")
			backTarget := ui.RGBA(10, 10, 10, 0.42)
			backBorder := ui.RGBA(255, 255, 255, 0.16)
			if backBtn.Pressed() {
				backTarget = ui.RGBA(255, 255, 255, 0.22)
				backBorder = ui.RGBA(255, 255, 255, 0.65)
			} else if backBtn.Hovered() {
				backTarget = ui.RGBA(10, 10, 10, 0.72)
				backBorder = ui.RGBA(255, 255, 255, 0.45)
			}
			backBtn.
				Background(backTarget).
				Border(1, backBorder).
				Children(func() {
					ui.Icon(c, iconSeekBackSVG).FontSize(26).TextColor(inkPrimary)
				})
			if backBtn.Clicked() {
				a.seekBy(-10 * time.Second)
			}

			// Large Criterion white play / pause
			playing := a.player != nil && a.player.Playing()
			ppLabel := "Play"
			if playing {
				ppLabel = "Pause"
			}
			ppBtn := ui.ButtonBase(c.Key("pl-center-pp")).
				Size(48, 48).
				Radius(24).
				Justify(ui.Center).
				AlignItems(ui.Center).
				Cursor(ui.CursorPointer).
				Label(ppLabel)
			ppScale := float32(1.0)
			if ppBtn.Pressed() {
				ppScale = 0.94
			} else if ppBtn.Hovered() {
				ppScale = 1.06
			}
			ppBtn.
				Background(ui.RGBA(245, 245, 245, 0.96)).
				Scale(ppScale, ppScale).
				Children(func() {
					if playing {
						ui.Icon(c, iconPauseSVG).FontSize(20).TextColor(ctaInk)
					} else {
						ui.Icon(c, iconPlaySVG).FontSize(20).TextColor(ctaInk)
					}
				})
			if ppBtn.Clicked() && a.player != nil {
				if a.player.Playing() {
					a.player.Pause()
				} else {
					a.player.Play()
				}
			}

			// +10s seek forward
			fwdBtn := ui.ButtonBase(c.Key("pl-seek-fwd")).
				Size(48, 48).
				Radius(24).
				Justify(ui.Center).
				AlignItems(ui.Center).
				Cursor(ui.CursorPointer).
				Label("Seek forward 10 seconds")
			fwdTarget := ui.RGBA(10, 10, 10, 0.42)
			fwdBorder := ui.RGBA(255, 255, 255, 0.16)
			if fwdBtn.Pressed() {
				fwdTarget = ui.RGBA(255, 255, 255, 0.22)
				fwdBorder = ui.RGBA(255, 255, 255, 0.65)
			} else if fwdBtn.Hovered() {
				fwdTarget = ui.RGBA(10, 10, 10, 0.72)
				fwdBorder = ui.RGBA(255, 255, 255, 0.45)
			}
			fwdBtn.
				Background(fwdTarget).
				Border(1, fwdBorder).
				Children(func() {
					ui.Icon(c, iconSeekFwdSVG).FontSize(26).TextColor(inkPrimary)
				})
			if fwdBtn.Clicked() {
				a.seekBy(10 * time.Second)
			}
		})
	})
}

func playerPopupFrame(c *ui.Context, key string, open bool, rightOffset, width, maxHeight float32, body func()) {
	wrap := ui.Column(c.Key(key)).
		Absolute().Bottom(80).Right(rightOffset).
		Width(width)
	if maxHeight > 0 {
		wrap.MaxHeight(maxHeight)
	}
	p := wrap.AnimateTo("open", boolToFloat(open), ui.Animation{
		Duration: 180 * time.Millisecond,
		Ease:     ui.EaseOut,
	})
	if !open && p <= 0.02 {
		wrap.Opacity(0).IgnoreInput(true).PassThrough()
		return
	}
	wrap.Opacity(p).
		Translate(0, (1-p)*10).
		IgnoreInput(!open).
		Padding(10).
		Gap(6).
		Background(ui.RGBA(10, 10, 10, 0.96)).
		Border(1, borderStrong).
		Radius(cardRadius).
		Clip().
		Children(body)
}

func playerGhostBtn(c *ui.Context, key, label string, active bool) bool {
	b := ui.ButtonBase(c.Key(key)).
		Padding(5, 10).
		Radius(cardRadius).
		Cursor(ui.CursorPointer).
		Shrink(0)
	bgTarget := ui.Transparent
	bdTarget := ui.Transparent
	fg := inkSecondary
	if active {
		bgTarget = ui.RGBA(245, 245, 245, 0.14)
		bdTarget = ui.RGBA(245, 245, 245, 0.36)
		fg = inkPrimary
	} else if b.Hovered() {
		bgTarget = ui.RGBA(245, 245, 245, 0.10)
		bdTarget = borderHairline
		fg = inkPrimary
	}
	b.
		Background(bgTarget).
		Border(1, bdTarget).
		Children(func() {
			ui.Text(c, strings.ToUpper(label)).
				FontSize(10).
				FontWeight(700).
				LetterSpacing(1.3).
				TextColor(fg).
				FontFeatures("tnum").
				SingleLine()
		})
	return b.Clicked()
}

func (a *App) closePlayerMenus() {
	a.showSubMenu = false
	a.showSpeedMenu = false
	a.showServerMenu = false
	a.showQualityMenu = false
}

func playerPopupHeader(c *ui.Context, key, title string) bool {
	closed := false
	ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Padding(4, 6, 6, 8).Children(func() {
		ui.Text(c, title).FontSize(11).FontWeight(700).TextColor(inkMuted)
		closeBtn := ui.ButtonBase(c.Key(key)).
			Size(24, 24).
			Radius(cardRadius).
			Cursor(ui.CursorPointer).
			Label("Close " + title)
		if closeBtn.Hovered() {
			closeBtn.Background(bgSurfaceHover)
		}
		closeBtn.Children(func() {
			ui.Icon(c, iconCloseSVG).FontSize(12).TextColor(inkSecondary)
		})
		if closeBtn.Clicked() {
			closed = true
		}
	})
	return closed
}

func (a *App) activeStreamStats() (streamer.Stats, bool) {
	if a.engine == nil {
		return streamer.Stats{}, false
	}
	sess := a.engine.Active()
	if sess == nil {
		return streamer.Stats{}, false
	}
	return sess.Stats(), true
}

func streamProgressPercent(st streamer.Stats) float64 {
	pct := st.BufferPercent
	if st.FileLength > 0 && st.DownloadedBytes > 0 {
		dlPct := float64(st.DownloadedBytes) * 100.0 / float64(st.FileLength)
		if dlPct > pct {
			pct = dlPct
		}
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct
}

func (a *App) viewPlayerCenterState(c *ui.Context) {
	switch {
	case a.playerErr != "":
		ui.Box(c.Key("pl-err-scrim")).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.72)).
			Center().
			Padding(36).
			Children(func() {
				ui.Column(c).
					MaxWidth(440).
					Gap(14).
					AlignItems(ui.Center).
					Children(func() {
						// Signature Criterion amber-gold editorial hairline
						ui.Box(c).Size(36, 2).Background(accentGold)

						ui.Text(c, a.playerErr).
							FontSize(16).
							FontWeight(600).
							LetterSpacing(0.2).
							TextColor(inkPrimary).
							TextAlign(ui.Center)

						if a.sources != nil && a.activeQuality != "" {
							if num, tot := a.sources.ServerNumber(a.activeQuality, a.activeCand.Key); num > 0 && tot > 0 {
								ui.Textf(c, "%s · Server %d/%d", a.activeQuality, num, tot).
									FontSize(11).
									LetterSpacing(0.8).
									TextColor(ui.RGBA(245, 245, 245, 0.56)).
									FontFeatures("tnum")
							}
						}

						hasNext := a.hasNextServerInQuality()
						ui.Row(c).Gap(10).MarginTop(6).Children(func() {
							if hasNext {
								if editorialBtn(c, "err-next-server", "Next Server", true) {
									a.switchNextServer()
								}
							}
							if editorialBtn(c, "err-retry", "Retry", !hasNext) {
								a.retryCurrentTitle()
							}
							if editorialBtn(c, "err-back", "Back", false) {
								a.goBack()
							}
						})
					})
			})

	case a.playerStarting || (a.player != nil && (!a.player.Ready() || a.player.Buffering())):
		st, hasStats := a.activeStreamStats()
		isSlowZombie := !a.playerStarting &&
			a.player != nil &&
			!a.player.Ready() &&
			!a.streamOpenedAt.IsZero() &&
			time.Since(a.streamOpenedAt) >= slowStreamWarnDelay &&
			hasStats &&
			st.DownloadRate < slowStreamMinRateBytes &&
			st.DownloadedBytes < slowStreamMinTotalBytes

		// Frameless Criterion Channel cinema overlay: soft dark vignette with
		// rotating thin open-C Criterion ring, quiet tracked label, and warm
		// amber-gold hairline progress — zero floating boxes or heavy borders.
		hasFrame := a.player != nil && a.player.Ready()
		scrimAlpha := float32(0.56)
		if hasFrame {
			scrimAlpha = 0.36
		}

		scrim := ui.Box(c.Key("pl-buf-overlay")).
			Absolute().Top(0).Left(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, scrimAlpha)).
			Center()
		if !isSlowZombie {
			scrim.PassThrough()
		}
		scrim.Children(func() {
			ringCol := inkPrimary
			status := a.playerStartStatus
			statusCol := ui.RGBA(245, 245, 245, 0.92)
			if isSlowZombie {
				ringCol = accentGold
				status = "Server is very slow"
				statusCol = accentGold
			} else if status == "" {
				status = "Buffering…"
			}

			ui.Column(c).
				Gap(12).
				AlignItems(ui.Center).
				Children(func() {
					// Thin rotating Criterion open-circle ring (paint-only, 30 fps)
					ui.Box(c).
						Size(44, 44).
						Center().
						Draw(func(painter *ui.Painter, r ui.Rect) {
							painter.AnimationFrameRate(30)
							angle := float32(math.Mod(float64(painter.Now().UnixMilli())*0.28, 360.0))
							cx, cy := r.X+r.W/2, r.Y+r.H/2
							radius := min(r.W, r.H)/2 - 1.5
							var path ui.Path
							path.Circle(cx, cy, radius)
							path.Trim(0, 0.75)
							painter.Transform(ui.Rotation(angle), cx, cy, func() {
								painter.StrokePath(&path, 2.2, ringCol)
							})
						})

					// Quiet editorial status text
					ui.Text(c, status).
						FontSize(12).
						FontWeight(600).
						LetterSpacing(1.2).
						TextColor(statusCol).
						FontFeatures("tnum").
						SingleLine()

					// Ultra-thin 136px x 2px Criterion amber-gold hairline bar
					pct := 0.0
					if hasStats && st.FileLength > 0 {
						pct = streamProgressPercent(st)
					}
					ui.Box(c).
						Size(136, 2).
						Background(ui.RGBA(255, 255, 255, 0.14)).
						Clip().
						Draw(func(painter *ui.Painter, r ui.Rect) {
							if pct > 0.5 {
								fillW := float32(pct/100.0) * r.W
								if fillW < 6 {
									fillW = 6
								}
								painter.Fill(ui.Rect{X: r.X, Y: r.Y, W: fillW, H: r.H}, accentGold, 0)
								return
							}
							painter.AnimationFrameRate(30)
							shimmer := float32(math.Mod(float64(painter.Now().UnixMilli())/1400.0, 1.0))
							barW := float32(44)
							x := r.X - barW + shimmer*(r.W+barW)
							painter.Clip(r, 0, func() {
								painter.Fill(ui.Rect{X: x, Y: r.Y, W: barW, H: r.H}, accentGold.Alpha(0.85), 0)
							})
						})

					// Quiet single-line telemetry tucked beneath the hairline
					var metaParts []string
					if a.activeQuality != "" {
						metaParts = append(metaParts, a.activeQuality)
					}
					if a.sources != nil && a.activeQuality != "" {
						if num, tot := a.sources.ServerNumber(a.activeQuality, a.activeCand.Key); num > 0 && tot > 0 {
							metaParts = append(metaParts, fmt.Sprintf("Server %d/%d", num, tot))
						}
					}
					if hasStats && (st.DownloadRate > 0 || st.DownloadedBytes > 0) {
						if st.DownloadRate > 0 {
							metaParts = append(metaParts, formatRate(st.DownloadRate))
						}
						if st.DownloadedBytes > 0 {
							metaParts = append(metaParts, formatBytes(st.DownloadedBytes))
						}
					}
					if len(metaParts) > 0 {
						ui.Text(c, strings.Join(metaParts, " · ")).
							FontSize(10.5).
							LetterSpacing(0.6).
							TextColor(ui.RGBA(245, 245, 245, 0.56)).
							FontFeatures("tnum").
							SingleLine()
					}

					if isSlowZombie {
						ui.Row(c).Gap(8).MarginTop(6).Children(func() {
							if compactGhostBtn(c, "load-retry", "Retry", false) {
								a.retryCurrentTitle()
							}
						})
					}
				})
		})
	}
}

func (a *App) viewPlayerTopBar(c *ui.Context, show bool) {
	ui.Row(c.Key("pl-top-bar")).
		Absolute().Top(0).Left(0).Right(0).
		Height(68).
		Padding(0, 22).
		Gap(14).
		AlignItems(ui.Center).
		IgnoreInput(!show).
		AnimatePose(ui.Pose{Fade: boolToFloat(!show)}, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}).
		LinearGradient(ui.LinearGradient{
			Angle: 180,
			Stops: []ui.GradientStop{
				{Color: ui.RGBA(0, 0, 0, 0.80), At: 0},
				{Color: ui.RGBA(0, 0, 0, 0.0), At: 1},
			},
		}).
		Children(func() {
			back := ui.ButtonBase(c.Key("pl-back")).
				Size(34, 34).
				Radius(cardRadius).
				Cursor(ui.CursorPointer).
				Label("Back")
			bgTarget := ui.Transparent
			bdTarget := ui.Transparent
			if back.Pressed() {
				bgTarget = ui.RGBA(255, 255, 255, 0.20)
				bdTarget = inkPrimary
			} else if back.Hovered() {
				bgTarget = ui.RGBA(255, 255, 255, 0.12)
				bdTarget = borderStrong
			}
			back.
				Background(bgTarget).
				Border(1, bdTarget).
				Children(func() {
					ui.Icon(c, iconCloseSVG).FontSize(16).TextColor(inkPrimary)
				})
			if back.Clicked() {
				a.goBack()
			}

			title := a.playerTitle
			if title == "" {
				title = "Orbit"
			}
			ui.Text(c, title).
				FontSize(14).
				FontWeight(500).
				LetterSpacing(0.2).
				TextColor(inkPrimary.Alpha(0.92)).
				SingleLine().
				Ellipsis("…").
				Grow(1)

			// Corner streamed download progress & attempt pill
			a.viewPlayerCornerProgress(c)
		})
}

func (a *App) viewPlayerCornerProgress(c *ui.Context) {
	st, hasStats := a.activeStreamStats()
	if !hasStats && !a.playerStarting && a.attemptTotal == 0 {
		return
	}

	// While video is playing, keep the download progress hidden behind a quiet
	// toggle button until the user explicitly expands it.
	if !a.playerStarting && !a.showStreamStats {
		toggle := ui.ButtonBase(c.Key("pl-stats-toggle")).
			Padding(5, 10).
			Background(ui.RGBA(10, 10, 10, 0.55)).
			Border(1, borderHairline).
			Radius(cardRadius).
			Cursor(ui.CursorPointer).
			Shrink(0).
			Label("Show stream stats")
		if toggle.Hovered() {
			toggle.Background(ui.RGBA(255, 255, 255, 0.14)).BorderColor(borderStrong)
		}
		toggle.Children(func() {
			ui.Text(c, "STATS").
				FontSize(10).
				FontWeight(700).
				LetterSpacing(1.2).
				TextColor(inkMuted).
				SingleLine()
		})
		if toggle.Clicked() {
			a.showStreamStats = true
		}
		return
	}

	var parts []string
	if a.activeQuality != "" {
		parts = append(parts, a.activeQuality)
	}
	if a.playerStarting && a.attemptTotal > 0 {
		parts = append(parts, fmt.Sprintf("Attempt %d/%d", a.attemptIdx, a.attemptTotal))
	} else if a.sources != nil && a.activeQuality != "" {
		if num, tot := a.sources.ServerNumber(a.activeQuality, a.activeCand.Key); num > 0 && tot > 1 {
			parts = append(parts, fmt.Sprintf("S%d/%d", num, tot))
		}
	}

	pct := 0.0
	if hasStats {
		pct = streamProgressPercent(st)
		if st.DownloadRate > 0 {
			parts = append(parts, formatRate(st.DownloadRate))
		}
		if st.DownloadedBytes > 0 {
			if st.FileLength > 0 {
				parts = append(parts, fmt.Sprintf("%s (%.1f%%)", formatBytes(st.DownloadedBytes), pct))
			} else {
				parts = append(parts, formatBytes(st.DownloadedBytes))
			}
		} else if st.State == "metadata" {
			parts = append(parts, "Connecting…")
		}
	}

	if len(parts) == 0 {
		return
	}

	pill := ui.ButtonBase(c.Key("pl-stats-pill")).
		Background(ui.RGBA(10, 10, 10, 0.78)).
		Border(1, borderHairline).
		Radius(cardRadius).
		Clip().
		Shrink(0).
		Cursor(ui.CursorPointer).
		Label("Hide stream stats")
	if pill.Hovered() && !a.playerStarting {
		pill.BorderColor(borderStrong)
	}
	pill.Children(func() {
		ui.Column(c).Children(func() {
			ui.Box(c).Padding(5, 10).Children(func() {
				ui.Text(c, strings.Join(parts, " · ")).
					FontSize(11).
					FontWeight(600).
					TextColor(inkSecondary).
					FontFeatures("tnum").
					SingleLine()
			})
			// Thin 2px stream download progress bar along the bottom edge
			if hasStats && st.FileLength > 0 {
				filled := float32(pct)
				rest := float32(100.0 - pct)
				ui.Row(c).FillWidth().Height(2).Background(ui.RGBA(255, 255, 255, 0.12)).Children(func() {
					if filled > 0 {
						ui.Box(c).Height(2).Grow(filled).Background(inkPrimary)
					}
					if rest > 0 {
						ui.Box(c).Height(2).Grow(rest)
					}
				})
			}
		})
	})
	if pill.Clicked() && !a.playerStarting {
		a.showStreamStats = false
	}
}

func (a *App) viewServerPanel(c *ui.Context) {
	var cands []sourceCandidate
	if a.sources != nil && a.activeQuality != "" {
		cands = a.sources.CandidatesForQuality(a.activeQuality)
	}
	open := a.showServerMenu && len(cands) > 0

	playerPopupFrame(c, "srv-popup", open, 96, 224, 320, func() {
		if playerPopupHeader(c, "srv-close", "Servers · "+a.activeQuality) {
			a.showServerMenu = false
		}

		ui.Scroll(c.Key("srv-scroll")).MaxHeight(250).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				for i, cand := range cands {
					item := cand
					num := i + 1
					active := item.Key == a.activeCand.Key
					failed := a.sources.IsFailed(item.Key)

					b := ui.ButtonBase(c.Key(fmt.Sprintf("srv-%d", num))).
						FillWidth().
						Justify(ui.SpaceBetween).
						AlignItems(ui.Center).
						Padding(7, 10).
						Radius(cardRadius).
						Cursor(ui.CursorPointer)
					bgTarget := ui.Transparent
					bdTarget := ui.Transparent
					if active {
						bgTarget = bgSurfaceRaised
						bdTarget = inkPrimary
					} else if b.Hovered() {
						bgTarget = bgSurfaceHover
						bdTarget = borderHairline
					}
					b.
						Background(bgTarget).
						Border(1, bdTarget).
						Children(func() {
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								labelCol := inkPrimary
								if failed && !active {
									labelCol = inkMuted
								}
								ui.Text(c, fmt.Sprintf("Server %d", num)).
									FontSize(12).FontWeight(600).TextColor(labelCol).FontFeatures("tnum")
								if item.Magnet.Size > 0 {
									ui.Text(c, formatBytes(int64(item.Magnet.Size))).
										FontSize(10.5).TextColor(inkMuted).FontFeatures("tnum")
								}
							})
							switch {
							case active:
								ui.Text(c, "✓").FontSize(12).FontWeight(700).TextColor(accentGold)
							case failed:
								ui.Text(c, "Retry").FontSize(10.5).TextColor(inkMuted)
							}
						})
					if b.Clicked() {
						a.switchServer(item)
					}
				}
			})
		})
	})
}

func (a *App) viewQualityPanel(c *ui.Context) {
	var qualities []string
	if a.sources != nil {
		qualities = a.sources.AvailableQualities()
	}
	open := a.showQualityMenu && len(qualities) > 0

	playerPopupFrame(c, "qual-popup", open, 22, 172, 260, func() {
		if playerPopupHeader(c, "qual-close", "Quality") {
			a.showQualityMenu = false
		}
		for _, q := range qualities {
			qual := q
			active := qual == a.activeQuality
			b := ui.ButtonBase(c.Key("qual-"+qual)).
				FillWidth().
				Justify(ui.SpaceBetween).
				AlignItems(ui.Center).
				Padding(8, 10).
				Radius(cardRadius).
				Cursor(ui.CursorPointer)
			bgTarget := ui.Transparent
			bdTarget := ui.Transparent
			if active {
				bgTarget = bgSurfaceRaised
				bdTarget = inkPrimary
			} else if b.Hovered() {
				bgTarget = bgSurfaceHover
				bdTarget = borderHairline
			}
			b.
				Background(bgTarget).
				Border(1, bdTarget).
				Children(func() {
					ui.Text(c, qual).FontSize(12.5).FontWeight(600).TextColor(inkPrimary)
					if active {
						ui.Text(c, "✓").FontSize(12).FontWeight(700).TextColor(accentGold)
					}
				})
			if b.Clicked() {
				a.switchQuality(qual)
			}
		}
	})
}

func (a *App) viewSpeedPanel(c *ui.Context) {
	cur := a.playbackRate
	if cur <= 0 {
		cur = 1.0
	}
	playerPopupFrame(c, "spd-popup", a.showSpeedMenu, 140, 260, 220, func() {
		if playerPopupHeader(c, "spd-close", "Speed") {
			a.showSpeedMenu = false
		}

		ui.Grid(c).Columns(5).Gap(4).FillWidth().Children(func() {
			for _, r := range playbackRatePresets {
				rate := r
				label := formatRateLabel(rate)
				active := math.Abs(cur-rate) < 0.01
				b := ui.ButtonBase(c.Key("spd-" + label)).
					Height(30).
					Justify(ui.Center).
					AlignItems(ui.Center).
					Radius(cardRadius).
					Cursor(ui.CursorPointer)
				bgTarget := ui.Transparent
				bdTarget := borderHairline
				if active {
					bgTarget = ctaBg
					bdTarget = ctaBg
				} else if b.Hovered() {
					bgTarget = bgSurfaceHover
					bdTarget = borderStrong
				}
				b.
					Background(bgTarget).
					Border(1, bdTarget).
					Children(func() {
						fg := inkSecondary
						if active {
							fg = ctaInk
						} else if b.Hovered() {
							fg = inkPrimary
						}
						ui.Text(c, label).
							FontSize(10.5).
							FontWeight(700).
							TextColor(fg).
							FontFeatures("tnum").
							SingleLine()
					})
				if b.Clicked() {
					a.setPlaybackRate(rate)
				}
			}
		})

		ui.Column(c).Gap(4).PaddingTop(6).BorderWidth(1, 0, 0, 0).BorderColor(borderHairline).Children(func() {
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Fine").FontSize(10.5).FontWeight(600).TextColor(inkMuted)
				ui.Text(c, formatRateLabel(cur)).FontSize(11).FontWeight(700).TextColor(inkPrimary).FontFeatures("tnum")
			})
			rateVal := cur
			if ui.Slider(c.Key("spd-slider"), &rateVal, 0.25, 5.0).FillWidth().Label("Playback speed").Changed() {
				a.setPlaybackRate(rateVal)
			}
		})
	})
}

func episodeStillThumb(c *ui.Context, stillPath, epLabel string, pct float64, showProgress bool) {
	ui.Box(c).
		Size(88, 50).
		Background(bgObsidian).
		Border(1, borderHairline).
		Radius(cardRadius).
		Clip().
		Shrink(0).
		Children(func() {
			if u := api.BackdropURL(stillPath, "w300"); u != "" {
				netimage.Image(c, u, netimage.Options{
					Placeholder: bgObsidian,
					Fit:         ui.Cover,
					MaxSide:     200,
					NoFade:      true,
				}).Fill()
			} else {
				ui.Box(c).Fill().Center().Background(bgObsidian).Children(func() {
					ui.Text(c, epLabel).
						FontSize(12).
						FontWeight(700).
						TextColor(inkMuted).
						FontFeatures("tnum").
						SingleLine()
				})
			}

			if showProgress && pct > 0 {
				p := min(max(pct, 0), 100)
				barCol := accentGold
				if p >= 100 {
					barCol = accentGreen
				}
				ui.Row(c).
					Absolute().Bottom(0).Left(0).Right(0).
					Height(2).
					Background(ui.RGBA(0, 0, 0, 0.60)).
					Children(func() {
						ui.Box(c).Height(2).Grow(float32(p)).Background(barCol)
						if p < 100 {
							ui.Box(c).Height(2).Grow(float32(100 - p))
						}
					})
			}
		})
}

func (a *App) viewEpisodeSidebar(c *ui.Context) {
	a.ensureEpisodeMetadata()

	// Always mount the sidebar wrapper with a stable key so mygo preserves
	// slide/fade animation state seamlessly across open and close.
	drawer := ui.Column(c.Key("ep-sidebar-wrap")).
		Absolute().Top(68).Bottom(86).Right(0).
		Width(350)
	slide := drawer.AnimateTo("slide", boolToFloat(a.showEpisodeSidebar), ui.Animation{
		Duration: 220 * time.Millisecond,
		Ease:     ui.EaseOut,
	})

	// Smoothly animate the right-edge "<" handle in reverse as the drawer slides in.
	_, winH := c.Size()
	top := max(float32(80), (winH-72)/2)
	handle := ui.ButtonBase(c.Key("ep-sidebar-open")).
		Absolute().Right(0).Top(top).
		Size(28, 72).
		BorderWidth(1, 0, 1, 1).
		BorderColor(borderStrong).
		Radius(cardRadius).
		Justify(ui.Center).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Translate(slide*36, 0).
		Opacity(1 - slide).
		IgnoreInput(a.showEpisodeSidebar || slide > 0.5).
		Label("Show episodes")
	handleBg := ui.RGBA(10, 10, 10, 0.88)
	if handle.Hovered() && !a.showEpisodeSidebar {
		handleBg = bgSurfaceHover
		handle.BorderColor(inkPrimary)
	}
	handle.Background(handleBg).Children(func() {
		ui.Icon(c, iconChevronLeftSVG).FontSize(14).TextColor(inkPrimary)
	})
	if handle.Clicked() && !a.showEpisodeSidebar {
		a.showEpisodeSidebar = true
		a.closePlayerMenus()
	}

	drawer.Translate((1-slide)*360, 0).Opacity(slide)
	if !a.showEpisodeSidebar && slide <= 0.02 {
		drawer.IgnoreInput(true).PassThrough()
		return
	}

	var batchEps []streamer.BatchEpisode
	if a.playerBatchMode && a.engine != nil {
		if sess := a.engine.Active(); sess != nil {
			batchEps = sess.BatchEpisodes(a.playerSeason)
		}
	}

	tmdbByNum := make(map[int]api.Episode, len(a.playerEpisodes))
	for _, ep := range a.playerEpisodes {
		tmdbByNum[ep.EpisodeNumber] = ep
	}

	drawer.
		IgnoreInput(!a.showEpisodeSidebar).
		Padding(12).
		Gap(10).
		Background(ui.RGBA(10, 10, 10, 0.96)).
		BorderWidth(0, 0, 0, 1).
		BorderColor(borderStrong).
		Children(func() {
			// Header row: > collapse + Season N + optional BATCH badge
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).
				PaddingBottom(10).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
				Children(func() {
					collapse := ui.ButtonBase(c.Key("ep-sidebar-close")).
						Size(26, 26).
						Radius(cardRadius).
						Border(1, borderHairline).
						Justify(ui.Center).
						AlignItems(ui.Center).
						Cursor(ui.CursorPointer).
						Label("Hide episodes")
					if collapse.Hovered() {
						collapse.Background(bgSurfaceHover).BorderColor(borderStrong)
					}
					collapse.Children(func() {
						ui.Icon(c, iconChevronRightSVG).FontSize(13).TextColor(inkPrimary)
					})
					if collapse.Clicked() {
						a.showEpisodeSidebar = false
					}

					ui.Textf(c, "Season %d", max(a.playerSeason, 1)).
						FontSize(12.5).
						FontWeight(700).
						LetterSpacing(0.4).
						TextColor(inkPrimary).
						Grow(1).
						SingleLine()

					if a.playerBatchMode {
						tagBadge(c, "Batch", ui.RGBA(255, 255, 255, 0.08), inkSecondary, borderStrong)
					}
				})

			ui.Scroll(c.Key("ep-sidebar-scroll")).Grow(1).FillWidth().TrackScroll(&a.epSidebarScroll).Children(func() {
				ui.Column(c).FillWidth().Gap(6).Children(func() {
					if len(batchEps) > 0 {
						for _, item := range batchEps {
							be := item
							meta := tmdbByNum[be.Episode]
							active := be.Episode > 0 && be.Episode == a.playerEpisode
							watched := be.Complete() || (be.Episode > 0 && a.isEpisodeWatched(a.playerMediaID, a.playerSeason, be.Episode))
							epTitle := be.FileName
							if strings.TrimSpace(meta.Name) != "" {
								epTitle = meta.Name
							}
							epLabel := "—"
							if be.Episode > 0 {
								epLabel = fmt.Sprintf("%02d", be.Episode)
							}

							row := ui.ButtonBase(c.Key(fmt.Sprintf("sb-batch-%d", be.FileIndex))).
								FillWidth().
								Padding(7, 8).
								Gap(10).
								AlignItems(ui.Center).
								Radius(cardRadius).
								Cursor(ui.CursorPointer)
							bgTarget := ui.RGBA(20, 20, 20, 0.62)
							bdTarget := borderHairline
							if active {
								bgTarget = bgSurfaceRaised
								bdTarget = inkPrimary
							} else if row.Hovered() {
								bgTarget = bgSurfaceHover
								bdTarget = borderStrong
							}
							row.
								Background(bgTarget).
								Border(1, bdTarget).
								Children(func() {
									episodeStillThumb(c, meta.StillPath, epLabel, be.Percent, true)
									ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
										ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(6).Children(func() {
											numCol := inkMuted
											if active {
												numCol = accentGold
											}
											ui.Text(c, epLabel).
												FontSize(10.5).
												FontWeight(700).
												TextColor(numCol).
												FontFeatures("tnum").
												Shrink(0)
											switch {
											case watched:
												tagBadge(c, "Watched", accentGreen.Alpha(0.16), accentGreen, accentGreen.Alpha(0.45))
											case be.Percent > 0:
												ui.Textf(c, "%.0f%%", be.Percent).
													FontSize(10).
													FontWeight(600).
													TextColor(accentGold).
													FontFeatures("tnum").
													Shrink(0)
											}
										})
										ui.Text(c, epTitle).
											FontSize(12).
											FontWeight(600).
											LineHeight(1.25).
											TextColor(inkPrimary).
											MaxLines(2).
											Ellipsis("…")
									})
								})
							if row.Clicked() {
								a.switchBatchEpisode(be)
							}
						}
						return
					}

					if len(a.playerEpisodes) == 0 {
						ui.Text(c, "No episodes available.").FontSize(12).TextColor(inkMuted).Padding(8, 6)
						return
					}
					for _, episode := range a.playerEpisodes {
						ep := episode
						active := ep.EpisodeNumber == a.playerEpisode
						watched := a.isEpisodeWatched(a.playerMediaID, a.playerSeason, ep.EpisodeNumber)
						epLabel := fmt.Sprintf("%02d", ep.EpisodeNumber)

						row := ui.ButtonBase(c.Key(fmt.Sprintf("sb-ep-%d", ep.EpisodeNumber))).
							FillWidth().
							Padding(7, 8).
							Gap(10).
							AlignItems(ui.Center).
							Radius(cardRadius).
							Cursor(ui.CursorPointer)
						bgTarget := ui.RGBA(20, 20, 20, 0.62)
						bdTarget := borderHairline
						if active {
							bgTarget = bgSurfaceRaised
							bdTarget = inkPrimary
						} else if row.Hovered() {
							bgTarget = bgSurfaceHover
							bdTarget = borderStrong
						}
						row.
							Background(bgTarget).
							Border(1, bdTarget).
							Children(func() {
								episodeStillThumb(c, ep.StillPath, epLabel, 0, false)
								ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
									ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(6).Children(func() {
										numCol := inkMuted
										if active {
											numCol = accentGold
										}
										ui.Text(c, epLabel).
											FontSize(10.5).
											FontWeight(700).
											TextColor(numCol).
											FontFeatures("tnum").
											Shrink(0)
										if watched {
											tagBadge(c, "Watched", accentGreen.Alpha(0.16), accentGreen, accentGreen.Alpha(0.45))
										}
									})
									ui.Text(c, ep.Name).
										FontSize(12).
										FontWeight(600).
										LineHeight(1.25).
										TextColor(inkPrimary).
										MaxLines(2).
										Ellipsis("…")
								})
							})
						if row.Clicked() {
							a.playEpisodeFromSidebar(ep)
						}
					}
				})
			})
		})
}

func subControlBtn(c *ui.Context, key, label string, active, grow bool) bool {
	b := ui.ButtonBase(c.Key(key)).
		Height(26).
		Padding(0, 6).
		Justify(ui.Center).
		AlignItems(ui.Center).
		Radius(cardRadius).
		Cursor(ui.CursorPointer)
	if grow {
		b.Grow(1).MinWidth(0)
	} else {
		b.MinWidth(36).Shrink(0)
	}
	targetBg := ui.Transparent
	targetBorder := borderHairline
	targetFg := inkSecondary
	if active {
		targetBg = ctaBg
		targetBorder = ctaBg
		targetFg = ctaInk
	} else if b.Hovered() {
		targetBg = ui.RGBA(245, 245, 245, 0.08)
		targetBorder = borderStrong
		targetFg = inkPrimary
	}
	b.Background(targetBg).Border(1, targetBorder).Children(func() {
		ui.Text(c, label).
			FontSize(10.5).
			FontWeight(600).
			LetterSpacing(0.2).
			TextColor(targetFg).
			FontFeatures("tnum").
			SingleLine()
	})
	return b.Clicked()
}

func (a *App) viewSubtitlesPanel(c *ui.Context) {
	playerPopupFrame(c, "sub-popup", a.showSubMenu, 180, 320, 440, func() {
		if playerPopupHeader(c, "sub-close", "Subtitles") {
			a.showSubMenu = false
		}

		// Browse local subtitle file
		loadBtn := ui.ButtonBase(c.Key("sub-load-file")).
			FillWidth().
			Justify(ui.Center).
			AlignItems(ui.Center).
			Padding(7, 10).
			Radius(cardRadius).
			Border(1, borderStrong).
			Cursor(ui.CursorPointer)
		loadBg := bgSurface
		if loadBtn.Hovered() {
			loadBg = bgSurfaceHover
			loadBtn.BorderColor(inkPrimary)
		}
		loadBtn.Background(loadBg).
			Children(func() {
				ui.Text(c, "Load File…").FontSize(11.5).FontWeight(700).TextColor(inkPrimary).SingleLine()
			})
		if loadBtn.Clicked() {
			a.openSubtitleFilePicker()
		}

		if a.subLoading {
			ui.Row(c).Gap(8).Padding(6, 8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "Loading…").FontSize(12).TextColor(inkSecondary)
			})
		} else {
			ui.Scroll(c.Key("sub-scroll")).MaxHeight(190).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Gap(4).Children(func() {
					offBtn := ui.ButtonBase(c.Key("sub-off")).
						FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).
						Padding(7, 10).Radius(cardRadius).Cursor(ui.CursorPointer)
					offBg := ui.Transparent
					offBd := ui.Transparent
					if a.subIdx == -1 {
						offBg = bgSurfaceRaised
						offBd = inkPrimary
					} else if offBtn.Hovered() {
						offBg = bgSurfaceHover
						offBd = borderHairline
					}
					offBtn.
						Background(offBg).
						Border(1, offBd).
						Children(func() {
							ui.Text(c, "Off").FontSize(12).FontWeight(600).TextColor(inkPrimary)
							if a.subIdx == -1 {
								ui.Text(c, "✓").FontSize(12).FontWeight(700).TextColor(accentGold)
							}
						})
					if offBtn.Clicked() {
						a.selectSubtitle(-1)
					}

					if a.customSubName != "" {
						custBtn := ui.ButtonBase(c.Key("sub-custom")).
							FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).
							Padding(7, 10).Radius(cardRadius).Cursor(ui.CursorPointer)
						custBg := ui.Transparent
						custBd := ui.Transparent
						if a.subIdx == -2 {
							custBg = bgSurfaceRaised
							custBd = inkPrimary
						} else if custBtn.Hovered() {
							custBg = bgSurfaceHover
							custBd = borderHairline
						}
						custBtn.
							Background(custBg).
							Border(1, custBd).
							Children(func() {
								ui.Text(c, a.customSubName).FontSize(12).FontWeight(600).TextColor(inkPrimary).SingleLine().Ellipsis("…").Grow(1)
								if a.subIdx == -2 {
									ui.Text(c, "✓").FontSize(12).FontWeight(700).TextColor(accentGold)
								}
							})
						if custBtn.Clicked() {
							a.subIdx = -2
							a.showSubMenu = false
						}
					}

					if len(a.subtitles) == 0 && a.customSubName == "" {
						ui.Text(c, "None available").FontSize(12).TextColor(inkMuted).Padding(8, 10)
					}
					for i, sub := range a.subtitles {
						idx := i
						lbl := sub.Label
						if lbl == "" {
							lbl = sub.Display
						}
						if lbl == "" {
							lbl = strings.ToUpper(sub.Language)
						}
						b := ui.ButtonBase(c.Key(fmt.Sprintf("sub-%d", idx))).
							FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).
							Padding(7, 10).Radius(cardRadius).Cursor(ui.CursorPointer)
						bgTarget := ui.Transparent
						bdTarget := ui.Transparent
						if a.subIdx == idx {
							bgTarget = bgSurfaceRaised
							bdTarget = inkPrimary
						} else if b.Hovered() {
							bgTarget = bgSurfaceHover
							bdTarget = borderHairline
						}
						b.
							Background(bgTarget).
							Border(1, bdTarget).
							Children(func() {
								ui.Text(c, lbl).FontSize(12).TextColor(inkPrimary).SingleLine().Ellipsis("…").Grow(1)
								if a.subIdx == idx {
									ui.Text(c, "✓").FontSize(12).FontWeight(700).TextColor(accentGold)
								}
							})
						if b.Clicked() {
							a.selectSubtitle(idx)
						}
					}
				})
			})
		}

		// Compact Subtitle Adjustments (Sync / Size / Pos)
		ui.Column(c).
			FillWidth().
			Gap(7).
			PaddingTop(8).
			BorderWidth(1, 0, 0, 0).
			BorderColor(borderHairline).
			Children(func() {
				// Sync offset row
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Sync").Width(36).Shrink(0).FontSize(10.5).FontWeight(700).TextColor(inkMuted)
					ui.Row(c).Grow(1).MinWidth(0).Gap(4).AlignItems(ui.Center).Children(func() {
						if subControlBtn(c, "sub-sync-m5", "−0.5s", false, true) {
							a.subOffset -= 500 * time.Millisecond
						}
						if subControlBtn(c, "sub-sync-m1", "−0.1s", false, true) {
							a.subOffset -= 100 * time.Millisecond
						}
						if subControlBtn(c, "sub-sync-reset", formatSubOffset(a.subOffset), a.subOffset != 0, true) {
							a.subOffset = 0
						}
						if subControlBtn(c, "sub-sync-p1", "+0.1s", false, true) {
							a.subOffset += 100 * time.Millisecond
						}
						if subControlBtn(c, "sub-sync-p5", "+0.5s", false, true) {
							a.subOffset += 500 * time.Millisecond
						}
					})
				})

				// Font size presets
				curSize := a.subFontSize
				if curSize <= 0 {
					curSize = 20
				}
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Size").Width(36).Shrink(0).FontSize(10.5).FontWeight(700).TextColor(inkMuted)
					ui.Row(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
						sizes := []struct {
							label string
							val   float32
						}{
							{"S", 16},
							{"M", 20},
							{"L", 26},
							{"XL", 32},
						}
						for _, s := range sizes {
							if subControlBtn(c, "sub-size-"+s.label, s.label, curSize == s.val, true) {
								a.subFontSize = s.val
							}
						}
					})
				})

				// Vertical position presets
				curBot := a.subBottom
				if curBot <= 0 {
					curBot = 108
				}
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Pos").Width(36).Shrink(0).FontSize(10.5).FontWeight(700).TextColor(inkMuted)
					ui.Row(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
						positions := []struct {
							label string
							val   float32
						}{
							{"Low", 82},
							{"Mid", 108},
							{"High", 154},
						}
						for _, pos := range positions {
							if subControlBtn(c, "sub-pos-"+pos.label, pos.label, curBot == pos.val, true) {
								a.subBottom = pos.val
							}
						}
					})
				})
			})
	})
}

func (a *App) viewPlayerBottomBar(c *ui.Context, show bool) {
	p := a.player
	curPos := a.remuxOffset + p.Position()
	dur := p.Duration()
	if dur <= 0 {
		dur = a.playerKnownDur
	}
	if dur > 0 && a.remuxOffset > 0 && dur < curPos {
		dur = curPos
	}

	st, hasStats := a.activeStreamStats()
	bufPct := 0.0
	if hasStats && st.FileLength > 0 {
		bufPct = streamProgressPercent(st)
	}

	ui.Column(c.Key("pl-bottom-bar")).
		Absolute().Bottom(0).Left(0).Right(0).
		Padding(20, 22, 14, 22).
		Gap(8).
		IgnoreInput(!show).
		AnimatePose(ui.Pose{Fade: boolToFloat(!show)}, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}).
		LinearGradient(ui.LinearGradient{
			Angle: 180,
			Stops: []ui.GradientStop{
				{Color: ui.RGBA(0, 0, 0, 0.0), At: 0},
				{Color: ui.RGBA(0, 0, 0, 0.92), At: 1},
			},
		}).
		Children(func() {
			// Iconic Criterion Channel amber-gold full-width scrub bar
			posSec := curPos.Seconds()
			durSec := dur.Seconds()
			if durSec > 0 {
				maxDur := max(durSec, 0.001)
				scrub := ui.SliderBase(c.Key("pl-seek"), &posSec, 0, maxDur).
					FillWidth().
					Height(18).
					PaddingX(6).
					Cursor(ui.CursorPointer).
					Label("Seek")
				hovered := scrub.Hovered()
				knobScale := scrub.AnimateTo("knob", boolToFloat(hovered), ui.Animation{
					Duration: 140 * time.Millisecond,
					Ease:     ui.EaseOut,
				})
				frac := float32(math.Min(math.Max(posSec/maxDur, 0), 1))
				bufFrac := float32(math.Min(math.Max(bufPct/100.0, 0), 1))
				scrub.Draw(func(painter *ui.Painter, r ui.Rect) {
					trackX := r.X + 6
					trackW := r.W - 12
					if trackW <= 0 {
						return
					}
					trackH := float32(3) + 1.5*knobScale
					trackY := r.Y + (r.H-trackH)/2
					painter.Fill(ui.Rect{X: trackX, Y: trackY, W: trackW, H: trackH}, ui.RGBA(255, 255, 255, 0.16), trackH/2)
					if bufFrac > 0 {
						painter.Fill(ui.Rect{X: trackX, Y: trackY, W: trackW * bufFrac, H: trackH}, ui.RGBA(255, 255, 255, 0.28), trackH/2)
					}
					playedW := trackW * frac
					if playedW > 0 {
						painter.Fill(ui.Rect{X: trackX, Y: trackY, W: playedW, H: trackH}, accentGold, trackH/2)
					}
					if knobScale > 0.02 || frac > 0 {
						thumbR := float32(4.0) + 2.5*knobScale
						cx := trackX + playedW
						cy := r.Y + r.H/2
						painter.Fill(
							ui.Rect{X: cx - thumbR, Y: cy - thumbR, W: thumbR * 2, H: thumbR * 2},
							accentGold.Alpha(0.88+0.12*knobScale),
							thumbR,
						)
					}
				})
				if scrub.Changed() {
					target := time.Duration(posSec * float64(time.Second))
					a.resumePos = target
					if a.playerKey != "" {
						a.titleProgress[a.playerKey] = target
					}
					a.resetStallWatchdog()
					if !a.playerRemux {
						p.Seek(target)
					} else if a.engine != nil {
						if sess := a.engine.Active(); sess != nil {
							a.openStreamForSession(sess, true, target)
						}
					}
				}
			}

			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				// Play / Pause
				pp := ui.ButtonBase(c.Key("pl-pp")).
					Size(32, 30).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Play or Pause")
				ppBg := ui.Transparent
				if pp.Pressed() {
					ppBg = ui.RGBA(255, 255, 255, 0.22)
				} else if pp.Hovered() {
					ppBg = ui.RGBA(255, 255, 255, 0.12)
				}
				pp.Background(ppBg).
					Children(func() {
						if p.Playing() {
							ui.Icon(c, iconPauseSVG).FontSize(15).TextColor(inkPrimary)
						} else {
							ui.Icon(c, iconPlaySVG).FontSize(15).TextColor(inkPrimary)
						}
					})
				if pp.Clicked() {
					if p.Playing() {
						p.Pause()
					} else {
						p.Play()
					}
				}

				// Tabular cinema timecode
				timeText := formatDurationClock(curPos)
				if dur > 0 {
					timeText += " / " + formatDurationClock(dur)
				}
				ui.Text(c, timeText).
					FontSize(11.5).
					FontWeight(600).
					TextColor(inkSecondary).
					FontFeatures("tnum").
					SingleLine()

				// Mute + sleek Criterion Volume slider
				muteBtn := ui.ButtonBase(c.Key("pl-mute")).
					Size(28, 28).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Mute")
				muteBg := ui.Transparent
				if muteBtn.Hovered() {
					muteBg = ui.RGBA(255, 255, 255, 0.12)
				}
				muteBtn.Background(muteBg).
					Children(func() {
						if p.Muted() {
							ui.Icon(c, iconMuteSVG).FontSize(14).TextColor(accentRed)
						} else {
							ui.Icon(c, iconVolumeSVG).FontSize(14).TextColor(inkSecondary)
						}
					})
				if muteBtn.Clicked() {
					p.SetMuted(!p.Muted())
				}

				vol := p.Volume()
				volSlider := ui.SliderBase(c.Key("pl-vol"), &vol, 0, 1).
					Width(84).
					Height(18).
					PaddingX(4).
					Cursor(ui.CursorPointer).
					Label("Volume")
				volFrac := float32(math.Min(math.Max(vol, 0), 1))
				if p.Muted() {
					volFrac = 0
				}
				volSlider.Draw(func(painter *ui.Painter, r ui.Rect) {
					tx := r.X + 4
					tw := r.W - 8
					if tw <= 0 {
						return
					}
					th := float32(2.5)
					ty := r.Y + (r.H-th)/2
					painter.Fill(ui.Rect{X: tx, Y: ty, W: tw, H: th}, ui.RGBA(255, 255, 255, 0.20), th/2)
					if volFrac > 0 {
						painter.Fill(ui.Rect{X: tx, Y: ty, W: tw * volFrac, H: th}, inkPrimary, th/2)
					}
					tr := float32(4.0)
					cx := tx + tw*volFrac
					cy := r.Y + r.H/2
					painter.Fill(ui.Rect{X: cx - tr, Y: cy - tr, W: tr * 2, H: tr * 2}, inkPrimary, tr)
				})
				if volSlider.Changed() {
					p.SetVolume(vol)
					if vol > 0 && p.Muted() {
						p.SetMuted(false)
					}
				}

				ui.Spacer(c)

				// CC Subtitles button
				ccLabel := "CC"
				if a.subIdx == -2 && a.customSubName != "" {
					ccLabel = "CC · FILE"
				} else if a.subIdx >= 0 && a.subIdx < len(a.subtitles) {
					ccLabel = "CC · " + strings.ToUpper(a.subtitles[a.subIdx].Language)
				}
				if playerGhostBtn(c, "pl-subs", ccLabel, a.showSubMenu || a.subIdx >= 0 || a.subIdx == -2) {
					a.showSubMenu = !a.showSubMenu
					a.showSpeedMenu = false
					a.showServerMenu = false
					a.showQualityMenu = false
					a.showEpisodeSidebar = false
				}

				// Playback Speed button (0.25x -> 5x)
				spdLabel := formatRateLabel(a.playbackRate)
				spdActive := a.showSpeedMenu || (a.playbackRate > 0 && math.Abs(a.playbackRate-1.0) > 0.001)
				if playerGhostBtn(c, "pl-speed", spdLabel, spdActive) {
					a.showSpeedMenu = !a.showSpeedMenu
					a.showSubMenu = false
					a.showServerMenu = false
					a.showQualityMenu = false
					a.showEpisodeSidebar = false
				}

				// Server switcher within the same quality
				if a.sources != nil && a.activeQuality != "" {
					if num, tot := a.sources.ServerNumber(a.activeQuality, a.activeCand.Key); tot > 0 {
						srvLabel := fmt.Sprintf("Server %d/%d", max(num, 1), tot)
						if playerGhostBtn(c, "pl-server", srvLabel, a.showServerMenu) {
							a.showServerMenu = !a.showServerMenu
							a.showSubMenu = false
							a.showSpeedMenu = false
							a.showQualityMenu = false
							a.showEpisodeSidebar = false
						}
					}
				}

				// Quality selector button
				if a.sources != nil && len(a.sources.AvailableQualities()) > 0 {
					qLabel := a.activeQuality
					if qLabel == "" {
						qLabel = "AUTO"
					}
					if playerGhostBtn(c, "pl-quality", qLabel, a.showQualityMenu) {
						a.showQualityMenu = !a.showQualityMenu
						a.showServerMenu = false
						a.showSpeedMenu = false
						a.showSubMenu = false
						a.showEpisodeSidebar = false
					}
				}

				// Fullscreen
				fsBtn := ui.ButtonBase(c.Key("pl-fs")).
					Size(28, 28).
					Radius(cardRadius).
					Cursor(ui.CursorPointer).
					Label("Fullscreen")
				fsBg := ui.Transparent
				if fsBtn.Hovered() {
					fsBg = ui.RGBA(255, 255, 255, 0.12)
				}
				fsBtn.Background(fsBg).
					Children(func() {
						ui.Icon(c, iconFullSVG).FontSize(14).TextColor(inkPrimary)
					})
				if fsBtn.Clicked() && a.win != nil {
					a.win.SetFullScreen(!a.win.IsFullScreen())
				}
			})
		})
}
