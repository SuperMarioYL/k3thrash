package tokensource

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLine(t *testing.T) {
	cases := []struct {
		line   string
		want   uint64
		wantOK bool
	}{
		{"token 1 - id 123 - timing 0.45s", 1, true},
		{"decode: token 412 - 0.31s", 412, true},
		{"n_cur = 7", 7, true},
		{"token=99", 99, true},
		{"print_token 55", 55, true},
		{"Token 1000 generated", 1000, true},
		{"some unrelated llama.cpp log line", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := ParseLine(c.line)
		if ok != c.wantOK || got != c.want {
			t.Errorf("ParseLine(%q) = (%d, %v), want (%d, %v)", c.line, got, ok, c.want, c.wantOK)
		}
	}
}

func TestTailerTracksTokens(t *testing.T) {
	// Use a pipe so the reader goroutine gets a real streaming reader.
	r, w := io.Pipe()
	go func() {
		// Write a few token-bearing lines interleaved with noise.
		lines := []string{
			"llama.cpp starting up\n",
			"token 0 - timing 0.10s\n",
			"some noise\n",
			"token 5 - timing 0.42s\n",
			"token 5 - timing 0.43s\n", // same index, must not regress
			"token 17 - timing 0.51s\n",
		}
		for _, l := range lines {
			io.WriteString(w, l)
		}
		w.Close()
	}()

	tl := NewFromReader(r)
	tl.Wait()

	if got := tl.CurrentTokens(); got != 17 {
		t.Errorf("CurrentTokens = %d, want 17", got)
	}
}

func TestTailerEmptyInput(t *testing.T) {
	tl := NewFromReader(strings.NewReader(""))
	tl.Wait()
	if got := tl.CurrentTokens(); got != 0 {
		t.Errorf("CurrentTokens on empty input = %d, want 0", got)
	}
}

func TestTailerMonotonicMax(t *testing.T) {
	// A later line with a SMALLER token index must not regress the count.
	r, w := io.Pipe()
	go func() {
		io.WriteString(w, "token 100\n")
		io.WriteString(w, "token 3\n") // out-of-order / replayed log
		io.WriteString(w, "token 105\n")
		w.Close()
	}()
	tl := NewFromReader(r)
	tl.Wait()
	if got := tl.CurrentTokens(); got != 105 {
		t.Errorf("CurrentTokens = %d, want 105 (monotonic max)", got)
	}
}

func TestParseTimingLine(t *testing.T) {
	// Real llama.cpp perf lines (llama_perf_context_print, src/llama-context.cpp).
	// The v0.2.0 heuristics matched none of these; the total-time line must be
	// excluded or prompt+decode would double-count.
	cases := []struct {
		line       string
		wantPrompt uint64
		wantRuns   uint64
		wantOK     bool
	}{
		{"print_timings: prompt eval time =    906.02 ms /    34 tokens (   26.65 ms per token,   37.53 tokens per second)", 34, 0, true},
		{"print_timings:        eval time =  31680.83 ms /  1000 runs   (   31.68 ms per token,   31.56 tokens per second)", 0, 1000, true},
		{"print_timings:       total time =  32586.85 ms /  1034 tokens", 0, 0, false},
		{"print_timings:        load time =    1234.56 ms", 0, 0, false},
		{"print_timings:    graphs reused =         10", 0, 0, false},
		{"some unrelated llama.cpp log line", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, c := range cases {
		gotPrompt, gotRuns, ok := ParseTimingLine(c.line)
		if ok != c.wantOK || gotPrompt != c.wantPrompt || gotRuns != c.wantRuns {
			t.Errorf("ParseTimingLine(%q) = (%d, %d, %v), want (%d, %d, %v)",
				c.line, gotPrompt, gotRuns, ok, c.wantPrompt, c.wantRuns, c.wantOK)
		}
	}
}

func TestTailerLlamaPerfTranscript(t *testing.T) {
	// Two requests against llama-server with cumulative perf counters:
	// CurrentTokens must end at prompt 68 + runs 2000 = 2068, never the
	// double-counted totals (1034 / 2068 tokens) printed by the total lines.
	transcript := strings.Join([]string{
		"print_timings:        load time =    1234.56 ms",
		"print_timings: prompt eval time =    906.02 ms /    34 tokens (   26.65 ms per token,   37.53 tokens per second)",
		"print_timings:        eval time =  31680.83 ms /  1000 runs   (   31.68 ms per token,   31.56 tokens per second)",
		"print_timings:       total time =  32586.85 ms /  1034 tokens",
		"print_timings: prompt eval time =   1812.04 ms /    68 tokens (   26.65 ms per token,   37.53 tokens per second)",
		"print_timings:        eval time =  63361.66 ms /  2000 runs   (   31.68 ms per token,   31.56 tokens per second)",
		"print_timings:       total time =  65173.70 ms /  2068 tokens",
	}, "\n")
	tl := NewFromReader(strings.NewReader(transcript))
	tl.Wait()
	if got := tl.CurrentTokens(); got != 2068 {
		t.Errorf("CurrentTokens = %d, want 2068 (prompt + runs, total lines ignored)", got)
	}
}

func TestCloseUnblocksWait(t *testing.T) {
	// A producer holding the write end open (the README fifo setup):
	// Wait must block, and Close must unblock it — v0.1.0 had no Close and
	// attach hung after Ctrl-C in exactly this shape.
	r, w := io.Pipe()
	defer w.Close()
	tl := NewFromReader(r)

	waited := make(chan struct{})
	go func() { tl.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("Wait returned while the producer still holds the pipe open")
	case <-time.After(50 * time.Millisecond):
	}

	if err := tl.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return after Close")
	}
}

func TestCloseAfterEOF(t *testing.T) {
	// Regular files hit EOF immediately; Close must still work (and the
	// tokens read before EOF must survive).
	tl := NewFromReader(strings.NewReader("token 7\n"))
	tl.Wait()
	if err := tl.Close(); err != nil {
		t.Fatalf("Close after EOF: %v", err)
	}
	if got := tl.CurrentTokens(); got != 7 {
		t.Errorf("CurrentTokens after Close = %d, want 7", got)
	}
}

// perfPrompt / perfEval / perfTotal render stock llama.cpp perf lines.
func perfPrompt(tokens int) string {
	return fmt.Sprintf("print_timings: prompt eval time =    906.02 ms / %5d tokens (   26.65 ms per token,   37.53 tokens per second)\n", tokens)
}

func perfEval(runs int) string {
	return fmt.Sprintf("print_timings:        eval time =  31680.83 ms / %5d runs   (   31.68 ms per token,   31.56 tokens per second)\n", runs)
}

func perfTotal(tokens int) string {
	return fmt.Sprintf("print_timings:       total time =  32586.85 ms / %5d tokens\n", tokens)
}

func perfBlock(prompt, runs int) string {
	return perfPrompt(prompt) + perfEval(runs) + perfTotal(prompt+runs)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, what)
}

func appendToFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open %s for append: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatalf("append to %s: %v", path, err)
	}
}

