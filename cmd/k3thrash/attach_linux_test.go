//go:build linux

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SuperMarioYL/k3thrash/internal/trace"
)

// TestRunAttachWriterlessFIFOHonoursDuration is the end-to-end --duration
// guarantee on the platform attach targets: a leftover `2> /tmp/k3.fifo` with
// no writer blocks open(2), so earlier releases hung with no banner, no trace
// and no deadline. The capture must end at the 1s window, write a valid
// zero-sample trace and print exactly one token-source warning.
func TestRunAttachWriterlessFIFOHonoursDuration(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "k3.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	out := filepath.Join(t.TempDir(), "trace.json")

	start := time.Now()
	var runErr error
	log := captureStdio(t, func() {
		runErr = runAttach(os.Getpid(), "kimi-k3", fifo, out, 100, 1, false)
	})
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("runAttach took %v, want the 1s window to end it", elapsed)
	}
	if runErr != nil {
		t.Fatalf("runAttach on a writer-less fifo: %v", runErr)
	}
	if n := countLinesContaining(log, "token source"); n != 1 {
		t.Errorf("stderr has %d token-source lines, want exactly 1\n--- log ---\n%s", n, log)
	}
	if !strings.Contains(log, "wrote "+out) {
		t.Errorf("stderr does not report the written trace\n--- log ---\n%s", log)
	}
	loaded, err := trace.ReadFile(out)
	if err != nil {
		t.Fatalf("trace was not persisted: %v", err)
	}
	if len(loaded.Samples) != 0 {
		t.Errorf("persisted samples = %d, want 0 (the open never returned)", len(loaded.Samples))
	}
}

// TestRunAttachLiveWriterCapturesSamples is the control: with a writer that
// holds the FIFO open the open returns and the 1s window captures samples.
func TestRunAttachLiveWriterCapturesSamples(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "k3.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	out := filepath.Join(t.TempDir(), "trace.json")

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer f.Close()
		io.WriteString(f, llamaPerfPrompt(34)+llamaPerfEval(1000))
		// Hold the write end open for the whole capture window.
		time.Sleep(1500 * time.Millisecond)
	}()

	var runErr error
	log := captureStdio(t, func() {
		runErr = runAttach(os.Getpid(), "kimi-k3", fifo, out, 100, 1, false)
	})
	<-writerDone
	if runErr != nil {
		t.Fatalf("runAttach with a live writer: %v", runErr)
	}
	loaded, err := trace.ReadFile(out)
	if err != nil {
		t.Fatalf("trace was not persisted: %v", err)
	}
	if len(loaded.Samples) == 0 {
		t.Errorf("persisted no samples; stderr:\n%s", log)
	}
}
