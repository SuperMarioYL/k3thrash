package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SuperMarioYL/k3thrash/internal/procio"
	"github.com/SuperMarioYL/k3thrash/internal/tokensource"
	"github.com/SuperMarioYL/k3thrash/internal/topo"
	"github.com/SuperMarioYL/k3thrash/internal/trace"
)

// writeExampleTrace writes a small finalized trace to path so report tests +
// the demo can consume it without a live K3 pid.
func writeExampleTrace(t *testing.T, path string) {
	t.Helper()
	tt := topo.KimiK3()
	tr := trace.New("kimi-k3", 4242, tt)
	now := time.Now().UTC().Truncate(time.Second)
	tr.StartedAt = now
	baseline := 25_000_000_000.0
	// Simulate a pathological-thrash run: 3× baseline per token.
	tr.Append(trace.Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(trace.Sample{T: now.Add(100 * time.Millisecond), ReadBytes: uint64(3 * baseline), TokensSoFar: 1})
	tr.Append(trace.Sample{T: now.Add(200 * time.Millisecond), ReadBytes: uint64(6 * baseline), TokensSoFar: 2})
	tr.Append(trace.Sample{T: now.Add(300 * time.Millisecond), ReadBytes: uint64(9 * baseline), TokensSoFar: 3})
	tr.Append(trace.Sample{T: now.Add(400 * time.Millisecond), ReadBytes: uint64(12 * baseline), TokensSoFar: 4})
	tr.Finalize()
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("write trace: %v", err)
	}
}

func TestReportCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trace.json")
	writeExampleTrace(t, path)

	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{path})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("report command: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"k3thrash report",
		"verdict",
		"re-read rate",
		"pathological thrash",
		"sparkline",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report output missing %q\n--- output ---\n%s", want, got)
		}
	}
	if !strings.ContainsAny(got, "▁▂▃▄▅▆▇█") {
		t.Errorf("report output has no sparkline runes\n%s", got)
	}
}

func TestReportCommandFinalizesUnfinalized(t *testing.T) {
	// A trace that was never Finalize()d should still produce a report
	// (best-effort verdict), not a panic / empty block.
	dir := t.TempDir()
	path := filepath.Join(dir, "raw.json")
	tt := topo.KimiK3()
	tr := trace.New("kimi-k3", 1, tt)
	now := time.Now().UTC().Truncate(time.Second)
	tr.StartedAt = now
	tr.Append(trace.Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(trace.Sample{T: now.Add(time.Second), ReadBytes: 1_610_612_736, TokensSoFar: 1})
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("write: %v", err)
	}

	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{path})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("report command: %v", err)
	}
	if !strings.Contains(out.String(), "k3thrash report") {
		t.Errorf("unfinalized report did not render\n%s", out.String())
	}
}

func TestReportCommandBadPath(t *testing.T) {
	cmd := newReportCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"/nonexistent/trace.json"})
	err := cmd.ExecuteContext(context.Background())
	if err == nil {
		t.Fatal("expected error for missing trace file, got nil")
	}
}

func TestReportCommandRejectsNonTrace(t *testing.T) {
	// v0.3.0 rendered a full "healthy warmup" report for any JSON object, so a
	// mistyped path or a truncated trace produced a publishable fake diagnosis.
	path := filepath.Join(t.TempDir(), "not-a-trace.json")
	if err := os.WriteFile(path, []byte(`{"unrelated": true}`), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{path})
	err := cmd.ExecuteContext(context.Background())
	if err == nil {
		t.Fatalf("report accepted a non-trace document and printed:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "not a k3thrash trace") {
		t.Errorf("error = %q, want the trace contract named", err)
	}
}

func TestRootVersion(t *testing.T) {
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--version"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("root --version: %v", err)
	}
	if !strings.Contains(out.String(), "k3thrash") {
		t.Errorf("version output = %q, want k3thrash version", out.String())
	}
	// --version must print the Version var (the surface goreleaser overrides
	// via ldflags), not a stale hardcoded string.
	if !strings.Contains(out.String(), Version) {
		t.Errorf("version output = %q, want it to contain %q", out.String(), Version)
	}
}

