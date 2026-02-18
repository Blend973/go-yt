package ui

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	gompd "github.com/fhs/gompd/v2/mpd"
	"github.com/gdamore/tcell/v2"

	"github.com/user/go-yt/internal/mpd"
	"github.com/user/go-yt/internal/youtube"
)

type focusArea int

const (
	focusSearch focusArea = iota
	focusResults
	focusPlaylist
)

type autoplayMode int

const (
	autoplayOff autoplayMode = iota
	autoplayResults
	autoplayRelated
)

const (
	resultsSourceSearch  = "search"
	resultsSourceRelated = "related"
	maxStateStreamIndex  = 512
)

type Config struct {
	MPDAddr     string
	MPDPassword string
}

const defaultSeekCoalesceWindow = 140 * time.Millisecond

type App struct {
	cfg Config

	screen  tcell.Screen
	termCh  chan tcell.Event
	appCh   chan any
	ctx     context.Context
	cancel  context.CancelFunc
	running bool

	yt          *youtube.Service
	resolver    *youtube.StreamResolver
	mpd         *mpd.Client
	seekReqCh   chan int
	seekWindow  time.Duration
	seekCommand func(int) error

	query         string
	focus         focusArea
	results       []youtube.Video
	resultsSource string
	resultSel     int
	resultOff     int
	playlist      []youtube.Video
	playSel       int
	playOff       int
	autoplay      autoplayMode
	lastPlayed    *youtube.Video
	history       map[string]struct{}
	state         appState
	currentSong   string

	streamTitleByURL map[string]string
	streamVideoByURL map[string]youtube.Video
	autoplayQueued   map[string]struct{}
	autoplayQueueMu  sync.Mutex

	mpdState               string
	mpdVolume              int
	mpdElapsedSec          int
	mpdDurationSec         int
	ops                    int
	spinIdx                int
	manualStopArmed        bool
	startupAutoplayChecked bool

	searchToken int
	pendingG    bool

	styles styles

	relatedForAutoplayFn func(context.Context, string, int) ([]youtube.Video, error)
}

type styles struct {
	bg         tcell.Style
	panel      tcell.Style
	panelFocus tcell.Style
	text       tcell.Style
	title      tcell.Style
	accent     tcell.Style
	muted      tcell.Style
	selected   tcell.Style
}

type searchDone struct {
	token  int
	videos []youtube.Video
	err    error
}

type relatedDone struct {
	videos   []youtube.Video
	err      error
	autoplay bool
}

type playDone struct {
	video     youtube.Video
	streamURL string
	err       error
}

type autoplayEnqueued struct {
	video     youtube.Video
	streamURL string
}

type trackEnded struct{}

type mpdStateEvent struct {
	state       string
	volume      int
	elapsedSec  int
	durationSec int
	song        string
	songFile    string
	err         error
}

func New(cfg Config) *App {
	if cfg.MPDAddr == "" {
		cfg.MPDAddr = "127.0.0.1:6600"
	}
	state := loadAppState()
	autoplay := autoplayRelated
	if mode, ok := parseAutoplayMode(state.Autoplay); ok {
		autoplay = mode
	}
	streamTitles := make(map[string]string)
	streamVideos := make(map[string]youtube.Video)
	if state.LastStreamURL != "" && state.LastTitle != "" {
		streamTitles[state.LastStreamURL] = state.LastTitle
		if lastID := strings.TrimSpace(state.LastVideoID); lastID != "" {
			streamVideos[state.LastStreamURL] = youtube.Video{
				ID:    lastID,
				Title: state.LastTitle,
			}
		}
	}
	for _, entry := range state.StreamIndex {
		u := strings.TrimSpace(entry.URL)
		if u == "" {
			continue
		}
		v := entry.Video
		if strings.TrimSpace(v.ID) == "" {
			continue
		}
		streamVideos[u] = v
		if title := strings.TrimSpace(v.Title); title != "" {
			streamTitles[u] = title
		}
	}
	results := append([]youtube.Video(nil), state.Results...)
	resultsSource := strings.TrimSpace(state.ResultsSource)
	switch resultsSource {
	case resultsSourceSearch, resultsSourceRelated:
	default:
		resultsSource = ""
	}
	ytSvc := youtube.NewService()
	return &App{
		cfg:              cfg,
		yt:               ytSvc,
		resolver:         youtube.NewStreamResolver(),
		mpd:              mpd.New(cfg.MPDAddr, cfg.MPDPassword),
		seekReqCh:        make(chan int, 128),
		seekWindow:       defaultSeekCoalesceWindow,
		termCh:           make(chan tcell.Event, 64),
		appCh:            make(chan any, 64),
		history:          make(map[string]struct{}),
		focus:            focusSearch,
		results:          results,
		resultsSource:    resultsSource,
		autoplay:         autoplay,
		mpdVolume:        -1,
		state:            state,
		streamTitleByURL: streamTitles,
		streamVideoByURL: streamVideos,
		autoplayQueued:   make(map[string]struct{}),
		relatedForAutoplayFn: func(ctx context.Context, videoID string, limit int) ([]youtube.Video, error) {
			return ytSvc.RelatedForAutoplay(ctx, videoID, limit)
		},
	}
}

