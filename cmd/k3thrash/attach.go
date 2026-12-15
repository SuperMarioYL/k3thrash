package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/SuperMarioYL/k3thrash/internal/procio"
	"github.com/SuperMarioYL/k3thrash/internal/thrash"
	"github.com/SuperMarioYL/k3thrash/internal/tokensource"
	"github.com/SuperMarioYL/k3thrash/internal/topo"
	"github.com/SuperMarioYL/k3thrash/internal/trace"
)

// newAttachCmd builds the `k3thrash attach` subcommand (m1 + m2 + m3): sample
// /proc/<pid>/io @10Hz, correlate with the tokensource, stream a live
// per-token NVMe read-rate line + rolling one-line verdict, write trace.json.
func newAttachCmd() *cobra.Command {
	var (
		pid         int
		expertTopo  string
		tokenSource string
		outPath     string
		intervalMs  int
		durationS   int
		noVerdict   bool
	)
	c := &cobra.Command{
		Use:   "attach --pid <pid> [--expert-topo kimi-k3] [--token-source PATH]",
		Short: "Attach to a running llama.cpp K3 pid and stream the thrash verdict",
		Long: `Attach to a running llama.cpp Kimi K3 process and stream a live per-token
NVMe read-rate line + rolling one-line thrash verdict. Writes raw + derived
samples to trace.json for the report command.

Linux-only (the sampler reads /proc/<pid>/io). Wire the tokensource to your
llama.cpp stderr, e.g. ` + "`" + `llama-cli ... 2> /tmp/k3.fifo` + "`" + ` then pass
--token-source /tmp/k3.fifo. Without --token-source the token counter never
advances, so no per-token rate can be computed: the trace records raw
read_bytes and the verdict renders n/a (not computable). --duration stops the
capture automatically and writes the trace (default 0 = run until Ctrl-C).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAttach(pid, expertTopo, tokenSource, outPath, intervalMs, durationS, noVerdict)
		},
	}
	c.Flags().IntVarP(&pid, "pid", "p", 0, "llama.cpp K3 process id to attach to (required)")
	c.Flags().StringVar(&expertTopo, "expert-topo", "kimi-k3", "MoE expert topology (v0.1: kimi-k3 only)")
	c.Flags().StringVar(&tokenSource, "token-source", "", "path to llama.cpp stderr token-timing stream (fifo/file), or '-' for stdin")
	c.Flags().StringVarP(&outPath, "out", "o", "trace.json", "output trace JSON path")
	c.Flags().IntVar(&intervalMs, "interval-ms", 100, "sample interval in ms (default 100 = 10Hz)")
	c.Flags().IntVar(&durationS, "duration", 0, "stop and write the trace after N seconds (0 = run until Ctrl-C)")
	c.Flags().BoolVar(&noVerdict, "no-verdict", false, "stream raw read_bytes only, skip the verdict line")
	_ = c.MarkFlagRequired("pid")
	return c
}

func runAttach(pid int, expertTopoName, tokenSource, outPath string, intervalMs, durationS int, noVerdict bool) error {
	tt, ok := topo.Lookup(expertTopoName)
	if !ok {
		return fmt.Errorf("unknown --expert-topo %q (v0.1 ships only kimi-k3)", expertTopoName)
	}
	interval, hz := sampleInterval(intervalMs)
	sampler, err := procio.New(pid, procio.Options{Interval: interval})
	if err != nil {
		return err
	}
	defer sampler.Close()

	var tl *tokensource.Tailer
	if tokenSource != "" {
		tl, err = tokensource.New(tokenSource)
		if err != nil {
			return err
		}
		defer tl.Close()
	}

	ctx, stop := attachContext(context.Background(), time.Duration(durationS)*time.Second)
	defer stop()

	tr := trace.New(tt.Name, pid, tt)

	fmt.Fprintf(os.Stderr, "k3thrash: attaching to pid %d (%s) @%dHz → %s\n",
		pid, tt.Name, hz, outPath)
	if durationS > 0 {
		fmt.Fprintf(os.Stderr, "  --duration %d: the trace is written automatically when the capture window ends.\n", durationS)
	}
	fmt.Fprintln(os.Stderr, "  Ctrl-C to stop and write the final trace + verdict.")

	return sampleLoop(ctx, sampler, tl, tr, outPath, interval, noVerdict)
}

// attachContext composes the attach shutdown context. The signal set is
// Ctrl-C, SIGTERM, and SIGHUP — a dropped SSH connection or closed terminal
// delivers SIGHUP, whose default action would terminate the process before
// any deferred persist runs (v0.2.0 lost the whole captured session on that
// path). When duration > 0 the context also expires after that long, landing
// in the same cancel branch that writes the trace (--duration flag, 0 keeps
// the run-until-interrupt behavior).
func attachContext(parent context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	if duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, duration)
		return ctx, func() {
			cancel()
			stop()
		}
	}
	return ctx, stop
}

// sampleInterval sanitizes the --interval-ms flag into the tick cadence and
// the Hz shown in the attach banner. Non-positive values (0, negative) fall
// back to the 10 Hz default instead of dividing by zero — v0.1.0 panicked on
// `--interval-ms 0` when printing the banner.
func sampleInterval(ms int) (time.Duration, int) {
	d := time.Duration(ms) * time.Millisecond
	if d <= 0 {
		d = procio.DefaultOptions().Interval
	}
	return d, int(time.Second / d)
}

// sampleLoop is the attach heartbeat: tick at the sample interval, read the
// sampler, stream the live read-rate line + rolling verdict, and persist the
// trace on shutdown. It takes the sampler as a parameter so the pid-death
// path is testable with a fake sampler on any platform.
func sampleLoop(ctx context.Context, sampler procio.Sampler, tl *tokensource.Tailer, tr *trace.Trace, outPath string, interval time.Duration, noVerdict bool) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Rolling window for the live verdict (last 20 samples → 2s at 10Hz,
	// smoothed for jitter).
	const windowSize = 20
	window := make([]trace.Sample, 0, windowSize)
	// reportedTokenEnd keeps the clean-end notice to one line per capture.
	reportedTokenEnd := false

	for {
		select {
		case <-ctx.Done():
			v, err := persistTrace(tr, outPath)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "\nk3thrash: wrote %s — %s\n", outPath, v.OneLine())
			return nil
		case <-ticker.C:
			s, err := sampler.Read()
			if err != nil {
				// The K3 pid died mid-attach (crash, OOM-kill). Persist what we
				// captured before surfacing the error — v0.1.0 lost the whole
				// session here.
				if _, werr := persistTrace(tr, outPath); werr != nil {
					return fmt.Errorf("sampler read: %w (also failed to write trace %s: %v)", err, outPath, werr)
				}
				fmt.Fprintf(os.Stderr, "\nk3thrash: sampler failed — wrote %s so far\n", outPath)
				return fmt.Errorf("sampler read: %w", err)
			}
			tokens := uint64(0)
			if tl != nil {
				tokens = tl.CurrentTokens()
			}
			smp := trace.Sample{
				T:           s.T,
				ReadBytes:   s.ReadBytes,
				TokensSoFar: tokens,
			}
			rate := tr.Append(smp)
			// Live line: timestamp, read_bytes cumulative, rate B/tok.
			fmt.Printf("t=%s read=%d B", s.T.Format("15:04:05.000"), s.ReadBytes)
			if rate > 0 {
				fmt.Printf(" rate=%.0f B/tok", rate)
			}
			window = append(window, smp)
			if len(window) > windowSize {
				window = window[1:]
			}
			if !noVerdict && rate > 0 {
				v := thrash.JudgeWithTokenDelta(trace.AggregateBytesPerToken(window), trace.TokenDelta(window), tr.Topo)
				fmt.Printf("  %s", v.OneLine())
			}
			fmt.Println()

			if tl == nil || !tl.Exited() {
				continue
			}
			if terr := tl.Err(); terr != nil {
				// The token stream died (over-long line, read error): persist
				// what was captured before surfacing it, like the pid-death
				// path above.
				if _, werr := persistTrace(tr, outPath); werr != nil {
					return fmt.Errorf("token source: %d tokens: %v (also failed to write trace %s: %v)",
						tokens, terr, outPath, werr)
				}
				return fmt.Errorf("token source: %d tokens: %w", tokens, terr)
			}
			if !reportedTokenEnd {
				// A producer that finished its decode is a normal end: say so
				// once and keep sampling to the end of the capture window.
				reportedTokenEnd = true
				fmt.Fprintf(os.Stderr, "k3thrash: token source ended at %d tokens — the per-token rate no longer advances\n", tokens)
			}
		}
	}
}

// persistTrace finalizes the trace and writes it to outPath. Called on every
// shutdown path so the captured session survives both Ctrl-C and pid death.
func persistTrace(tr *trace.Trace, outPath string) (thrash.Verdict, error) {
	v := tr.Finalize()
	if err := tr.WriteFile(outPath); err != nil {
		return v, fmt.Errorf("write trace %s: %w", outPath, err)
	}
	return v, nil
}
