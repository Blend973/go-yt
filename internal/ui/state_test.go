package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/user/go-yt/internal/youtube"
)

func TestLoadAppState_DefaultsToRelated(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	st := loadAppState()
	if st.Autoplay != "related" {
		t.Fatalf("expected default autoplay related, got %q", st.Autoplay)
	}
}

func TestSaveAndLoadAppState(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	want := appState{
		Autoplay:      "off",
		LastVideoID:   "vid-x",
		LastStreamURL: "https://stream.example/x",
		LastTitle:     "Song X",
		Results:       []youtube.Video{{ID: "vid-x", Title: "Song X"}},
		ResultsSource: resultsSourceSearch,
		StreamIndex: []streamEntry{
			{
				URL:   "https://stream.example/y",
				Video: youtube.Video{ID: "vid-y", Title: "Song Y"},
			},
		},
	}
	if err := saveAppState(want); err != nil {
		t.Fatalf("saveAppState failed: %v", err)
	}

	got := loadAppState()
	if got.Autoplay != want.Autoplay {
		t.Fatalf("expected autoplay %q, got %q", want.Autoplay, got.Autoplay)
	}
	if got.LastStreamURL != want.LastStreamURL {
		t.Fatalf("expected stream url %q, got %q", want.LastStreamURL, got.LastStreamURL)
	}
	if got.LastVideoID != want.LastVideoID {
		t.Fatalf("expected video id %q, got %q", want.LastVideoID, got.LastVideoID)
	}
	if got.LastTitle != want.LastTitle {
		t.Fatalf("expected last title %q, got %q", want.LastTitle, got.LastTitle)
	}
	if len(got.Results) != 1 || got.Results[0].ID != "vid-x" {
		t.Fatalf("expected persisted results, got %+v", got.Results)
	}
	if got.ResultsSource != resultsSourceSearch {
		t.Fatalf("expected results source %q, got %q", resultsSourceSearch, got.ResultsSource)
	}
	if len(got.StreamIndex) != 1 || got.StreamIndex[0].Video.ID != "vid-y" {
		t.Fatalf("expected persisted stream index, got %+v", got.StreamIndex)
	}
}

func TestLoadAppState_InvalidAutoplayFallsBack(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	path, err := appStatePath()
	if err != nil {
		t.Fatalf("appStatePath failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	raw, err := json.Marshal(appState{Autoplay: "broken"})
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	got := loadAppState()
	if got.Autoplay != "related" {
		t.Fatalf("expected fallback autoplay related, got %q", got.Autoplay)
	}
}

func TestNewLoadsPersistedAutoplayAndTitleMapping(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	const streamURL = "https://stream.example/abc"
	const title = "Persisted Song"

	if err := saveAppState(appState{
		Autoplay:      "off",
		LastVideoID:   "video-abc",
		LastStreamURL: streamURL,
		LastTitle:     title,
		Results:       []youtube.Video{{ID: "video-abc", Title: title}},
	}); err != nil {
		t.Fatalf("saveAppState failed: %v", err)
	}

	app := New(Config{})
	if app.autoplay != autoplayOff {
		t.Fatalf("expected autoplay off from persisted state, got %v", app.autoplay)
	}
	if got := app.streamTitleByURL[streamURL]; got != title {
		t.Fatalf("expected mapped title %q, got %q", title, got)
	}
	if app.state.LastVideoID != "video-abc" {
		t.Fatalf("expected persisted video id, got %q", app.state.LastVideoID)
	}
	if len(app.results) != 1 || app.results[0].ID != "video-abc" {
		t.Fatalf("expected results loaded from state, got %+v", app.results)
	}
}

func TestNewDefaultsToRelatedAutoplay(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	app := New(Config{})
	if app.autoplay != autoplayRelated {
		t.Fatalf("expected default autoplay related, got %v", app.autoplay)
	}
}

func TestRestoreLastPlayedFromState_MatchingFile(t *testing.T) {
	app := &App{
		state: appState{
			LastVideoID:   "v123",
			LastStreamURL: "https://stream.example/a",
			LastTitle:     "Song A",
		},
	}

	app.restoreLastPlayedFromState("https://stream.example/a")

	if app.lastPlayed == nil {
		t.Fatal("expected lastPlayed to be restored")
	}
	if app.lastPlayed.ID != "v123" {
		t.Fatalf("expected video id v123, got %q", app.lastPlayed.ID)
	}
}

func TestRestoreLastPlayedFromState_MismatchedFileFallback(t *testing.T) {
	app := &App{
		state: appState{
			LastVideoID:   "v123",
			LastStreamURL: "https://stream.example/a",
			LastTitle:     "Song A",
		},
	}

	app.restoreLastPlayedFromState("https://stream.example/b")

	if app.lastPlayed == nil {
		t.Fatal("expected fallback restore from state")
	}
	if app.lastPlayed.ID != "v123" {
		t.Fatalf("expected fallback id v123, got %+v", app.lastPlayed)
	}
}

func TestSyncLastPlayedFromSongFile_UsesPersistedStreamIndex(t *testing.T) {
	app := &App{
		state: appState{
			LastVideoID:   "old",
			LastStreamURL: "https://stream.example/old",
			LastTitle:     "Old Song",
		},
		streamVideoByURL: map[string]youtube.Video{
			"https://stream.example/new": {ID: "new-id", Title: "New Song"},
		},
	}

	app.syncLastPlayedFromSongFile("https://stream.example/new")

	if app.lastPlayed == nil || app.lastPlayed.ID != "new-id" {
		t.Fatalf("expected synced last played from stream map, got %+v", app.lastPlayed)
	}
	if app.state.LastVideoID != "new-id" {
		t.Fatalf("expected state last video id update, got %q", app.state.LastVideoID)
	}
}

func TestParseAutoplayModeAliases(t *testing.T) {
	mode, ok := parseAutoplayMode("playlist")
	if !ok || mode != autoplayResults {
		t.Fatalf("expected playlist alias to map to autoplayResults, got mode=%v ok=%v", mode, ok)
	}

	mode, ok = parseAutoplayMode("results")
	if !ok || mode != autoplayResults {
		t.Fatalf("expected legacy results alias to map to autoplayResults, got mode=%v ok=%v", mode, ok)
	}
}