func (a *App) Run() error {
	screen, err := tcell.NewScreen()
	if err != nil {
		return err
	}
	if err := screen.Init(); err != nil {
		return err
	}
	a.screen = screen
	a.setupStyles()
	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.running = true
	if a.seekCommand == nil {
		a.seekCommand = a.mpd.SeekRelative
	}

	go a.readTerminalEvents()
	go a.monitorMPD()
	go a.runSeekWorker()

	spinTicker := time.NewTicker(120 * time.Millisecond)
	defer spinTicker.Stop()

	for a.running {
		a.draw()

		select {
		case ev := <-a.termCh:
			a.handleTermEvent(ev)
		case ev := <-a.appCh:
			a.handleAppEvent(ev)
		case <-spinTicker.C:
			if a.ops > 0 {
				a.spinIdx = (a.spinIdx + 1) % len(spinnerFrames)
			}
		case <-a.ctx.Done():
			a.running = false
		}
	}

	a.cancel()
	a.state.Autoplay = a.autoplay.String()
	a.saveState()
	a.mpd.Close()
	a.screen.Fini()
	return nil
}

func (a *App) readTerminalEvents() {
	for {
		ev := a.screen.PollEvent()
		if ev == nil {
			continue
		}
		select {
		case a.termCh <- ev:
		case <-a.ctx.Done():
			return
		}
	}
}

func (a *App) monitorMPD() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	watcher, err := gompd.NewWatcher("tcp", a.cfg.MPDAddr, a.cfg.MPDPassword, "player", "mixer")
	if err == nil {
		defer watcher.Close()
	}

	prev := ""
	pushState := func() {
		status, err := a.mpd.Status()
		if err != nil {
			select {
			case a.appCh <- mpdStateEvent{err: err}:
			case <-a.ctx.Done():
			}
			return
		}
		state := status["state"]
		elapsedSec, durationSec, volume := parsePlaybackTelemetry(status)
		currentSong := ""
		songFile := ""
		if attrs, err := a.mpd.CurrentSong(); err == nil {
			currentSong = a.currentSongLabel(attrs)
			songFile = strings.TrimSpace(attrs["file"])
		}
		if prev == "play" && state == "stop" {
			select {
			case a.appCh <- trackEnded{}:
			case <-a.ctx.Done():
				return
			}
		}
		select {
		case a.appCh <- mpdStateEvent{
			state:       state,
			volume:      volume,
			elapsedSec:  elapsedSec,
			durationSec: durationSec,
			song:        currentSong,
			songFile:    songFile,
		}:
		case <-a.ctx.Done():
			return
		}
		prev = state
	}

	// Avoid waiting for the first tick before rendering and autoplay tracking.
	pushState()

	for {
		var eventCh <-chan string
		var errCh <-chan error
		if watcher != nil {
			eventCh = watcher.Event
			errCh = watcher.Error
		}

		select {
		case <-ticker.C:
			pushState()
		case <-eventCh:
			pushState()
		case <-errCh:
			// Fallback to ticker-only monitoring if watcher connection drops.
			watcher = nil
		case <-a.ctx.Done():
			return
		}
	}
}

func parsePlaybackTelemetry(status map[string]string) (elapsedSec, durationSec, volume int) {
	elapsedSec = parseMPDSeconds(status["elapsed"])
	durationSec = parseMPDSeconds(status["duration"])
	if elapsedSec < 0 || durationSec < 0 {
		if elapsed, duration, ok := parseMPDLegacyTime(status["time"]); ok {
			if elapsedSec < 0 {
				elapsedSec = elapsed
			}
			if durationSec < 0 {
				durationSec = duration
			}
		}
	}
	if elapsedSec < 0 {
		elapsedSec = 0
	}
	if durationSec < 0 {
		durationSec = 0
	}

	volume = -1
	if v, err := strconv.Atoi(status["volume"]); err == nil {
		volume = v
	}
	return elapsedSec, durationSec, volume
}

func parseMPDSeconds(raw string) int {
	if raw == "" {
		return -1
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return -1
	}
	if f < 0 {
		return -1
	}
	return int(f + 0.5)
}