func TestTailerFollowsRegularFile(t *testing.T) {
	// New on a regular file must follow it: v0.4.0 read to EOF at open time
	// (normally zero bytes), so every attach sample recorded 0 tokens and the
	// per-token rate could never be measured.
	path := filepath.Join(t.TempDir(), "decode.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("create token source: %v", err)
	}
	tl, err := New(path)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer tl.Close()
	// Let a single-pass reader reach EOF before appending: the test must prove
	// following, not win a scheduling race against the reader.
	time.Sleep(100 * time.Millisecond)

	appendToFile(t, path, perfPrompt(34)+perfEval(1000))
	waitFor(t, "CurrentTokens to reach 1034", 2*time.Second, func() bool {
		return tl.CurrentTokens() == 1034
	})

	closed := make(chan error, 1)
	go func() { closed <- tl.Close() }()
	select {
	case cerr := <-closed:
		if cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return within 2s on a followed file")
	}
	if err := tl.Err(); err != nil {
		t.Errorf("Err after Close = %v, want nil (a clean stop)", err)
	}
}

func TestTailerFollowsAppendedLegacyTokens(t *testing.T) {
	// A pre-populated file is parsed, and legacy token lines appended later
	// advance the counter from where it was.
	path := filepath.Join(t.TempDir(), "decode.log")
	if err := os.WriteFile(path, []byte("token 3\n"), 0o644); err != nil {
		t.Fatalf("create token source: %v", err)
	}
	tl, err := New(path)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer tl.Close()

	waitFor(t, "CurrentTokens to see the pre-existing line", 2*time.Second, func() bool {
		return tl.CurrentTokens() == 3
	})
	for i := 4; i <= 40; i++ {
		appendToFile(t, path, fmt.Sprintf("token %d\n", i))
	}
	waitFor(t, "CurrentTokens to reach 40", 2*time.Second, func() bool {
		return tl.CurrentTokens() == 40
	})
}

