// Package tokensource tails llama.cpp's per-token timing output (stderr or a
// redirected file/pipe) to recover the cumulative decode-token count, which
// the attach command correlates with /proc/<pid>/io.read_bytes to derive the
// per-token NVMe read-rate the thrash engine judges.
//
// A regular file is followed: lines appended by a long-running llama.cpp that
// redirects its stderr to a log are picked up as they arrive, instead of the
// reader stopping at the file's length at open time. FIFOs, stdin and
// NewFromReader readers keep the blocking single-pass behavior.
//
// The tailer is cross-platform (it just reads lines from an io.Reader / file
// path); how you wire it to a running llama.cpp K3 process's stderr is your
// environment's concern (the happy path is `llama-cli ... 2> /tmp/k3.fifo`
// then `k3thrash attach --pid $(pgrep -f llama) --token-source /tmp/k3.fifo`).
package tokensource

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// lineBufferStart / lineBufferMax keep the v0.1 tailer's 64 KiB initial /
	// 1 MiB cap: an over-long line still ends the reader with bufio.ErrTooLong
	// instead of silently truncating the stream.
	lineBufferStart = 64 * 1024
	lineBufferMax   = 1 << 20
	// followPoll is how long a followed regular file waits at EOF before
	// stat-ing for growth.
	followPoll = 50 * time.Millisecond
)

// Tailer reads lines from a token-timing stream and tracks the cumulative
// token count across two stream shapes:
//
//   - stock llama.cpp perf lines (llama_perf_context_print): the prompt-eval
//     ("/ N tokens") and eval ("/ N runs") counts are tracked as separate
//     components and CurrentTokens reports prompt+runs — the "total time"
//     line repeats both counts and is ignored so it can never double-count;
//   - the legacy heuristic lines ("token 12", "n_cur = 12", "token=12"),
//     kept as a fallback for other token streams.
//
// The perf counter is cumulative per llama.cpp context (synchronize adds each
// decode, perf_reset zeroes it), so a block whose own total rises keeps the
// per-component maxima. A block whose own total does not advance comes from a
// source that restarted its counters between requests: its count is folded
// into a running base so the second generation's tokens are not lost.
//
// CurrentTokens is safe to call from a different goroutine than the reader.
type Tailer struct {
	tokens    atomic.Uint64 // absolute counter from legacy heuristic lines
	perfTotal atomic.Uint64 // accumulated llama.cpp perf-block count
	perf      perfState     // reader-goroutine-only perf block state

	done      chan struct{}
	stop      chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	err    error
	closed bool
	// closer, when non-nil, is the underlying reader owned by the Tailer;
	// Close closes it so a producer-held fifo/pipe can no longer block
	// shutdown.
	closer io.Closer
}

// perfState walks the llama.cpp perf blocks. base holds the token count of
// every completed counter epoch (a source that reset between requests); the
// component maxima and the pending block belong to the current epoch. Only the
// reader goroutine touches it.
type perfState struct {
	base       uint64 // tokens from completed epochs before the current one
	prevTotal  uint64 // the last committed block's own total (prompt+runs)
	haveBlock  bool
	maxPrompt  uint64
	maxRuns    uint64
	pendPrompt uint64
	pendRuns   uint64
	pending    bool
}

// current is the token count of the stream so far, including a block that is
// still being read (the prompt line arrives before the eval line).
func (p *perfState) current() uint64 {
	prompt, runs := p.maxPrompt, p.maxRuns
	if p.pending {
		if p.pendPrompt > prompt {
			prompt = p.pendPrompt
		}
		if p.pendRuns > runs {
			runs = p.pendRuns
		}
	}
	return p.base + prompt + runs
}

// begin commits any block being read and starts a new one from a prompt-eval
// count.
func (p *perfState) begin(prompt uint64) {
	p.commit()
	p.pendPrompt, p.pendRuns = prompt, 0
	p.pending = true
}

// addRuns sets the decode-run count of the block being read. A lone eval line
// (no prompt component in this block) starts a block of its own, which is how
// llama.cpp reports a second print_timings after more decoding.
func (p *perfState) addRuns(runs uint64) {
	if !p.pending {
		p.pendPrompt, p.pendRuns = 0, runs
		p.pending = true
		return
	}
	p.pendRuns = runs
}