func parseMPDLegacyTime(raw string) (elapsedSec, durationSec int, ok bool) {
	parts := strings.Split(raw, ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	elapsed, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	duration, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	return elapsed, duration, true
}

func (a *App) handleTermEvent(ev tcell.Event) {
	switch tev := ev.(type) {
	case *tcell.EventResize:
		a.screen.Sync()
	case *tcell.EventKey:
		a.handleKey(tev)
	}
}

func (a *App) handleKey(ev *tcell.EventKey) {
	if ev.Key() == tcell.KeyCtrlC {
		a.running = false
		return
	}
	if ev.Key() == tcell.KeyTAB {
		a.focus = (a.focus + 1) % 3
		a.pendingG = false
		return
	}

	// Search mode must behave like a normal text input, including spaces and letters
	// that are also used as global hotkeys in other panes.
	if a.focus == focusSearch {
		a.pendingG = false
		a.handleSearchKey(ev)
		return
	}

	if ev.Rune() == '/' {
		a.focus = focusSearch
		a.pendingG = false
		return
	}
	if ev.Rune() == 'q' {
		a.running = false
		return
	}

	switch ev.Rune() {
	case 'a':
		a.cycleAutoplayMode()
		return
	case ' ':
		a.togglePause()
		return
	case 's':
		state := ""
		if status, err := a.mpd.Status(); err == nil {
			state = status["state"]
		}
		if err := a.mpd.Stop(); err != nil {
			a.manualStopArmed = false
		} else {
			a.manualStopArmed = state == "play"
		}
		return
	case '[':
		a.seekBy(-5)
		return
	case ']':
		a.seekBy(5)
		return
	case '-', '_':
		a.adjustVolume(-5)
		return
	case '=', '+':
		a.adjustVolume(5)
		return
	case 'n':
		if a.autoplay == autoplayResults {
			a.playNextResult()
		} else {
			a.playNextPlaylist()
		}
		a.pendingG = false
		return
	case 'c':
		if a.focus == focusPlaylist {
			a.playlist = nil
			a.playSel = 0
			a.playOff = 0
		}
		a.pendingG = false
		return
	case 'h':
		if a.focus == focusPlaylist {
			a.focus = focusResults
		}
		a.pendingG = false
		return
	case 'l':
		if a.focus == focusResults {
			a.focus = focusPlaylist
		}
		a.pendingG = false
		return
	}

	switch a.focus {
	case focusResults:
		a.handleResultsKey(ev)
	case focusPlaylist:
		a.handlePlaylistKey(ev)
	}
}

func (a *App) handleSearchKey(ev *tcell.EventKey) {
	switch ev.Key() {
	case tcell.KeyEnter:
		a.startSearch()
	case tcell.KeyEsc:
		a.focus = focusResults
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if len(a.query) > 0 {
			a.query = a.query[:len(a.query)-1]
		}
	case tcell.KeyRune:
		a.query += string(ev.Rune())
	}
}

func (a *App) handleResultsKey(ev *tcell.EventKey) {
	stepDown := func() {
		if a.resultSel+1 < len(a.results) {
			a.resultSel++
		}
	}
	stepUp := func() {
		if a.resultSel > 0 {
			a.resultSel--
		}
	}

	switch ev.Key() {
	case tcell.KeyUp:
		stepUp()
		a.pendingG = false
	case tcell.KeyDown:
		stepDown()
		a.pendingG = false
	case tcell.KeyEnter:
		a.playSelectedResult()
		a.pendingG = false
	}

	switch ev.Rune() {
	case 'j':
		stepDown()
		a.pendingG = false
	case 'k':
		stepUp()
		a.pendingG = false
	case 'g':
		if a.pendingG {
			a.resultSel = 0
			a.pendingG = false
			return
		}
		a.pendingG = true
		return
	case 'G':
		if len(a.results) > 0 {
			a.resultSel = len(a.results) - 1
		}
		a.pendingG = false
		return
	case 'p':
		a.playSelectedResult()
		a.pendingG = false
	case 'e':
		a.addSelectedToPlaylist()
		a.pendingG = false
	case 'r':
		a.fetchRelatedFromSelected(false)
		a.pendingG = false
	default:
		a.pendingG = false
	}
}

func (a *App) handlePlaylistKey(ev *tcell.EventKey) {
	stepDown := func() {
		if a.playSel+1 < len(a.playlist) {
			a.playSel++
		}
	}
	stepUp := func() {
		if a.playSel > 0 {
			a.playSel--
		}
	}

	switch ev.Key() {
	case tcell.KeyUp:
		stepUp()
		a.pendingG = false
	case tcell.KeyDown:
		stepDown()
		a.pendingG = false
	case tcell.KeyEnter:
		a.playSelectedPlaylist()
		a.pendingG = false
	}

	switch ev.Rune() {
	case 'j':
		stepDown()
		a.pendingG = false
	case 'k':
		stepUp()
		a.pendingG = false
	case 'g':
		if a.pendingG {
			a.playSel = 0
			a.pendingG = false
			return
		}
		a.pendingG = true
		return
	case 'G':
		if len(a.playlist) > 0 {
			a.playSel = len(a.playlist) - 1
		}
		a.pendingG = false
		return
	case 'p':
		a.playSelectedPlaylist()
		a.pendingG = false
	case 'd':
		a.removeSelectedPlaylist()
		a.pendingG = false
	default:
		a.pendingG = false
	}
}

func (a *App) startSearch() {
	query := strings.TrimSpace(a.query)
	if query == "" {
		return
	}

	a.searchToken++
	token := a.searchToken
	a.setBusy()

	go func() {
		videos, err := a.yt.Search(a.ctx, query, 20)
		select {
		case a.appCh <- searchDone{token: token, videos: videos, err: err}:
		case <-a.ctx.Done():
		}
	}()
}

func (a *App) fetchRelated(video youtube.Video, autoplay bool) {
	a.setBusy()
	go func(v youtube.Video) {
		var (
			videos []youtube.Video
			err    error
		)
		if autoplay {
			if a.relatedForAutoplayFn != nil {
				videos, err = a.relatedForAutoplayFn(a.ctx, v.ID, 30)
			} else {
				videos, err = a.yt.RelatedForAutoplay(a.ctx, v.ID, 30)
			}
		} else {
			videos, err = a.yt.Related(a.ctx, v.ID, 30)
		}
		select {
		case a.appCh <- relatedDone{videos: videos, err: err, autoplay: autoplay}:
		case <-a.ctx.Done():
		}
	}(video)
}

func (a *App) fetchRelatedFromSelected(autoplay bool) {
	if len(a.results) == 0 {
		return
	}
	a.fetchRelated(a.results[a.resultSel], autoplay)
}

func (a *App) playVideo(video youtube.Video) {
	a.setBusy()
	go func(v youtube.Video) {
		streamURL, err := a.resolver.Resolve(v.ID)
		if err == nil {
			err = a.mpd.AddAndPlay(streamURL)
		}
		select {
		case a.appCh <- playDone{video: v, streamURL: streamURL, err: err}:
		case <-a.ctx.Done():
		}
	}(video)
}

func (a *App) playSelectedResult() {
	if len(a.results) == 0 {
		return
	}
	a.playVideo(a.results[a.resultSel])
}

func (a *App) playSelectedPlaylist() {
	if len(a.playlist) == 0 {
		return
	}
	a.playVideo(a.playlist[a.playSel])
}

func (a *App) playNextPlaylist() {
	if len(a.playlist) == 0 {
		return
	}

	next := 0
	if a.lastPlayed != nil {
		for i := range a.playlist {
			if a.playlist[i].ID == a.lastPlayed.ID {
				next = (i + 1) % len(a.playlist)
				break
			}
		}
	} else if a.playSel+1 < len(a.playlist) {
		next = a.playSel + 1
	}

	a.playSel = next
	a.playVideo(a.playlist[next])
}

func (a *App) playNextResult() bool {
	next, ok := nextResultIndex(a.results, a.lastPlayed, a.resultSel)
	if !ok {
		return false
	}
	a.resultSel = next
	a.playVideo(a.results[next])
	return true
}

func nextResultIndex(results []youtube.Video, lastPlayed *youtube.Video, selected int) (int, bool) {
	if len(results) == 0 {
		return 0, false
	}

	cur := -1
	if lastPlayed != nil {
		for i := range results {
			if results[i].ID == lastPlayed.ID {
				cur = i
				break
			}
		}
	}
	if cur < 0 {
		if selected >= 0 && selected < len(results)-1 {
			cur = selected
		} else {
			return 0, false
		}
	}

	next := cur + 1
	if next >= len(results) {
		return 0, false
	}
	return next, true
}

func indexOfVideo(videos []youtube.Video, videoID string) int {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return -1
	}
	for i := range videos {
		if strings.TrimSpace(videos[i].ID) == videoID {
			return i
		}
	}
	return -1
}

