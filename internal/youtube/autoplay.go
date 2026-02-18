package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// RelatedForAutoplay returns related candidates suited for autoplay.
// It first uses YouTube Mix via yt-dlp, then falls back to HTML parsing.
func (s *Service) RelatedForAutoplay(ctx context.Context, videoID string, limit int) ([]Video, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}

	var (
		mixErr error
		out    []Video
	)
	if s.relatedMixFn != nil {
		out, mixErr = s.relatedMixFn(ctx, videoID, limit)
	} else {
		out, mixErr = s.relatedFromMix(ctx, videoID, limit)
	}
	out = filterAutoplayCandidates(out, videoID, limit)
	if len(out) > 0 {
		return out, nil
	}

	fallback, relErr := s.Related(ctx, videoID, limit)
	fallback = filterAutoplayCandidates(fallback, videoID, limit)
	if len(fallback) > 0 {
		return fallback, nil
	}

	if mixErr != nil {
		return nil, mixErr
	}
	if relErr != nil {
		return nil, relErr
	}
	return nil, nil
}

func filterAutoplayCandidates(videos []Video, currentID string, limit int) []Video {
	if len(videos) == 0 || limit <= 0 {
		return nil
	}
	out := make([]Video, 0, limit)
	seen := make(map[string]struct{}, limit)
	for _, v := range videos {
		id := strings.TrimSpace(v.ID)
		if id == "" || id == currentID {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if strings.TrimSpace(v.Title) == "" {
			v.Title = "Unknown"
		}
		if strings.TrimSpace(v.Channel) == "" {
			v.Channel = "Unknown"
		}
		if strings.TrimSpace(v.Duration) == "" {
			v.Duration = "-"
		}
		if strings.TrimSpace(v.Views) == "" {
			v.Views = "-"
		}
		if strings.TrimSpace(v.UploadDate) == "" {
			v.UploadDate = "-"
		}
		out = append(out, v)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *Service) relatedFromMix(ctx context.Context, videoID string, limit int) ([]Video, error) {
	if s.ytDlpPath == "" {
		return nil, errors.New("yt-dlp not found in PATH")
	}
	if limit <= 0 {
		limit = 20
	}

	timeout := s.ytDlpTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	mixURL := fmt.Sprintf("%s/watch?v=%s&list=RD%s", youtubeBaseURL, url.QueryEscape(videoID), url.QueryEscape(videoID))
	playlistEnd := strconv.Itoa(limit + 2)

	cmd := exec.CommandContext(
		cmdCtx,
		s.ytDlpPath,
		mixURL,
		"-J",
		"--flat-playlist",
		"--playlist-start", "1",
		"--playlist-end", playlistEnd,
		"--no-warnings",
		"--skip-download",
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
		return nil, fmt.Errorf("yt-dlp related mix failed: %s", msg)
	}

	type mixEntry struct {
		ID       string      `json:"id"`
		URL      string      `json:"url"`
		Title    string      `json:"title"`
		Channel  string      `json:"channel"`
		Uploader string      `json:"uploader"`
		Duration interface{} `json:"duration"`
	}
	type mixResponse struct {
		Entries []mixEntry `json:"entries"`
	}
	var payload mixResponse
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		return nil, fmt.Errorf("yt-dlp related mix parse failed: %w", err)
	}

	out := make([]Video, 0, len(payload.Entries))
	for _, e := range payload.Entries {
		id := strings.TrimSpace(e.ID)
		if id == "" {
			id = extractVideoIDFromYTValue(e.URL)
		}
		if id == "" {
			continue
		}
		channel := strings.TrimSpace(e.Channel)
		if channel == "" {
			channel = strings.TrimSpace(e.Uploader)
		}
		if channel == "" {
			channel = "Unknown"
		}
		duration := "-"
		switch v := e.Duration.(type) {
		case float64:
			if v > 0 {
				duration = formatSecondsDuration(int(v + 0.5))
			}
		case int:
			if v > 0 {
				duration = formatSecondsDuration(v)
			}
		}

		out = append(out, Video{
			ID:         id,
			Title:      strings.TrimSpace(e.Title),
			Channel:    channel,
			Duration:   duration,
			Views:      "-",
			UploadDate: "-",
		})
	}
	return out, nil
}

func extractVideoIDFromYTValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		if id := strings.TrimSpace(u.Query().Get("v")); id != "" {
			return id
		}
		return strings.TrimPrefix(strings.TrimSpace(u.Path), "/")
	}
	return raw
}

func formatSecondsDuration(total int) string {
	if total <= 0 {
		return "-"
	}
	min := total / 60
	sec := total % 60
	return fmt.Sprintf("%d:%02d", min, sec)
}