// commit folds the block being read into the epoch state.
func (p *perfState) commit() {
	if !p.pending {
		return
	}
	total := p.pendPrompt + p.pendRuns
	switch {
	case p.haveBlock && total <= p.prevTotal:
		// The block's own total did not advance the counters, so the source
		// restarted between requests. The epoch that just ended counts as one
		// generation: fold it into the base and restart the maxima from this
		// block.
		p.base += p.prevTotal
		p.maxPrompt, p.maxRuns = p.pendPrompt, p.pendRuns
	default:
		// Cumulative block (the stock shape): keep the per-component maxima.
		if p.pendPrompt > p.maxPrompt {
			p.maxPrompt = p.pendPrompt
		}
		if p.pendRuns > p.maxRuns {
			p.maxRuns = p.pendRuns
		}
	}
	p.prevTotal = total
	p.haveBlock = true
	p.pending = false
	p.pendPrompt, p.pendRuns = 0, 0
}

var tokenPatterns = []*regexp.Regexp{
	// llama.cpp "prompt eval" / "decode" progress: "token N - ..." or
	// "decode: token 123" or "n_cur = 123".
	regexp.MustCompile(`(?i)\btoken\s+(\d+)`),
	regexp.MustCompile(`(?i)\bn_cur\s*=\s*(\d+)`),
	// "print_token 123" / "token=123"
	regexp.MustCompile(`(?i)token[=: ]+(\d+)`),
}

// rePromptEval / reEvalRuns / reTotalTime match the stock llama.cpp perf
// printer (llama_perf_context_print, src/llama-context.cpp):
//
//	prompt eval time =    906.02 ms /    34 tokens (...)
//	       eval time =  31680.83 ms /  1000 runs  (...)
//	      total time =  32586.85 ms /  1034 tokens      <- ignored
//
// The v0.2.0 heuristics match none of these lines (the counts always trail
// "tokens"/"runs", never "token " directly), so --token-source pointed at
// llama.cpp stderr never advanced the counter.
var (
	rePromptEval = regexp.MustCompile(`(?i)prompt eval time\s*=\s*[\d.]+\s*ms\s*/\s*(\d+)\s+tokens\b`)
	reEvalRuns   = regexp.MustCompile(`(?i)\beval time\s*=\s*[\d.]+\s*ms\s*/\s*(\d+)\s+runs\b`)
	// reTotalTime terminates a perf block but is never counted: it repeats the
	// prompt and decode counts.
	reTotalTime = regexp.MustCompile(`(?i)\btotal time\s*=\s*[\d.]+\s*ms\s*/\s*\d+\s+tokens\b`)
)

// ParseTimingLine extracts the prompt-token and decode-run counts carried by
// a stock llama.cpp perf line. The total-time line is deliberately excluded:
// it repeats the prompt and decode counts and would double-count both.
// ok=false for lines without a prompt/eval signal.
func ParseTimingLine(line string) (promptTokens, decodeRuns uint64, ok bool) {
	if m := rePromptEval.FindStringSubmatch(line); len(m) >= 2 {
		if v, err := strconv.ParseUint(m[1], 10, 64); err == nil {
			return v, 0, true
		}
	}
	if m := reEvalRuns.FindStringSubmatch(line); len(m) >= 2 {
		if v, err := strconv.ParseUint(m[1], 10, 64); err == nil {
			return 0, v, true
		}
	}
	return 0, 0, false
}

// ParseLine extracts the cumulative token index from one stderr line. It
// returns (n, true) on a match where n is >= the prior count (the caller maxes
// it). ok=false means the line had no token signal.
func ParseLine(line string) (uint64, bool) {
	for _, re := range tokenPatterns {
		m := re.FindStringSubmatch(line)
		if len(m) >= 2 {
			v, err := strconv.ParseUint(m[1], 10, 64)
			if err == nil {
				return v, true
			}
		}
	}
	return 0, false
}

func newTailer() *Tailer {
	return &Tailer{done: make(chan struct{}), stop: make(chan struct{})}
}

// NewFromReader constructs a Tailer that consumes lines from r in a background
// goroutine until the reader hits EOF or errors. Useful for tests with a
// pipe; New follows a regular file path instead.
func NewFromReader(r io.Reader) *Tailer {
	t := newTailer()
	if c, ok := r.(io.Closer); ok {
		t.closer = c
	}
	go t.runOnce(r)
	return t
}