func (a *App) scheduleAutoplayQueue(current youtube.Video) {
	if a.autoplay == autoplayOff {
		return
	}

	go func(cur youtube.Video) {
		limit := 50
		if a.autoplay == autoplayResults {
			limit = len(a.results)
		}
		candidates := a.autoplayCandidates(cur, limit)
		for _, candidate := range candidates {
			if !a.markAutoplayQueued(candidate.ID) {
				continue
			}
			streamURL, err := a.resolver.Resolve(candidate.ID)
			if err != nil || strings.TrimSpace(streamURL) == "" {
				a.unmarkAutoplayQueued(candidate.ID)
				continue
			}
			if err := a.mpd.Add(streamURL); err != nil {
				a.unmarkAutoplayQueued(candidate.ID)
				continue
			}
			select {
			case a.appCh <- autoplayEnqueued{video: candidate, streamURL: streamURL}:
			case <-a.ctx.Done():
				return
			}
		}
	}(current)
}

func (a *App) autoplayCandidates(current youtube.Video, limit int) []youtube.Video {
	if limit <= 0 {
		return nil
	}
	switch a.autoplay {
	case autoplayResults:
		idx := indexOfVideo(a.results, current.ID)
		if idx < 0 {
			return nil
		}
		end := idx + 1 + limit
		if end > len(a.results) {
			end = len(a.results)
		}
		return append([]youtube.Video(nil), a.results[idx+1:end]...)
	case autoplayRelated:
		if a.resultsSource == resultsSourceRelated {
			if idx := indexOfVideo(a.results, current.ID); idx >= 0 && idx+1 < len(a.results) {
				end := idx + 1 + limit
				if end > len(a.results) {
					end = len(a.results)
				}
				return append([]youtube.Video(nil), a.results[idx+1:end]...)
			}
		}
		relatedFn := a.relatedForAutoplayFn
		if relatedFn == nil {
			relatedFn = a.yt.RelatedForAutoplay
		}
		videos, err := relatedFn(a.ctx, current.ID, limit)
		if err != nil {
			return nil
		}
		if len(videos) > limit {
			videos = videos[:limit]
		}
		return videos
	default:
		return nil
	}
}

func (a *App) unmarkAutoplayQueued(videoID string) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return
	}
	a.autoplayQueueMu.Lock()
	if a.autoplayQueued != nil {
		delete(a.autoplayQueued, videoID)
	}
	a.autoplayQueueMu.Unlock()
}

