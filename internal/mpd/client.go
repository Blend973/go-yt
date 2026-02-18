package mpd

import (
	"fmt"
	"strconv"
	"sync"
	"time"

	gompd "github.com/fhs/gompd/v2/mpd"
)

// Client provides a small thread-safe MPD API for the TUI.
type Client struct {
	addr     string
	password string

	mu   sync.Mutex
	conn *gompd.Client
}

func New(addr, password string) *Client {
	return &Client{addr: addr, password: password}
}

func (c *Client) connect() error {
	if c.conn != nil {
		return nil
	}

	var (
		conn *gompd.Client
		err  error
	)
	if c.password == "" {
		conn, err = gompd.Dial("tcp", c.addr)
	} else {
		conn, err = gompd.DialAuthenticated("tcp", c.addr, c.password)
	}
	if err != nil {
		return fmt.Errorf("mpd dial: %w", err)
	}
	c.conn = conn
	return nil
}

func (c *Client) withConn(fn func(*gompd.Client) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.connect(); err != nil {
		return err
	}
	if err := fn(c.conn); err != nil {
		if closeErr := c.conn.Close(); closeErr == nil {
			c.conn = nil
		}
		return err
	}
	return nil
}

func (c *Client) Play() error {
	return c.withConn(func(conn *gompd.Client) error {
		return conn.Play(-1)
	})
}

func (c *Client) Stop() error {
	return c.withConn(func(conn *gompd.Client) error {
		return conn.Stop()
	})
}

func (c *Client) Pause(pause bool) error {
	return c.withConn(func(conn *gompd.Client) error {
		return conn.Pause(pause)
	})
}

func (c *Client) SetVolume(volume int) error {
	return c.withConn(func(conn *gompd.Client) error {
		return conn.SetVolume(volume)
	})
}

func (c *Client) SeekRelative(seconds int) error {
	return c.withConn(func(conn *gompd.Client) error {
		return conn.SeekCur(time.Duration(seconds)*time.Second, true)
	})
}

func (c *Client) AddAndPlay(url string) error {
	return c.withConn(func(conn *gompd.Client) error {
		if err := conn.Add(url); err != nil {
			return err
		}
		playlist, err := conn.PlaylistInfo(-1, -1)
		if err != nil {
			return err
		}
		if len(playlist) == 0 {
			return conn.Play(-1)
		}
		lastID, err := strconv.Atoi(playlist[len(playlist)-1]["Id"])
		if err != nil {
			return conn.Play(-1)
		}
		return conn.PlayID(lastID)
	})
}

func (c *Client) Add(url string) error {
	return c.withConn(func(conn *gompd.Client) error {
		return conn.Add(url)
	})
}

func (c *Client) Status() (gompd.Attrs, error) {
	var out gompd.Attrs
	err := c.withConn(func(conn *gompd.Client) error {
		attrs, err := conn.Status()
		if err != nil {
			return err
		}
		out = attrs
		return nil
	})
	return out, err
}

func (c *Client) CurrentSong() (gompd.Attrs, error) {
	var out gompd.Attrs
	err := c.withConn(func(conn *gompd.Client) error {
		attrs, err := conn.CurrentSong()
		if err != nil {
			return err
		}
		out = attrs
		return nil
	})
	return out, err
}

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}
