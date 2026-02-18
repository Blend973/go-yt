package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

const (
	youtubeBaseURL = "https://www.youtube.com"
	defaultLimit   = 30
)

var errInitialDataNotFound = errors.New("youtube initial data not found")

// Service fetches and parses YouTube metadata natively.
type Service struct {
	httpClient   *http.Client
	ytDlpPath    string
	ytDlpTimeout time.Duration
	relatedMixFn func(context.Context, string, int) ([]Video, error)
}

func NewService() *Service {
	ytDlpPath, _ := exec.LookPath("yt-dlp")
	return &Service{
		httpClient:   &http.Client{Timeout: 12 * time.Second},
		ytDlpPath:    ytDlpPath,
		ytDlpTimeout: 10 * time.Second,
	}
}

func (s *Service) Search(ctx context.Context, query string, limit int) ([]Video, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultLimit
	}

	u := fmt.Sprintf("%s/results?search_query=%s", youtubeBaseURL, url.QueryEscape(query))
	body, err := s.getPage(ctx, u)
	if err != nil {
		return nil, err
	}

	payload, err := extractInitialData(body)
	if err != nil {
		return nil, err
	}

	return parseVideosFromInitialData(payload, limit, map[string]struct{}{"videoRenderer": {}}), nil
}

func (s *Service) Related(ctx context.Context, videoID string, limit int) ([]Video, error) {
	if strings.TrimSpace(videoID) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}

	u := fmt.Sprintf("%s/watch?v=%s", youtubeBaseURL, url.QueryEscape(videoID))
	body, err := s.getPage(ctx, u)
	if err != nil {
		return nil, err
	}

	payload, err := extractInitialData(body)
	if err != nil {
		return nil, err
	}

	return parseVideosFromInitialData(payload, limit, map[string]struct{}{
		"compactVideoRenderer": {},
		"videoRenderer":        {},
	}), nil
}

func (s *Service) getPage(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("youtube request failed: %s", resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func extractInitialData(page []byte) ([]byte, error) {
	html := string(page)
	markers := []string{
		"var ytInitialData = ",
		"window[\"ytInitialData\"] = ",
	}

	for _, marker := range markers {
		idx := strings.Index(html, marker)
		if idx < 0 {
			continue
		}
		start := idx + len(marker)
		for start < len(html) && html[start] != '{' {
			start++
		}
		if start >= len(html) {
			continue
		}

		depth := 0
		inString := false
		escaped := false
		for i := start; i < len(html); i++ {
			ch := html[i]
			if inString {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == '"' {
					inString = false
				}
				continue
			}

			if ch == '"' {
				inString = true
				continue
			}
			if ch == '{' {
				depth++
				continue
			}
			if ch == '}' {
				depth--
				if depth == 0 {
					return []byte(html[start : i+1]), nil
				}
			}
		}
	}

	return nil, errInitialDataNotFound
}

func parseVideosFromInitialData(payload []byte, limit int, rendererKeys map[string]struct{}) []Video {
	var root any
	if err := json.Unmarshal(payload, &root); err != nil {
		return nil
	}

	results := make([]Video, 0, limit)
	seen := make(map[string]struct{}, limit)
	walkRenderers(root, rendererKeys, func(renderer map[string]any) {
		if len(results) >= limit {
			return
		}
		v := parseVideoRenderer(renderer)
		if v.ID == "" || v.Title == "" {
			return
		}
		if _, ok := seen[v.ID]; ok {
			return
		}
		seen[v.ID] = struct{}{}
		results = append(results, v)
	})

	return results
}

func walkRenderers(node any, rendererKeys map[string]struct{}, emit func(map[string]any)) {
	switch typed := node.(type) {
	case map[string]any:
		for key, v := range typed {
			if _, ok := rendererKeys[key]; ok {
				if renderer, ok := v.(map[string]any); ok {
					emit(renderer)
				}
			}
			walkRenderers(v, rendererKeys, emit)
		}
	case []any:
		for _, v := range typed {
			walkRenderers(v, rendererKeys, emit)
		}
	}
}

func parseVideoRenderer(renderer map[string]any) Video {
	videoID, _ := renderer["videoId"].(string)
	title := readText(renderer["title"])
	channel := readText(renderer["ownerText"])
	if channel == "" {
		channel = readText(renderer["shortBylineText"])
	}
	duration := readText(renderer["lengthText"])
	views := readText(renderer["viewCountText"])
	if views == "" {
		views = readText(renderer["shortViewCountText"])
	}
	uploadDate := readText(renderer["publishedTimeText"])

	if duration == "" {
		duration = "LIVE"
	}
	if views == "" {
		views = "-"
	}
	if uploadDate == "" {
		uploadDate = "-"
	}
	if channel == "" {
		channel = "Unknown"
	}

	return Video{
		ID:         videoID,
		Title:      title,
		Channel:    channel,
		Duration:   duration,
		Views:      views,
		UploadDate: uploadDate,
	}
}

func readText(node any) string {
	m, ok := node.(map[string]any)
	if !ok {
		return ""
	}
	if simple, ok := m["simpleText"].(string); ok {
		return strings.TrimSpace(simple)
	}
	runs, ok := m["runs"].([]any)
	if !ok || len(runs) == 0 {
		return ""
	}

	parts := make([]string, 0, len(runs))
	for _, item := range runs {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text, _ := rm["text"].(string)
		text = strings.TrimSpace(text)
		if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}