func (a *App) rememberStream(url string, video youtube.Video) {
	url = strings.TrimSpace(url)
	video.ID = strings.TrimSpace(video.ID)
	if url == "" || video.ID == "" {
		return
	}
	if a.streamVideoByURL == nil {
		a.streamVideoByURL = make(map[string]youtube.Video)
	}
	if a.streamTitleByURL == nil {
		a.streamTitleByURL = make(map[string]string)
	}
	a.streamVideoByURL[url] = video
	if title := strings.TrimSpace(video.Title); title != "" {
		a.streamTitleByURL[url] = title
	}
	if a.state.StreamIndex == nil {
		a.state.StreamIndex = make([]streamEntry, 0, 16)
	}
	updated := false
	for i := range a.state.StreamIndex {
		if strings.TrimSpace(a.state.StreamIndex[i].URL) == url {
			a.state.StreamIndex[i].Video = video
			updated = true
			break
		}
	}
	if !updated {
		a.state.StreamIndex = append(a.state.StreamIndex, streamEntry{
			URL:   url,
			Video: video,
		})
		if len(a.state.StreamIndex) > maxStateStreamIndex {
			a.state.StreamIndex = append([]streamEntry(nil), a.state.StreamIndex[len(a.state.StreamIndex)-maxStateStreamIndex:]...)
		}
	}
}

func (a *App) syncLastPlayedFromSongFile(songFile string) {
	songFile = strings.TrimSpace(songFile)
	if songFile == "" {
		return
	}
	if v, ok := a.streamVideoByURL[songFile]; ok && strings.TrimSpace(v.ID) != "" {
		video := v
		a.lastPlayed = &video
		changed := a.state.LastVideoID != video.ID ||
			a.state.LastStreamURL != songFile ||
			a.state.LastTitle != video.Title
		a.state.LastVideoID = video.ID
		a.state.LastStreamURL = songFile
		a.state.LastTitle = video.Title
		if changed {
			a.saveState()
		}
		return
	}
	a.restoreLastPlayedFromState(songFile)
}

func (a *App) markAutoplayQueued(videoID string) bool {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return false
	}
	a.autoplayQueueMu.Lock()
	defer a.autoplayQueueMu.Unlock()
	if a.autoplayQueued == nil {
		a.autoplayQueued = make(map[string]struct{})
	}
	if _, exists := a.autoplayQueued[videoID]; exists {
		return false
	}
	a.autoplayQueued[videoID] = struct{}{}
	return true
}

func (a *App) addSelectedToPlaylist() {
	if len(a.results) == 0 {
		return
	}
	video := a.results[a.resultSel]
	a.playlist = append(a.playlist, video)
}

func (a *App) removeSelectedPlaylist() {
	if len(a.playlist) == 0 {
		return
	}
	a.playlist = append(a.playlist[:a.playSel], a.playlist[a.playSel+1:]...)
	if a.playSel >= len(a.playlist) && a.playSel > 0 {
		a.playSel--
	}
}

func (a *App) handleAppEvent(ev any) {
	switch msg := ev.(type) {
	case searchDone:
		a.clearBusy()
		if msg.token != a.searchToken {
			return
		}
		if msg.err != nil {
			return
		}
		a.results = msg.videos
		a.resultsSource = resultsSourceSearch
		a.resultSel = 0
		a.resultOff = 0
		a.focus = focusResults
		a.persistResults()
	case relatedDone:
		a.clearBusy()
		if msg.err != nil {
			return
		}
		if len(msg.videos) == 0 {
			return
		}
		a.results = msg.videos
		a.resultsSource = resultsSourceRelated
		a.resultSel = 0
		a.resultOff = 0
		a.persistResults()

		if msg.autoplay {
			if next, ok := a.pickAutoplay(msg.videos); ok {
				a.playVideo(next)
			}
		}
	case playDone:
		a.clearBusy()
		if msg.err != nil {
			return
		}
		a.lastPlayed = &msg.video
		a.rememberStream(msg.streamURL, msg.video)
		a.state.LastVideoID = msg.video.ID
		a.state.LastStreamURL = msg.streamURL
		a.state.LastTitle = msg.video.Title
		a.state.Autoplay = a.autoplay.String()
		a.saveState()
		a.history[msg.video.ID] = struct{}{}
		a.scheduleAutoplayQueue(msg.video)
	case autoplayEnqueued:
		if strings.TrimSpace(msg.streamURL) == "" || strings.TrimSpace(msg.video.ID) == "" {
			return
		}
		a.rememberStream(msg.streamURL, msg.video)
		a.saveState()
	case mpdStateEvent:
		if msg.err != nil {
			a.mpdState = "down"
			a.mpdVolume = -1
			a.mpdElapsedSec = 0
			a.mpdDurationSec = 0
			return
		}
		a.mpdState = msg.state
		a.mpdVolume = msg.volume
		a.mpdElapsedSec = msg.elapsedSec
		a.mpdDurationSec = msg.durationSec
		a.currentSong = msg.song
		a.syncLastPlayedFromSongFile(msg.songFile)
		a.resumeAutoplayIfNeeded()
	case trackEnded:
		if a.manualStopArmed {
			a.manualStopArmed = false
			return
		}
		switch a.autoplay {
		case autoplayOff:
			return
		case autoplayResults:
			a.playNextResult()
		case autoplayRelated:
			if a.lastPlayed != nil {
				a.fetchRelated(*a.lastPlayed, true)
			}
		}
	}
}

func (a *App) pickAutoplay(candidates []youtube.Video) (youtube.Video, bool) {
	for _, video := range candidates {
		if _, seen := a.history[video.ID]; !seen {
			return video, true
		}
	}
	if len(candidates) == 0 {
		return youtube.Video{}, false
	}
	return candidates[0], true
}