// New opens path (or stdin if path == "-") and tails it. A regular file is
// followed so lines appended after open are parsed; FIFOs, devices and stdin
// are read in one blocking pass. Returns an error if the path cannot be opened.
func New(path string) (*Tailer, error) {
	if path == "-" || path == "" {
		return NewFromReader(os.Stdin), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("k3thrash: open token-source %q: %w", path, err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("k3thrash: stat token-source %q: %w", path, err)
	}
	t := newTailer()
	t.closer = f
	if st.Mode().IsRegular() {
		go t.runFollow(f)
	} else {
		go t.runOnce(f)
	}
	return t, nil
}

// runOnce consumes a reader in a single blocking pass (stdin, a fifo, or a
// caller-supplied reader). At EOF the block being read is committed: no more
// lines can arrive, so a final block from a restarted source still counts.
func (t *Tailer) runOnce(r io.Reader) {
	defer close(t.done)
	err := t.scan(r)
	t.perf.commit()
	t.publishPerf()
	if err != nil {
		t.recordErr(err)
	}
}

// scan reads r to EOF, handling every complete line. It returns the scanner
// error (bufio.ErrTooLong for an over-long line) untouched.
func (t *Tailer) scan(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, lineBufferStart), lineBufferMax)
	for sc.Scan() {
		t.handleLine(sc.Text())
	}
	return sc.Err()
}

// runFollow reads a regular file and, at EOF, waits for it to grow. Only
// newline-terminated lines are consumed, so a line split across two writes is
// parsed exactly once — when its newline arrives.
func (t *Tailer) runFollow(f *os.File) {
	defer close(t.done)
	var offset int64
	for {
		if t.isClosed() {
			return
		}
		st, err := f.Stat()
		if err != nil {
			t.recordErr(err)
			return
		}
		if size := st.Size(); size > offset {
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				t.recordErr(err)
				return
			}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, lineBufferStart), lineBufferMax)
			for sc.Scan() {
				line := sc.Text()
				// bufio.ScanLines also returns the bytes after the last newline
				// as a token. Only consume a token the file proves was
				// newline-terminated; otherwise leave it for the next growth
				// round so it is never parsed twice.
				n := int64(len(line)) + 1
				if offset+n > size {
					break
				}
				offset += n
				t.handleLine(line)
			}
			if err := sc.Err(); err != nil {
				t.recordErr(err)
				return
			}
		}
		select {
		case <-t.stop:
			return
		case <-time.After(followPoll):
		}
	}
}

// handleLine updates the counters from one line. Only the reader goroutine
// calls it, so the perf state needs no locking; the published total is atomic
// for CurrentTokens.
func (t *Tailer) handleLine(line string) {
	if prompt, runs, ok := ParseTimingLine(line); ok {
		switch {
		case prompt > 0:
			t.perf.begin(prompt)
			t.publishPerf()
		case runs > 0:
			t.perf.addRuns(runs)
			t.publishPerf()
		}
		return
	}
	if reTotalTime.MatchString(line) {
		t.perf.commit()
		t.publishPerf()
		return
	}
	if n, ok := ParseLine(line); ok {
		maxStore(&t.tokens, n)
	}
}

func (t *Tailer) publishPerf() {
	t.perfTotal.Store(t.perf.current())
}

func (t *Tailer) isClosed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}

// recordErr stores the first read error, unless the reader stopped because
// Close closed it — a Close-induced read error is a clean stop, not a failure.
func (t *Tailer) recordErr(err error) {
	if err == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.err != nil {
		return
	}
	t.err = err
}

// maxStore bumps *c to n if n is larger (the reader goroutine is the only
// writer; CAS keeps the helper race-free if that ever changes).
func maxStore(c *atomic.Uint64, n uint64) {
	for {
		cur := c.Load()
		if n <= cur {
			return
		}
		if c.CompareAndSwap(cur, n) {
			return
		}
	}
}

// CurrentTokens returns the cumulative token count: the higher of the legacy
// absolute counter and the llama.cpp perf-block count.
func (t *Tailer) CurrentTokens() uint64 {
	perf := t.perfTotal.Load()
	if legacy := t.tokens.Load(); legacy > perf {
		return legacy
	}
	return perf
}

// Err returns the reader's terminal error (bufio.ErrTooLong for an over-long
// line, or a read error), or nil for a clean EOF or a Close-induced stop.
func (t *Tailer) Err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// Exited reports whether the reader goroutine has finished. A followed
// regular file exits only on Close or a read error; a fifo/stdin stream exits
// at EOF.
func (t *Tailer) Exited() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// Wait blocks until the reader goroutine has finished (EOF or error).
func (t *Tailer) Wait() {
	<-t.done
}

// Close releases the token source and waits for the reader goroutine to
// finish. Closing the underlying reader (file, fifo, stdin, pipe) unblocks a
// pending Read, so a producer that keeps its write end open — the documented
// `llama-cli ... 2> /tmp/k3.fifo` setup — can no longer hang attach shutdown
// after Ctrl-C. A read error caused by this Close is not reported by Err. On
// readers that are not io.Closers it degrades to Wait.
func (t *Tailer) Close() error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.closeOnce.Do(func() { close(t.stop) })
	var err error
	if c := t.closer; c != nil {
		err = c.Close()
	}
	t.Wait()
	return err
}
