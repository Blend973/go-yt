package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// StreamResolver resolves direct audio stream URLs for MPD playback.
type StreamResolver struct {
	ytDlpPath    string
	ytDlpTimeout time.Duration

	cacheMu   sync.RWMutex
	cache     map[string]cacheEntry
	inFlight  map[string]*inFlightResolve
	ttl       time.Duration
	cachePath string
	nowFn     func() time.Time

	resolveFn func(videoID string) (string, error)
	metrics   resolverMetrics
}

type cacheEntry struct {
	url     string
	expires time.Time
}

type persistentCacheEntry struct {
	URL         string `json:"url"`
	ExpiresUnix int64  `json:"expires_unix"`
}

type inFlightResolve struct {
	done chan struct{}
	url  string
	err  error
}

type resolverMetrics struct {
	cacheHits   atomic.Int64
	cacheMisses atomic.Int64
	resolveFast atomic.Int64
	resolveSlow atomic.Int64
}

// ResolverStats is a snapshot of stream resolver activity counters.
type ResolverStats struct {
	CacheHits   int64
	CacheMisses int64
	ResolveFast int64
	ResolveSlow int64
}

const (
	stableAudioFormatSelector = "bestaudio[abr<=128][abr>0]/bestaudio[asr<=48000][abr<=160]/bestaudio/best"
	resolveFastThreshold      = 500 * time.Millisecond
	defaultStreamCacheTTL     = 24 * time.Hour
)

func NewStreamResolver() *StreamResolver {
	ytDlpPath, _ := exec.LookPath("yt-dlp")
	cachePath, _ := streamCachePath()
	r := &StreamResolver{
		ytDlpPath:    ytDlpPath,
		ytDlpTimeout: 18 * time.Second,
		cache:        make(map[string]cacheEntry),
		inFlight:     make(map[string]*inFlightResolve),
		ttl:          defaultStreamCacheTTL,
		cachePath:    cachePath,
	}
	r.loadCacheFromDisk()
	return r
}

func (r *StreamResolver) Resolve(videoID string) (string, error) {
	if videoID == "" {
		return "", errors.New("empty video id")
	}
	if url := r.cached(videoID); url != "" {
		r.metrics.cacheHits.Add(1)
		return url, nil
	}
	r.metrics.cacheMisses.Add(1)

	inFlightReq, shouldResolve := r.acquireInFlight(videoID)
	if !shouldResolve {
		<-inFlightReq.done
		return inFlightReq.url, inFlightReq.err
	}

	start := time.Now()
	streamURL, err := r.resolve(videoID)
	if time.Since(start) <= resolveFastThreshold {
		r.metrics.resolveFast.Add(1)
	} else {
		r.metrics.resolveSlow.Add(1)
	}
	if err != nil {
		r.completeInFlight(videoID, inFlightReq, "", err)
		return "", err
	}

	r.store(videoID, streamURL)
	r.completeInFlight(videoID, inFlightReq, streamURL, nil)
	return streamURL, nil
}

func (r *StreamResolver) Stats() ResolverStats {
	return ResolverStats{
		CacheHits:   r.metrics.cacheHits.Load(),
		CacheMisses: r.metrics.cacheMisses.Load(),
		ResolveFast: r.metrics.resolveFast.Load(),
		ResolveSlow: r.metrics.resolveSlow.Load(),
	}
}

func (r *StreamResolver) resolve(videoID string) (string, error) {
	if r.resolveFn != nil {
		return r.resolveFn(videoID)
	}
	if r.ytDlpPath == "" {
		return "", errors.New("yt-dlp not found in PATH")
	}
	return r.resolveWithYTDLP(videoID)
}

func (r *StreamResolver) resolveWithYTDLP(videoID string) (string, error) {
	videoURL := "https://www.youtube.com/watch?v=" + videoID
	ctx, cancel := context.WithTimeout(context.Background(), r.ytDlpTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		r.ytDlpPath,
		"--no-warnings",
		"--no-playlist",
		"--skip-download",
		"-f",
		stableAudioFormatSelector,
		"-g",
		videoURL,
	)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("yt-dlp resolve failed: %s", msg)
	}

	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") {
			return line, nil
		}
	}
	return "", errors.New("yt-dlp returned no stream url")
}

func (r *StreamResolver) acquireInFlight(videoID string) (*inFlightResolve, bool) {
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()

	if r.inFlight == nil {
		r.inFlight = make(map[string]*inFlightResolve)
	}
	if req, ok := r.inFlight[videoID]; ok {
		return req, false
	}
	req := &inFlightResolve{done: make(chan struct{})}
	r.inFlight[videoID] = req
	return req, true
}

func (r *StreamResolver) completeInFlight(videoID string, req *inFlightResolve, url string, err error) {
	r.cacheMu.Lock()
	req.url = url
	req.err = err
	close(req.done)
	if r.inFlight != nil {
		delete(r.inFlight, videoID)
	}
	r.cacheMu.Unlock()
}

func (r *StreamResolver) cached(videoID string) string {
	r.cacheMu.RLock()
	entry, ok := r.cache[videoID]
	r.cacheMu.RUnlock()
	if !ok || r.now().After(entry.expires) {
		return ""
	}
	return entry.url
}

func (r *StreamResolver) store(videoID, streamURL string) {
	now := r.now()
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]cacheEntry)
	}
	r.cache[videoID] = cacheEntry{url: streamURL, expires: now.Add(r.ttl)}
	snapshot := make(map[string]cacheEntry, len(r.cache))
	for id, entry := range r.cache {
		snapshot[id] = entry
	}
	r.cacheMu.Unlock()
	r.persistCacheToDisk(snapshot)
}

func (r *StreamResolver) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func streamCachePath() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, "go-yt", "stream-cache.json"), nil
}

func (r *StreamResolver) loadCacheFromDisk() {
	if r.cachePath == "" {
		return
	}
	raw, err := os.ReadFile(r.cachePath)
	if err != nil {
		return
	}

	var persisted map[string]persistentCacheEntry
	if err := json.Unmarshal(raw, &persisted); err != nil {
		return
	}

	now := r.now()
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]cacheEntry, len(persisted))
	}
	for videoID, entry := range persisted {
		if strings.TrimSpace(videoID) == "" || strings.TrimSpace(entry.URL) == "" {
			continue
		}
		expires := time.Unix(entry.ExpiresUnix, 0)
		if !expires.After(now) {
			continue
		}
		r.cache[videoID] = cacheEntry{
			url:     entry.URL,
			expires: expires,
		}
	}
	r.cacheMu.Unlock()
}

func (r *StreamResolver) persistCacheToDisk(snapshot map[string]cacheEntry) {
	if r.cachePath == "" {
		return
	}

	now := r.now()
	persisted := make(map[string]persistentCacheEntry, len(snapshot))
	for videoID, entry := range snapshot {
		if strings.TrimSpace(videoID) == "" || strings.TrimSpace(entry.url) == "" {
			continue
		}
		if !entry.expires.After(now) {
			continue
		}
		persisted[videoID] = persistentCacheEntry{
			URL:         entry.url,
			ExpiresUnix: entry.expires.Unix(),
		}
	}

	raw, err := json.Marshal(persisted)
	if err != nil {
		return
	}

	if err := os.MkdirAll(filepath.Dir(r.cachePath), 0o755); err != nil {
		return
	}

	tmp := r.cachePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, r.cachePath)
}