func (a *App) cycleAutoplayMode() {
	switch a.autoplay {
	case autoplayOff:
		a.autoplay = autoplayResults
	case autoplayResults:
		a.autoplay = autoplayRelated
	default:
		a.autoplay = autoplayOff
	}
	a.state.Autoplay = a.autoplay.String()
	a.saveState()
}

func (a *App) togglePause() {
	status, err := a.mpd.Status()
	if err != nil {
		return
	}

	switch status["state"] {
	case "play":
		_ = a.mpd.Pause(true)
	case "pause":
		_ = a.mpd.Pause(false)
	default:
		_ = a.mpd.Play()
	}
}

func (a *App) adjustVolume(delta int) {
	status, err := a.mpd.Status()
	if err != nil {
		return
	}

	current, err := strconv.Atoi(status["volume"])
	if err != nil {
		return
	}

	target := current + delta
	if target < 0 {
		target = 0
	}
	if target > 100 {
		target = 100
	}
	if target == current {
		return
	}

	_ = a.mpd.SetVolume(target)
}

func (a *App) seekBy(seconds int) {
	if seconds == 0 {
		return
	}
	if a.ctx == nil {
		if a.seekCommand != nil {
			_ = a.seekCommand(seconds)
		}
		return
	}
	select {
	case a.seekReqCh <- seconds:
	case <-a.ctx.Done():
	}
}

func (a *App) runSeekWorker() {
	if a.ctx == nil {
		return
	}
	window := a.seekWindow
	if window <= 0 {
		window = defaultSeekCoalesceWindow
	}
	for {
		select {
		case <-a.ctx.Done():
			return
		case delta := <-a.seekReqCh:
			total := delta
			timer := time.NewTimer(window)
			for {
				select {
				case <-a.ctx.Done():
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					return
				case d := <-a.seekReqCh:
					total += d
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(window)
				case <-timer.C:
					if a.seekCommand != nil {
						_ = a.seekCommand(total)
					}
					goto done
				}
			}
		done:
		}
	}
}

func (a *App) setBusy() {
	a.ops++
}

func (a *App) clearBusy() {
	if a.ops > 0 {
		a.ops--
	}
}

func (a *App) setupStyles() {
	bg := tcell.NewHexColor(0x000000)
	panel := tcell.NewHexColor(0x000000)
	accent := tcell.NewHexColor(0x6cb6ff)
	highlight := tcell.NewHexColor(0x2bdc9d)
	text := tcell.NewHexColor(0xe6edf3)
	muted := tcell.NewHexColor(0x7d8590)
	selectedBg := tcell.NewHexColor(0x121212)

	a.styles = styles{
		bg:         tcell.StyleDefault.Background(bg).Foreground(text),
		panel:      tcell.StyleDefault.Background(panel).Foreground(text),
		panelFocus: tcell.StyleDefault.Background(panel).Foreground(highlight).Bold(true),
		text:       tcell.StyleDefault.Background(panel).Foreground(text),
		title:      tcell.StyleDefault.Background(panel).Foreground(accent).Bold(true),
		accent:     tcell.StyleDefault.Background(panel).Foreground(highlight).Bold(true),
		muted:      tcell.StyleDefault.Background(panel).Foreground(muted),
		selected:   tcell.StyleDefault.Background(selectedBg).Foreground(text).Bold(true),
	}
	a.screen.SetStyle(a.styles.bg)
}

func (a *App) draw() {
	w, h := a.screen.Size()
	a.fillRect(0, 0, w, h, ' ', a.styles.bg)

	headerH := 2
	searchH := 2
	footerH := 2

	a.drawHeader(0, 0, w, headerH)
	a.drawSearch(0, headerH, w, searchH)

	bodyY := headerH + searchH
	bodyH := h - bodyY - footerH
	if bodyH < 1 {
		bodyH = 1
	}

	leftW := int(float64(w) * 0.68)
	if w < 70 {
		leftW = w / 2
	}
	if leftW < 24 {
		leftW = max(1, w/2)
	}
	if leftW > w-18 {
		leftW = w - 18
	}
	if leftW < 1 {
		leftW = 1
	}

	dividerX := leftW
	rightX := dividerX + 1
	rightW := w - rightX
	if rightW < 14 {
		a.drawResults(0, bodyY, w, bodyH)
	} else {
		a.drawResults(0, bodyY, leftW, bodyH)
		for cy := bodyY; cy < bodyY+bodyH; cy++ {
			a.screen.SetContent(dividerX, cy, '│', nil, a.styles.muted)
		}
		a.drawPlaylist(rightX, bodyY, rightW, bodyH)
	}

	a.drawFooter(0, h-footerH, w, footerH)

	a.screen.Show()
}

func (a *App) drawHeader(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	a.fillRect(x, y, w, h, ' ', a.styles.panel)

	left := "GO-YT"
	right := fmt.Sprintf(
		"mpd:%s  auto:%s  vol:%s  time:%s",
		strings.ToUpper(a.mpdState),
		strings.ToUpper(a.autoplay.String()),
		formatVolume(a.mpdVolume),
		formatPlaybackClock(a.mpdElapsedSec, a.mpdDurationSec),
	)
	if a.ops > 0 {
		right += " " + string(spinnerFrames[a.spinIdx])
	}
	a.drawText(x+1, y, w-2, left, a.styles.title)
	a.drawTextRight(x+1, y, w-2, right, a.styles.accent)

	if h < 2 {
		return
	}

	cursor := x + 1
	labels := []struct {
		label string
		area  focusArea
	}{
		{label: "SEARCH", area: focusSearch},
		{label: "RESULTS", area: focusResults},
		{label: "PLAYLIST", area: focusPlaylist},
	}
	for _, item := range labels {
		style := a.styles.muted
		if a.focus == item.area {
			style = a.styles.panelFocus
		}
		segment := "[" + item.label + "] "
		a.drawText(cursor, y+1, w-(cursor-x)-1, segment, style)
		cursor += len([]rune(segment))
	}
}