func TestTailerFollowsSplitLineOnce(t *testing.T) {
	// A line appended in two writes split mid-line must not be parsed until its
	// newline arrives, and must then be parsed exactly once.
	path := filepath.Join(t.TempDir(), "decode.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("create token source: %v", err)
	}
	tl, err := New(path)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer tl.Close()
	time.Sleep(100 * time.Millisecond)

	// Half of the prompt line's count: no newline yet.
	appendToFile(t, path, "print_timings: prompt eval time =    906.02 ms / 3")
	time.Sleep(250 * time.Millisecond)
	if got := tl.CurrentTokens(); got != 0 {
		t.Fatalf("CurrentTokens = %d while the line is incomplete, want 0", got)
	}

	appendToFile(t, path, "4 tokens (   26.65 ms per token,   37.53 tokens per second)\n"+perfEval(1000))
	waitFor(t, "CurrentTokens to reach 1034", 2*time.Second, func() bool {
		return tl.CurrentTokens() == 1034
	})
	// If the resumed scan re-parsed the line, the count would be 2068.
	time.Sleep(150 * time.Millisecond)
	if got := tl.CurrentTokens(); got != 1034 {
		t.Errorf("CurrentTokens = %d after the newline, want 1034 (never double-counted)", got)
	}
}

func TestTailerFollowsFileStopsOnLongLine(t *testing.T) {
	// An over-long line still ends the reader with bufio.ErrTooLong, and the
	// pre-line count survives so the failure is diagnosable.
	path := filepath.Join(t.TempDir(), "decode.log")
	if err := os.WriteFile(path, []byte(perfPrompt(34)+perfEval(1000)), 0o644); err != nil {
		t.Fatalf("create token source: %v", err)
	}
	tl, err := New(path)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer tl.Close()
	waitFor(t, "CurrentTokens to reach 1034", 2*time.Second, func() bool {
		return tl.CurrentTokens() == 1034
	})

	appendToFile(t, path, strings.Repeat("x", (1<<20)+16))
	waitFor(t, "the reader to exit on the over-long line", 2*time.Second, tl.Exited)
	if err := tl.Err(); err == nil || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("Err = %v, want a token-too-long scanner error", err)
	}
	if got := tl.CurrentTokens(); got != 1034 {
		t.Errorf("CurrentTokens = %d after the over-long line, want the pre-line 1034", got)
	}

	// The reader has exited: later appends are not counted.
	appendToFile(t, path, "\n"+perfPrompt(34)+perfEval(1000))
	time.Sleep(150 * time.Millisecond)
	if got := tl.CurrentTokens(); got != 1034 {
		t.Errorf("CurrentTokens = %d after appending past the dead reader, want 1034", got)
	}
}

func TestTailerPerfBlocksAccumulate(t *testing.T) {
	// The stock cumulative shape keeps the m8 per-component max (34/1000 then
	// 68/2000 → 2068). A block whose own total does not advance comes from a
	// source that restarted between requests; it is folded into a running base
	// instead of stalling the counter.
	cases := []struct {
		name       string
		transcript string
		want       uint64
	}{
		{"cumulative", perfBlock(34, 1000) + perfBlock(68, 2000), 2068},
		{"cumulative_without_total_lines", perfPrompt(34) + perfEval(1000) + perfPrompt(68) + perfEval(2000), 2068},
		{"reset_same_total", perfBlock(34, 1000) + perfBlock(34, 1000), 2068},
		{"reset_without_total_lines", perfPrompt(34) + perfEval(1000) + perfPrompt(34) + perfEval(1000), 2068},
		{"reset_smaller_total", perfBlock(34, 1000) + perfBlock(34, 500), 1568},
		{"single_block", perfBlock(34, 1000), 1034},
		{"total_line_only", perfTotal(1034), 0},
		// Not a stock llama.cpp shape: textually indistinguishable from
		// cumulative, so it is read as cumulative (documented in out_of_scope).
		{"growing_per_generation_is_cumulative", perfBlock(34, 1000) + perfBlock(34, 2000), 2034},
		{"legacy_fallback", "token 3\ntoken 40\n", 40},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tl := NewFromReader(strings.NewReader(c.transcript))
			tl.Wait()
			if got := tl.CurrentTokens(); got != c.want {
				t.Errorf("CurrentTokens = %d, want %d", got, c.want)
			}
			if !tl.Exited() {
				t.Error("Exited() = false after Wait")
			}
			if err := tl.Err(); err != nil {
				t.Errorf("Err = %v, want nil on a clean transcript", err)
			}
		})
	}
}

func TestTailerCloseSuppressesReadError(t *testing.T) {
	// Close-induced read errors are a clean stop, not a token-source failure.
	r, w := io.Pipe()
	tl := NewFromReader(r)
	defer w.Close()
	io.WriteString(w, perfPrompt(34)+perfEval(1000)+"\n")
	waitFor(t, "CurrentTokens to reach 1034", 2*time.Second, func() bool {
		return tl.CurrentTokens() == 1034
	})
	if err := tl.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := tl.Err(); err != nil {
		t.Errorf("Err after Close = %v, want nil", err)
	}
}
