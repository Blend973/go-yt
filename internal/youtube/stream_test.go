package youtube

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveRequiresVideoID(t *testing.T) {
	r := &StreamResolver{}
	_, err := r.Resolve("")
	if err == nil || !strings.Contains(err.Error(), "empty video id") {
		t.Fatalf("expected empty video id error, got %v", err)
	}
}

func TestResolveRequiresYTDLP(t *testing.T) {
	r := &StreamResolver{
		ytDlpPath: "",
		cache:     make(map[string]cacheEntry),
		ttl:       time.Minute,
	}
	_, err := r.Resolve("abc123")
	if err == nil || !strings.Contains(err.Error(), "yt-dlp not found") {
		t.Fatalf("expected yt-dlp missing error, got %v", err)
	}
}

func TestResolveCachesResult(t *testing.T) {
	var calls atomic.Int32
	r := &StreamResolver{
		cache: make(map[string]cacheEntry),
		ttl:   time.Minute,
		resolveFn: func(videoID string) (string, error) {
			calls.Add(1)
			return "https://example.test/audio", nil
		},
	}

	first, err := r.Resolve("abc123")
	if err != nil {
		t.Fatalf("first resolve failed: %v", err)
	}
	second, err := r.Resolve("abc123")
	if err != nil {
		t.Fatalf("second resolve failed: %v", err)
	}
	if first != second {
		t.Fatalf("expected same cached url, got %q and %q", first, second)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected single upstream resolve call, got %d", got)
	}

	stats := r.Stats()
	if stats.CacheMisses != 1 || stats.CacheHits != 1 {
		t.Fatalf("unexpected cache stats: %+v", stats)
	}
}

func TestResolveDeduplicatesInflight(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	r := &StreamResolver{
		cache: make(map[string]cacheEntry),
		ttl:   time.Minute,
		resolveFn: func(videoID string) (string, error) {
			calls.Add(1)
			started <- struct{}{}
			<-release
			return "https://example.test/audio", nil
		},
	}

	var wg sync.WaitGroup
	results := make(chan string, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u, err := r.Resolve("same")
			results <- u
			errs <- err
		}()
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first resolve start")
	}

	time.Sleep(40 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected one upstream call while inflight, got %d", got)
	}

	close(release)
	wg.Wait()

	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
	}
	for u := range results {
		if u != "https://example.test/audio" {
			t.Fatalf("unexpected url %q", u)
		}
	}
}

func TestStorePersistsToDiskAndLoads(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cachePath := filepath.Join(t.TempDir(), "stream-cache.json")

	r := &StreamResolver{
		cache:     make(map[string]cacheEntry),
		inFlight:  make(map[string]*inFlightResolve),
		ttl:       defaultStreamCacheTTL,
		cachePath: cachePath,
		nowFn: func() time.Time {
			return now
		},
	}
	r.store("abc123", "https://cache.test/audio")

	next := &StreamResolver{
		cache:     make(map[string]cacheEntry),
		inFlight:  make(map[string]*inFlightResolve),
		cachePath: cachePath,
		nowFn: func() time.Time {
			return now.Add(time.Hour)
		},
	}
	next.loadCacheFromDisk()

	got := next.cached("abc123")
	if got != "https://cache.test/audio" {
		t.Fatalf("expected disk-cached url, got %q", got)
	}
}

func TestLoadCacheFromDiskSkipsExpiredEntries(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cachePath := filepath.Join(t.TempDir(), "stream-cache.json")

	payload := map[string]persistentCacheEntry{
		"expired": {
			URL:         "https://cache.test/expired",
			ExpiresUnix: now.Add(-time.Minute).Unix(),
		},
		"fresh": {
			URL:         "https://cache.test/fresh",
			ExpiresUnix: now.Add(time.Hour).Unix(),
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(cachePath, raw, 0o644); err != nil {
		t.Fatalf("write cache file: %v", err)
	}

	r := &StreamResolver{
		cache:     make(map[string]cacheEntry),
		inFlight:  make(map[string]*inFlightResolve),
		cachePath: cachePath,
		nowFn: func() time.Time {
			return now
		},
	}
	r.loadCacheFromDisk()

	if got := r.cached("fresh"); got != "https://cache.test/fresh" {
		t.Fatalf("expected fresh entry from disk, got %q", got)
	}
	if got := r.cached("expired"); got != "" {
		t.Fatalf("expected expired entry to be skipped, got %q", got)
	}
}