func TestAttachRejectsBadTopo(t *testing.T) {
	// Cross-platform: bad topo name fails before the Linux-only sampler is built.
	cmd := newAttachCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--pid", "1", "--expert-topo", "deepseek-v3"})
	err := cmd.ExecuteContext(context.Background())
	if err == nil {
		t.Fatal("expected error for unknown --expert-topo, got nil")
	}
	if !strings.Contains(err.Error(), "deepseek-v3") {
		t.Errorf("error should name the bad topo: %v", err)
	}
}

// Ensure the cobra root wires subcommands without panic.
func TestRootHasSubcommands(t *testing.T) {
	root := newRoot()
	subs := root.Commands()
	names := make(map[string]bool)
	for _, c := range subs {
		names[c.Name()] = true
	}
	for _, want := range []string{"attach", "report"} {
		if !names[want] {
			t.Errorf("root missing %q subcommand", want)
		}
	}
}

// fakeSampler feeds a fixed sequence of IOSamples then a terminal error, so
// the pid-death path (sampler failing mid-attach) is testable on any host.
type fakeSampler struct {
	samples []procio.IOSample
	err     error
	n       int
}

func (f *fakeSampler) Read() (procio.IOSample, error) {
	if f.n < len(f.samples) {
		s := f.samples[f.n]
		f.n++
		return s, nil
	}
	return procio.IOSample{}, f.err
}

func (*fakeSampler) Close() error { return nil }

func TestSampleInterval(t *testing.T) {
	cases := []struct {
		ms      int
		wantDur time.Duration
		wantHz  int
	}{
		{0, 100 * time.Millisecond, 10}, // v0.1.0 divided by zero here
		{-200, 100 * time.Millisecond, 10},
		{50, 50 * time.Millisecond, 20},
		{100, 100 * time.Millisecond, 10},
		{250, 250 * time.Millisecond, 4},
		{1000, time.Second, 1},
	}
	for _, c := range cases {
		gotDur, gotHz := sampleInterval(c.ms)
		if gotDur != c.wantDur || gotHz != c.wantHz {
			t.Errorf("sampleInterval(%d) = (%v, %d Hz), want (%v, %d Hz)",
				c.ms, gotDur, gotHz, c.wantDur, c.wantHz)
		}
	}
}

func TestSampleLoopPersistsTraceOnSamplerError(t *testing.T) {
	// The K3 pid dying mid-attach (sampler read error) must still write the
	// captured trace — v0.1.0 returned the error and lost the whole session.
	dir := t.TempDir()
	out := filepath.Join(dir, "trace.json")
	now := time.Now().UTC()
	fs := &fakeSampler{
		samples: []procio.IOSample{
			{T: now, ReadBytes: 0},
			{T: now.Add(10 * time.Millisecond), ReadBytes: 3_000_000_000},
			{T: now.Add(20 * time.Millisecond), ReadBytes: 6_000_000_000},
		},
		err: errors.New("pid gone"),
	}
	tr := trace.New("kimi-k3", 123, topo.KimiK3())

	err := sampleLoop(context.Background(), fs, nil, tr, out, 5*time.Millisecond, false)
	if err == nil || !strings.Contains(err.Error(), "pid gone") {
		t.Fatalf("err = %v, want the sampler error surfaced", err)
	}

	loaded, rerr := trace.ReadFile(out)
	if rerr != nil {
		t.Fatalf("trace was not persisted on pid death: %v", rerr)
	}
	if len(loaded.Samples) != 3 {
		t.Errorf("persisted samples = %d, want 3", len(loaded.Samples))
	}
	if loaded.FinalVerdict == nil {
		t.Error("persisted trace has no final verdict")
	}
}

func TestAttachContextCancelsOnSIGHUP(t *testing.T) {
	// SSH disconnect / terminal close delivers SIGHUP; the default action
	// would terminate the process before any deferred persist runs (v0.2.0
	// lost the whole captured session on that path). The signal must be
	// captured and cancel the context instead.
	ctx, stop := attachContext(context.Background(), 0)
	defer stop()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatalf("send SIGHUP: %v", err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("attachContext did not cancel on SIGHUP")
	}
}

