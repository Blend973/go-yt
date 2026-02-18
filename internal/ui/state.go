package ui

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/user/go-yt/internal/youtube"
)

type appState struct {
	Autoplay      string          `json:"autoplay"`
	LastVideoID   string          `json:"last_video_id,omitempty"`
	LastStreamURL string          `json:"last_stream_url,omitempty"`
	LastTitle     string          `json:"last_title,omitempty"`
	Results       []youtube.Video `json:"results,omitempty"`
	ResultsSource string          `json:"results_source,omitempty"`
	StreamIndex   []streamEntry   `json:"stream_index,omitempty"`
}

type streamEntry struct {
	URL   string        `json:"url"`
	Video youtube.Video `json:"video"`
}

func defaultAppState() appState {
	return appState{Autoplay: autoplayRelated.String()}
}

func loadAppState() appState {
	path, err := appStatePath()
	if err != nil {
		return defaultAppState()
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return defaultAppState()
	}

	var st appState
	if err := json.Unmarshal(raw, &st); err != nil {
		return defaultAppState()
	}
	if _, ok := parseAutoplayMode(st.Autoplay); !ok {
		st.Autoplay = autoplayRelated.String()
	}
	switch st.ResultsSource {
	case "", resultsSourceSearch, resultsSourceRelated:
	default:
		st.ResultsSource = ""
	}
	return st
}

func saveAppState(st appState) error {
	path, err := appStatePath()
	if err != nil {
		return err
	}
	if st.Autoplay == "" {
		st.Autoplay = autoplayRelated.String()
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func appStatePath() (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, "go-yt", "state.json"), nil
}
