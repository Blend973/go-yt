# go-yt

`go-yt` is a dark, modern terminal music player built with `tcell`.
It searches YouTube natively, extracts audio stream URLs, and hands playback to MPD.

## Features

- Native YouTube search parsing (no browser automation)
- Mode-based autoplay: off, playlist sequence, related
- Persistent autoplay mode and now-playing resume on restart
- Local playlist with keyboard-driven queue control
- Rich result rows: title + channel + views + upload date + duration
- Live playback telemetry in UI (elapsed/total time + current volume)
- MPD playback backend for low-latency streaming
- Stream URL cache persisted to disk (24h TTL) for faster repeat plays

## Requirements

- Go 1.22+
- MPD running and reachable (default `127.0.0.1:6600`)
- MPD configured to allow HTTP stream playback
- `yt-dlp` installed (required; used for stream URL extraction)

## Clone

```bash
git clone https://github.com/Blend973/go-yt.git
```

## Build

```bash
go build -o go-yt ./cmd/go-yt/
```

## Run

```bash
go-yt
```

Optional flags:

```bash
go-yt --mpd-addr 127.0.0.1:6600 --mpd-password secret
```

Environment variables:

- `GOYT_MPD_ADDR`
- `GOYT_MPD_PASSWORD`

## Controls

- `/` focus search
- `Enter` search (search box) / play (results or playlist)
- `Tab` cycle focus (search -> results -> playlist)
- `h/l` switch between results and playlist panes
- `j/k` navigate lists (also arrow keys)
- `gg` jump to top in current list
- `G` jump to bottom in current list
- `a` cycle autoplay mode (`off -> playlist -> related`, default is `related`, persisted)
- `e` add selected result to playlist
- `r` load related tracks from selected result
- `d` remove selected playlist item
- `space` toggle pause/resume
- `[` seek `-5s`
- `]` seek `+5s`
- `-` / `+` volume down/up
- `n` app-level next (playlist autoplay mode advances results; otherwise playlist)
- `s` stop MPD playback
- `q` quit