func TestAttachContextZeroDurationDoesNotExpire(t *testing.T) {
	// --duration 0 (default) keeps the run-until-interrupt behavior.
	ctx, stop := attachContext(context.Background(), 0)
	defer stop()
	select {
	case <-ctx.Done():
		t.Fatal("attachContext(0) expired without a signal")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAttachContextTimeoutPersistsTrace(t *testing.T) {
	// --duration expiry lands in the same ctx.Done branch as Ctrl-C: the
	// trace must be written even though the sampler never fails and no
	// signal arrives.
	dir := t.TempDir()
	out := filepath.Join(dir, "trace.json")
	now := time.Now().UTC()
	samples := make([]procio.IOSample, 0, 200)
	for i := 0; i < 200; i++ {
		samples = append(samples, procio.IOSample{T: now.Add(time.Duration(i) * 5 * time.Millisecond), ReadBytes: uint64(i) * 1_000})
	}
	fs := &fakeSampler{samples: samples, err: errors.New("never reached")}
	tr := trace.New("kimi-k3", 456, topo.KimiK3())

	ctx, stop := attachContext(context.Background(), 30*time.Millisecond)
	defer stop()
	if err := sampleLoop(ctx, fs, nil, tr, out, 5*time.Millisecond, false); err != nil {
		t.Fatalf("sampleLoop on duration expiry: %v", err)
	}
	loaded, rerr := trace.ReadFile(out)
	if rerr != nil {
		t.Fatalf("trace was not persisted on duration expiry: %v", rerr)
	}
	if len(loaded.Samples) < 2 {
		t.Errorf("persisted samples = %d, want at least 2 captured before expiry", len(loaded.Samples))
	}
	if loaded.FinalVerdict == nil {
		t.Error("persisted trace has no final verdict")
	}
}

func TestSampleLoopPersistsTraceOnCancel(t *testing.T) {
	// Ctrl-C (ctx cancel) must write the trace and return nil.
	dir := t.TempDir()
	out := filepath.Join(dir, "trace.json")
	now := time.Now().UTC()
	samples := make([]procio.IOSample, 0, 100)
	for i := 0; i < 100; i++ {
		samples = append(samples, procio.IOSample{T: now.Add(time.Duration(i) * 5 * time.Millisecond), ReadBytes: uint64(i) * 1_000})
	}
	fs := &fakeSampler{samples: samples, err: errors.New("never reached")}
	ctx, cancel := context.WithCancel(context.Background())
	tr := trace.New("kimi-k3", 321, topo.KimiK3())

	go func() {
		time.Sleep(25 * time.Millisecond)
		cancel()
	}()
	if err := sampleLoop(ctx, fs, nil, tr, out, 5*time.Millisecond, false); err != nil {
		t.Fatalf("sampleLoop on cancel: %v", err)
	}
	loaded, rerr := trace.ReadFile(out)
	if rerr != nil {
		t.Fatalf("trace was not persisted on cancel: %v", rerr)
	}
	if len(loaded.Samples) < 2 {
		t.Errorf("persisted samples = %d, want at least 2 captured before cancel", len(loaded.Samples))
	}
	if loaded.FinalVerdict == nil {
		t.Error("persisted trace has no final verdict")
	}
}

// llamaPerfPrompt / llamaPerfEval render the stock llama.cpp perf lines the
// tokensource parses (the pair reports 1034 tokens).
func llamaPerfPrompt(tokens int) string {
	return fmt.Sprintf("print_timings: prompt eval time =    906.02 ms / %5d tokens (   26.65 ms per token,   37.53 tokens per second)\n", tokens)
}

func llamaPerfEval(runs int) string {
	return fmt.Sprintf("print_timings:        eval time =  31680.83 ms / %5d runs   (   31.68 ms per token,   31.56 tokens per second)\n", runs)
}

// captureStdio redirects the process's stdout/stderr to a temp file for the
// duration of fn and returns what was written.
func captureStdio(t *testing.T, fn func()) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdio.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create stdio capture: %v", err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = f, f
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		f.Close()
	}()
	fn()
	if err := f.Sync(); err != nil {
		t.Fatalf("sync stdio capture: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stdio capture: %v", err)
	}
	return string(b)
}

