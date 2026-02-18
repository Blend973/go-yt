package ui

import (
	"context"
	"testing"

	"github.com/user/go-yt/internal/youtube"
)

func TestNextResultIndex_UsesLastPlayed(t *testing.T) {
	results := []youtube.Video{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	last := &youtube.Video{ID: "b"}

	next, ok := nextResultIndex(results, last, 0)
	if !ok {
		t.Fatal("expected next result")
	}
	if next != 2 {
		t.Fatalf("expected 2, got %d", next)
	}
}

func TestNextResultIndex_FallsBackToSelection(t *testing.T) {
	results := []youtube.Video{{ID: "a"}, {ID: "b"}, {ID: "c"}}

	next, ok := nextResultIndex(results, nil, 1)
	if !ok {
		t.Fatal("expected next result")
	}
	if next != 2 {
		t.Fatalf("expected 2, got %d", next)
	}
}

func TestNextResultIndex_EndOfList(t *testing.T) {
	results := []youtube.Video{{ID: "a"}, {ID: "b"}}
	last := &youtube.Video{ID: "b"}

	_, ok := nextResultIndex(results, last, 0)
	if ok {
		t.Fatal("expected no next result")
	}
}

func TestCycleAutoplayMode(t *testing.T) {
	app := &App{autoplay: autoplayOff}

	app.cycleAutoplayMode()
	if app.autoplay != autoplayResults {
		t.Fatalf("expected results mode, got %v", app.autoplay)
	}

	app.cycleAutoplayMode()
	if app.autoplay != autoplayRelated {
		t.Fatalf("expected related mode, got %v", app.autoplay)
	}

	app.cycleAutoplayMode()
	if app.autoplay != autoplayOff {
		t.Fatalf("expected off mode, got %v", app.autoplay)
	}
}

func TestTrackEndedIgnoredAfterManualStop(t *testing.T) {
	app := &App{
		autoplay:        autoplayResults,
		manualStopArmed: true,
		resultSel:       2,
	}

	app.handleAppEvent(trackEnded{})

	if app.manualStopArmed {
		t.Fatal("expected manual stop guard to be consumed")
	}
	if app.resultSel != 2 {
		t.Fatalf("expected selection to remain unchanged, got %d", app.resultSel)
	}
}

func TestAutoplayCandidatesPlaylistMode(t *testing.T) {
	app := &App{
		autoplay: autoplayResults,
		results: []youtube.Video{
			{ID: "a"},
			{ID: "b"},
			{ID: "c"},
			{ID: "d"},
		},
	}

	got := app.autoplayCandidates(youtube.Video{ID: "b"}, 2)
	if len(got) != 2 {
		t.Fatalf("expected 2 candidates, got %d (%+v)", len(got), got)
	}
	if got[0].ID != "c" || got[1].ID != "d" {
		t.Fatalf("unexpected playlist candidates: %+v", got)
	}
}

func TestAutoplayCandidatesRelatedModeFetchesWhenResultsAreSearch(t *testing.T) {
	called := false
	app := &App{
		autoplay:      autoplayRelated,
		resultsSource: resultsSourceSearch,
		results: []youtube.Video{
			{ID: "a"},
			{ID: "b"},
			{ID: "c"},
		},
		relatedForAutoplayFn: func(_ context.Context, videoID string, limit int) ([]youtube.Video, error) {
			called = true
			if videoID != "b" {
				t.Fatalf("expected videoID b, got %q", videoID)
			}
			if limit != 3 {
				t.Fatalf("expected limit 3, got %d", limit)
			}
			return []youtube.Video{{ID: "r1"}, {ID: "r2"}}, nil
		},
	}

	got := app.autoplayCandidates(youtube.Video{ID: "b"}, 3)
	if !called {
		t.Fatal("expected related fetch to be called")
	}
	if len(got) != 2 || got[0].ID != "r1" || got[1].ID != "r2" {
		t.Fatalf("unexpected related candidates: %+v", got)
	}
}

func TestAutoplayCandidatesRelatedModeUsesCurrentRelatedResults(t *testing.T) {
	called := false
	app := &App{
		autoplay:      autoplayRelated,
		resultsSource: resultsSourceRelated,
		results: []youtube.Video{
			{ID: "a"},
			{ID: "b"},
			{ID: "c"},
		},
		relatedForAutoplayFn: func(_ context.Context, _ string, _ int) ([]youtube.Video, error) {
			called = true
			return []youtube.Video{{ID: "x"}}, nil
		},
	}

	got := app.autoplayCandidates(youtube.Video{ID: "b"}, 3)
	if called {
		t.Fatal("expected no related fetch when related list already has next entries")
	}
	if len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("unexpected related-list candidates: %+v", got)
	}
}

func TestMarkAutoplayQueued_Deduplicates(t *testing.T) {
	app := &App{}
	if !app.markAutoplayQueued("abc") {
		t.Fatal("expected first queue mark to succeed")
	}
	if app.markAutoplayQueued("abc") {
		t.Fatal("expected duplicate queue mark to fail")
	}
}
