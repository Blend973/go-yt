package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/user/go-yt/internal/ui"
)

func main() {
	mpdAddr := flag.String("mpd-addr", getenv("GOYT_MPD_ADDR", "127.0.0.1:6600"), "MPD host:port")
	mpdPassword := flag.String("mpd-password", os.Getenv("GOYT_MPD_PASSWORD"), "MPD password (optional)")
	flag.Parse()

	app := ui.New(ui.Config{
		MPDAddr:     *mpdAddr,
		MPDPassword: *mpdPassword,
	})

	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "go-yt error:", err)
		os.Exit(1)
	}
}

func getenv(key, fallback string) string {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	return v
}
