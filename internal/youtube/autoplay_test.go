package youtube

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRelatedForAutoplay_PrefersMixCandidates(t *testing.T) {
	s := &Service{
		relatedMixFn: func(ctx context.Context, videoID string, limit int) ([]Video, error) {
			return []Video{
				{ID: videoID, Title: "Current"},
				{ID: "next-1", Title: "Next One"},
				{ID: "next-1", Title: "Dup"},
				{ID: "next-2", Title: "Next Two"},
			}, nil
		},
	}

	got, err := s.RelatedForAutoplay(context.Background(), "cur", 2)
	if err != nil {
		t.Fatalf("RelatedForAutoplay returned error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(got))
	}
	if got[0].ID != "next-1" || got[1].ID != "next-2" {
		t.Fatalf("unexpected candidates: %+v", got)
	}
}

func TestRelatedForAutoplay_FallsBackToParsedRelated(t *testing.T) {
	html := `<!doctype html><html><body><script>var ytInitialData = {"contents":{"twoColumnWatchNextResults":{"secondaryResults":{"secondaryResults":{"results":[{"compactVideoRenderer":{"videoId":"fallback123","title":{"simpleText":"Fallback Title"},"shortBylineText":{"runs":[{"text":"Fallback Channel"}]}}}]}}}}};</script></body></html>`
	s := &Service{
		relatedMixFn: func(ctx context.Context, videoID string, limit int) ([]Video, error) {
			return nil, context.DeadlineExceeded
		},
		httpClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(html)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}

	got, err := s.RelatedForAutoplay(context.Background(), "cur", 5)
	if err != nil {
		t.Fatalf("RelatedForAutoplay returned error: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected fallback related candidates")
	}
	if got[0].ID != "fallback123" {
		t.Fatalf("expected fallback id, got %+v", got[0])
	}
}

func TestExtractVideoIDFromYTValue(t *testing.T) {
	if got := extractVideoIDFromYTValue("https://www.youtube.com/watch?v=abc123"); got != "abc123" {
		t.Fatalf("expected abc123, got %q", got)
	}
	if got := extractVideoIDFromYTValue("abc123"); got != "abc123" {
		t.Fatalf("expected abc123, got %q", got)
	}
}