func (a *App) drawSearch(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	a.fillRect(x, y, w, h, ' ', a.styles.panel)

	labelStyle := a.styles.muted
	if a.focus == focusSearch {
		labelStyle = a.styles.panelFocus
	}
	a.drawText(x+1, y, w-2, "search :", labelStyle)

	prompt := a.query
	if a.focus == focusSearch {
		prompt += "_"
	}
	a.drawText(x+10, y, w-11, prompt, a.styles.text)

	if h > 1 {
		a.drawText(x+1, y+1, w-2, "enter search | esc results | h/l pane | j/k move | gg/G jump", a.styles.muted)
	}
}

func (a *App) drawResults(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	a.fillRect(x, y, w, h, ' ', a.styles.panel)

	headerStyle := a.styles.muted
	if a.focus == focusResults {
		headerStyle = a.styles.panelFocus
	}
	a.drawText(x+1, y, w-2, fmt.Sprintf("results [%d]", len(a.results)), headerStyle)

	innerY := y + 1
	innerW := w
	innerH := h - 1
	if innerW <= 0 || innerH <= 0 {
		return
	}

	rowH := 2
	visible := innerH / rowH
	if visible < 1 {
		visible = 1
	}
	if a.resultSel < a.resultOff {
		a.resultOff = a.resultSel
	}
	if a.resultSel >= a.resultOff+visible {
		a.resultOff = a.resultSel - visible + 1
	}

	for i := 0; i < visible; i++ {
		idx := a.resultOff + i
		if idx >= len(a.results) {
			break
		}
		v := a.results[idx]
		rowY := innerY + i*rowH

		style := a.styles.text
		metaStyle := a.styles.muted
		marker := "  "
		if idx == a.resultSel {
			style = a.styles.selected
			metaStyle = a.styles.panelFocus
			marker = "> "
		}

		title := marker + v.Title
		meta := fmt.Sprintf("%s | %s | %s | %s", v.Channel, v.Views, v.UploadDate, v.Duration)
		a.fillRect(x, rowY, innerW, 1, ' ', style)
		a.drawText(x+1, rowY, innerW-2, title, style)
		if rowY+1 < innerY+innerH {
			a.fillRect(x, rowY+1, innerW, 1, ' ', a.styles.panel)
			a.drawText(x+3, rowY+1, innerW-4, meta, metaStyle)
		}
	}
	if len(a.results) == 0 {
		a.drawText(x+1, y+2, w-2, "No results yet. Press / then Enter.", a.styles.muted)
	}
}

func (a *App) drawPlaylist(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	a.fillRect(x, y, w, h, ' ', a.styles.panel)

	headerStyle := a.styles.muted
	if a.focus == focusPlaylist {
		headerStyle = a.styles.panelFocus
	}
	a.drawText(x+1, y, w-2, fmt.Sprintf("playlist [%d]", len(a.playlist)), headerStyle)

	innerY := y + 1
	innerW := w
	innerH := h - 1
	if innerW <= 0 || innerH <= 0 {
		return
	}

	rowH := 2
	visible := innerH / rowH
	if visible < 1 {
		visible = 1
	}
	if a.playSel < a.playOff {
		a.playOff = a.playSel
	}
	if a.playSel >= a.playOff+visible {
		a.playOff = a.playSel - visible + 1
	}

	for i := 0; i < visible; i++ {
		idx := a.playOff + i
		if idx >= len(a.playlist) {
			break
		}
		v := a.playlist[idx]
		rowY := innerY + i*rowH
		style := a.styles.text
		metaStyle := a.styles.muted
		marker := "  "
		if idx == a.playSel {
			style = a.styles.selected
			metaStyle = a.styles.panelFocus
			marker = "> "
		}

		a.fillRect(x, rowY, innerW, 1, ' ', style)
		a.drawText(x+1, rowY, innerW-2, marker+v.Title, style)
		if rowY+1 < innerY+innerH {
			meta := fmt.Sprintf("%s | %s", v.Channel, v.Duration)
			a.fillRect(x, rowY+1, innerW, 1, ' ', a.styles.panel)
			a.drawText(x+3, rowY+1, innerW-4, meta, metaStyle)
		}
	}
	if len(a.playlist) == 0 {
		a.drawText(x+1, y+2, w-2, "Use 'e' in results to enqueue tracks.", a.styles.muted)
	}
}