func countLinesContaining(s, substr string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

func manyIOSamples(n int) []procio.IOSample {
	now := time.Now().UTC()
	samples := make([]procio.IOSample, 0, n)
	for i := 0; i < n; i++ {
		samples = append(samples, procio.IOSample{
			T:         now.Add(time.Duration(i) * 5 * time.Millisecond),
			ReadBytes: uint64(i) * 1_000,
		})
	}
	return samples
}

func TestSampleLoopReportsTokenSourceEnd(t *testing.T) {
	// A producer that closes after one perf block is a normal end: attach says
	// so once (naming the count), keeps capturing to the window end, persists a
	// readable trace and returns nil. v0.4.0 froze the counter silently.
	out := filepath.Join(t.TempDir(), "trace.json")
	pr, pw := io.Pipe()
	tl := tokensource.NewFromReader(pr)
	defer tl.Close()
	go func() {
		io.WriteString(pw, llamaPerfPrompt(34))
		io.WriteString(pw, llamaPerfEval(1000))
		pw.Close()
	}()

	fs := &fakeSampler{samples: manyIOSamples(100), err: errors.New("never reached")}
	tr := trace.New("kimi-k3", 123, topo.KimiK3())
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	var loopErr error
	log := captureStdio(t, func() {
		loopErr = sampleLoop(ctx, fs, tl, tr, out, 10*time.Millisecond, false)
	})
	if loopErr != nil {
		t.Fatalf("sampleLoop on a clean token-source end: %v", loopErr)
	}
	if n := countLinesContaining(log, "token source"); n != 1 {
		t.Fatalf("stderr has %d token-source lines, want exactly 1\n--- log ---\n%s", n, log)
	}
	if !strings.Contains(log, "token source ended at 1034 tokens") {
		t.Errorf("token-source line does not name the final count\n--- log ---\n%s", log)
	}
	loaded, rerr := trace.ReadFile(out)
	if rerr != nil {
		t.Fatalf("trace was not persisted on a clean token-source end: %v", rerr)
	}
	if len(loaded.Samples) < 2 {
		t.Errorf("persisted samples = %d, want at least 2", len(loaded.Samples))
	}
	if loaded.FinalVerdict == nil {
		t.Error("persisted trace has no final verdict")
	}
}

func TestSampleLoopSurfacesTokenSourceError(t *testing.T) {
	// An over-long line kills the token stream. The capture must be persisted
	// first and the error then surfaced naming the source and its count.
	dir := t.TempDir()
	logPath := filepath.Join(dir, "decode.log")
	content := llamaPerfPrompt(34) + llamaPerfEval(1000) + strings.Repeat("x", (1<<20)+16)
	if err := os.WriteFile(logPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write token source: %v", err)
	}
	tl, err := tokensource.New(logPath)
	if err != nil {
		t.Fatalf("tokensource.New: %v", err)
	}
	defer tl.Close()

	out := filepath.Join(dir, "trace.json")
	fs := &fakeSampler{samples: manyIOSamples(100), err: errors.New("never reached")}
	tr := trace.New("kimi-k3", 456, topo.KimiK3())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var loopErr error
	captureStdio(t, func() {
		loopErr = sampleLoop(ctx, fs, tl, tr, out, 10*time.Millisecond, false)
	})
	if loopErr == nil {
		t.Fatal("sampleLoop swallowed the token-source error")
	}
	for _, want := range []string{"token source", "1034"} {
		if !strings.Contains(loopErr.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", loopErr, want)
		}
	}
	// The trace must already be on disk when the error is returned.
	if _, rerr := trace.ReadFile(out); rerr != nil {
		t.Fatalf("trace was not persisted before the token-source error: %v", rerr)
	}
}
