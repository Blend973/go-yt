package ui

import (
	"context"
	"testing"
	"time"
)

func TestSeekWorkerCoalescesBurst(t *testing.T) {
	app := &App{
		seekReqCh:  make(chan int, 16),
		seekWindow: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.ctx = ctx

	applied := make(chan int, 2)
	app.seekCommand = func(seconds int) error {
		applied <- seconds
		return nil
	}

	go app.runSeekWorker()

	app.seekBy(5)
	app.seekBy(5)
	app.seekBy(-5)

	select {
	case got := <-applied:
		if got != 5 {
			t.Fatalf("expected coalesced seek of 5s, got %d", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for coalesced seek")
	}

	select {
	case got := <-applied:
		t.Fatalf("unexpected extra seek command: %d", got)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestSeekWorkerSendsSeparateCommandsAcrossWindow(t *testing.T) {
	app := &App{
		seekReqCh:  make(chan int, 16),
		seekWindow: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.ctx = ctx

	applied := make(chan int, 4)
	app.seekCommand = func(seconds int) error {
		applied <- seconds
		return nil
	}

	go app.runSeekWorker()

	app.seekBy(5)
	time.Sleep(60 * time.Millisecond)
	app.seekBy(-5)

	select {
	case got := <-applied:
		if got != 5 {
			t.Fatalf("expected first seek 5s, got %d", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for first seek")
	}

	select {
	case got := <-applied:
		if got != -5 {
			t.Fatalf("expected second seek -5s, got %d", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for second seek")
	}
}
