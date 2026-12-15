//go:build linux

package main

import (
	"context"
	"io"
	"os"
	"testing"
	"time"
)

// TestCloseUnblocksFIFORead pins the Ctrl-C shutdown guarantee on the platform
// attach targets: a producer that keeps its FIFO write end open — the
// documented `llama-cli ... 2> /tmp/k3.fifo` setup — must not make Close (and
// therefore attach shutdown) wait for the producer to hang up.
//
// The assertion is Linux-only because the contract rests on the read
// descriptor being pollable. Go 1.24 opens S_IFIFO read ends non-pollable on
// darwin/ios (os/file_unix.go), where close(2) cannot interrupt a blocked
// read; Linux opens them non-blocking through the runtime poller, so Close
// evicts the pending read. attach itself is Linux-only.
func TestCloseUnblocksFIFORead(t *testing.T) {
	fifo := mustMkfifo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	wrote := make(chan struct{})
	release := make(chan struct{})
	writerErr := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			writerErr <- err
			return
		}
		defer f.Close()
		if _, err := io.WriteString(f, llamaPerfPrompt(34)+llamaPerfEval(1000)); err != nil {
			writerErr <- err
			return
		}
		close(wrote)
		// Hold the write end open: Close must wake the pending read instead of
		// waiting for this producer to hang up.
		<-release
		writerErr <- nil
	}()

	tl, err := openTokenSource(ctx, fifo)
	if err != nil {
		t.Fatalf("openTokenSource with a live writer: %v", err)
	}
	if tl == nil {
		t.Fatal("openTokenSource returned no tailer although a writer appeared")
	}
	select {
	case <-wrote:
	case werr := <-writerErr:
		t.Fatalf("fifo writer: %v", werr)
	}
	if err := tl.Close(); err != nil {
		t.Errorf("tailer Close: %v", err)
	}
	close(release)
	if werr := <-writerErr; werr != nil {
		t.Fatalf("fifo writer: %v", werr)
	}
}