func (a *App) drawFooter(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	a.fillRect(x, y, w, h, ' ', a.styles.panel)
	stats := a.resolver.Stats()
	nowPlaying := a.currentSong
	if nowPlaying == "" {
		nowPlaying = "-"
	}
	now := fmt.Sprintf(
		"now %s | state %s | time %s | volume %s | cache h/m %d/%d",
		nowPlaying,
		strings.ToUpper(a.mpdState),
		formatPlaybackClock(a.mpdElapsedSec, a.mpdDurationSec),
		formatVolume(a.mpdVolume),
		stats.CacheHits,
		stats.CacheMisses,
	)
	a.drawText(x+1, y, w-2, now, a.styles.accent)
	if h > 1 {
		help := "h/l pane | j/k move | gg/G jump | / search | Enter play/search | space pause/resume | [/] seek -/+5s | +/- volume | a mode | e enqueue | q quit"
		a.drawText(x+1, y+1, w-2, help, a.styles.muted)
	}
}

func (a *App) currentSongLabel(song map[string]string) string {
	if len(song) == 0 {
		return ""
	}
	if title := strings.TrimSpace(song["Title"]); title != "" {
		return title
	}
	if name := strings.TrimSpace(song["Name"]); name != "" {
		return name
	}

	file := strings.TrimSpace(song["file"])
	if file == "" {
		return ""
	}
	if mapped := strings.TrimSpace(a.streamTitleByURL[file]); mapped != "" {
		return mapped
	}

	u, err := url.Parse(file)
	if err == nil && u.Host != "" {
		host := u.Host
		if id := strings.TrimSpace(u.Query().Get("id")); id != "" {
			return fmt.Sprintf("%s (%s)", host, id)
		}
		return host
	}
	return file
}

func (a *App) saveState() {
	_ = saveAppState(a.state)
}

func (a *App) persistResults() {
	if len(a.results) == 0 {
		a.state.Results = nil
		a.state.ResultsSource = ""
		a.saveState()
		return
	}
	a.state.Results = append([]youtube.Video(nil), a.results...)
	a.state.ResultsSource = a.resultsSource
	a.saveState()
}

func (a *App) restoreLastPlayedFromState(songFile string) {
	if a.lastPlayed != nil {
		return
	}
	videoID := strings.TrimSpace(a.state.LastVideoID)
	if videoID == "" {
		return
	}

	stateFile := strings.TrimSpace(a.state.LastStreamURL)
	mismatch := songFile != "" && stateFile != "" && songFile != stateFile

	a.lastPlayed = &youtube.Video{
		ID:    videoID,
		Title: a.state.LastTitle,
	}
	if !mismatch && stateFile != "" && a.state.LastTitle != "" {
		if a.streamTitleByURL == nil {
			a.streamTitleByURL = make(map[string]string)
		}
		a.streamTitleByURL[stateFile] = a.state.LastTitle
	}
}

func (a *App) resumeAutoplayIfNeeded() {
	if a.startupAutoplayChecked {
		return
	}
	if a.autoplay == autoplayOff {
		a.startupAutoplayChecked = true
		return
	}
	switch a.mpdState {
	case "play", "pause":
		a.startupAutoplayChecked = true
		return
	case "stop":
		defer func() {
			a.startupAutoplayChecked = true
		}()
		if a.lastPlayed == nil {
			return
		}
		switch a.autoplay {
		case autoplayResults:
			_ = a.playNextResult()
		case autoplayRelated:
			a.fetchRelated(*a.lastPlayed, true)
		}
	}
}

func (a *App) fillRect(x, y, w, h int, ch rune, style tcell.Style) {
	for cy := y; cy < y+h; cy++ {
		for cx := x; cx < x+w; cx++ {
			a.screen.SetContent(cx, cy, ch, nil, style)
		}
	}
}

func (a *App) drawText(x, y, w int, text string, style tcell.Style) {
	if w <= 0 {
		return
	}
	runes := []rune(text)
	if len(runes) > w {
		runes = append(runes[:max(0, w-1)], '…')
	}
	for i := 0; i < len(runes) && i < w; i++ {
		a.screen.SetContent(x+i, y, runes[i], nil, style)
	}
}

func (a *App) drawTextRight(x, y, w int, text string, style tcell.Style) {
	runes := []rune(text)
	if len(runes) > w {
		runes = append(runes[:max(0, w-1)], '…')
	}
	start := x + max(0, w-len(runes))
	for i := 0; i < len(runes) && i < w; i++ {
		a.screen.SetContent(start+i, y, runes[i], nil, style)
	}
}

func formatPlaybackClock(elapsedSec, durationSec int) string {
	if durationSec <= 0 {
		return formatMMSS(elapsedSec)
	}
	return fmt.Sprintf("%s/%s", formatMMSS(elapsedSec), formatMMSS(durationSec))
}

func formatMMSS(totalSec int) string {
	if totalSec < 0 {
		totalSec = 0
	}
	min := totalSec / 60
	sec := totalSec % 60
	return fmt.Sprintf("%02d:%02d", min, sec)
}

func formatVolume(volume int) string {
	if volume < 0 {
		return "--"
	}
	return fmt.Sprintf("%d%%", volume)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

var spinnerFrames = []rune{'⣾', '⣽', '⣻', '⢿', '⡿', '⣟', '⣯', '⣷'}

func (m autoplayMode) String() string {
	switch m {
	case autoplayResults:
		return "playlist"
	case autoplayRelated:
		return "related"
	default:
		return "off"
	}
}

func parseAutoplayMode(raw string) (autoplayMode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off":
		return autoplayOff, true
	case "results", "playlist":
		return autoplayResults, true
	case "related":
		return autoplayRelated, true
	default:
		return autoplayRelated, false
	}
}
