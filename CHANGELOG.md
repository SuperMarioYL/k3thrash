# Changelog

All notable changes to k3thrash are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [v0.5.0] — 2026-12-16

Correctness release for the capture path: a regular-file `--token-source` is
followed instead of read once, a token stream that ends is reported, a restarted
perf counter accumulates, attach validates `--out` before sampling and honours
`--duration` through a writer-less FIFO, the aggregate and sparkline come from
one counters walk, and the pasted report prints one UTC-labelled window and a
rate whose label matches its bucket.

### token-source-follow-and-report
- A regular file passed to `--token-source` is now followed: lines appended
  after attach starts are parsed (earlier releases read to EOF at open time and
  froze the counter at zero). A line split across two writes is parsed exactly
  once, and an over-long line still stops the reader with `bufio.ErrTooLong`.
- `tokensource.Tailer` exposes `Err()` and `Exited()`. A FIFO or stdin stream that
  reaches EOF prints one `token source ended at N tokens — the per-token rate no
  longer advances` notice and the capture continues; a followed regular file has
  no EOF, so it keeps following until Ctrl-C/`--duration` and prints no end
  notice. A read error persists the trace first and then fails with the source
  name and count.
- An unmeasured run no longer prints `0.00 B/token`: `Verdict.Measured`
  (`json:"-"`, re-derived by `ReadFile`) drives `nvme read n/a`, while a measured
  0 B/token resident run keeps `0.00`. `JudgeWithTokenDelta` carries the token
  delta `trace.TokenDelta` observed.

### perf-blocks-accumulate
- A llama.cpp perf source that restarts its counters between blocks now
  accumulates: a block whose own total does not advance starts a new epoch and
  is added to a running base (`34/1000` + `34/1000` = 2068, not 1034). The stock
  cumulative shape keeps the pinned per-component maxima (`34/1000` + `68/2000`
  = 2068), and the total-time line is still ignored.

### attach-out-path-preflight
- `attach` probes the `--out` destination before the sampler and the token
  source: a missing parent directory (or a path naming a directory) fails
  immediately instead of discarding the completed capture at shutdown. The
  parent is probed, never created, and the probe is removed.

### counter-derived-rate-series
- `AggregateBytesPerToken` and `RateSeries` now come from one cumulative-counter
  walk: reads accumulated while no token completed are carried into the next
  advancing interval, and a measured 0 B/token interval is kept. A trace that
  reads in one batch no longer drops most of its bytes or renders a one-bar
  sparkline beside a contradicting aggregate. Token-reset and read-regression
  intervals are still dropped.

### verdict-displayed-rate-bucket
- The shareable one-liner and the summary print `%.2f` and classify that printed
  value, so the rate and its label cannot disagree at the thresholds: `0.96×
  reuse: healthy warmup` stays healthy, `1.96× reuse: partial warm` stays
  partial, and the one-liner now reads `3.20×` instead of `3.2×`. The serialized
  `reread_rate_x`/`classification` keep their exact values.

### token-source-open-honours-deadline
- `attach` installs the signal/`--duration` context and prints its banner before
  opening `--token-source`, and races the open against that context. A
  writer-less FIFO therefore ends at the deadline, prints one warning naming the
  source, writes the valid zero-sample trace and exits 0 with the
  `wrote <path>` line instead of hanging before any output. A live writer takes
  the unchanged path.

### report-window-single-clock
- The sampler stamps samples in UTC, attach prints the live timestamp with a
  trailing `Z`, and the report window is rendered from the stored UTC instants
  as `13:45:00Z → 13:45:25Z`. The console and the pasted block now name the same
  clock (earlier releases mixed local samples with a UTC header).
- The token-source error path also prints `wrote <path>` like the sampler-error
  path, so an operator learns the capture survived. The release surfaces
  (`VERSION`, the Go `Version` constant, this heading, `web/site.json`) move to
  v0.5.0 in lockstep, and the README/site demo block is regenerated from
  `examples/presentation_demo.py`.

## [v0.4.0] — 2026-11-09

Correctness release from the post-ship grill: the verdict divides the read
bytes by every decoded token instead of skipping the tokens that read nothing,
an unmeasurable rate now says so instead of claiming health, `report` refuses
input that is not a trace, and the tree is gofmt-clean behind a CI gate.

### aggregate-rate-per-token
- The saved and streaming verdicts now report total `Δread_bytes / Δtokens`
  over the whole trace instead of the mean of only the samples that read
  something. A resident run reads nothing on most tokens, so the old mean
  scored it by its rare read bursts: a 10-sample trace that truly ran at
  0.10× the baseline printed `1.01× reuse: partial warm` (a 10× overestimate).
  `trace.AggregateBytesPerToken` is now the single arithmetic used by both
  `Finalize` and the live rolling window in `attach`.

### unmeasured-verdict-honesty
- `re-read rate 0.0× reuse: healthy warmup` is gone. When no per-token rate
  can be computed — the default `attach` mode with no `--token-source`, or a
  degenerate topology — the one-liner and the report summary render
  `re-read rate n/a: not computable (no measurable read per token)`, matching
  the `reuse ratio n/a` the summary already printed. The serialized
  classification keeps its documented `healthy_warmup` sentinel.
- `attach --help` no longer claims a read-rate-only fallback that never
  existed, `--no-verdict` no longer promises a per-second read rate it does
  not print (it prints cumulative `read_bytes`), and both READMEs list
  `--duration` and `--expert-topo` in the flag rundown.

### report-input-validation
- `k3thrash report` validates what it loads: a document that parses but is not
  a trace (an empty object, an unrelated JSON file, a truncated write, a
  missing topology) now fails with `not a k3thrash trace: <field>` and a
  non-zero exit instead of printing a confident `healthy warmup` verdict. A
  capture with zero samples stays valid.

### gofmt-ci-gate
- `gofmt -l .` printed three files at v0.3.0 while CI stayed green; the tree is
  formatted and `ci.yml` now fails on any unformatted file.

### release-lockstep-v040
- Every version surface moves to v0.4.0 in lockstep (VERSION, the Go constant,
  this entry, `web/site.json`), guarded by a new lockstep test that asserts all
  four agree. Nothing guarded them before.

## [v0.3.0] — 2026-10-11

Fix-led release from the post-ship grill: the token-source contract now
matches stock llama.cpp output, attach survives SSH disconnects and supports
bounded unattended captures, and the shipped example numbers match what the
binary actually prints.

### m8 — llama.cpp perf-line parsing
- `--token-source` pointed at stock llama.cpp stderr now advances the token
  counter: the perf printer's `prompt eval time = X ms / N tokens` and
  `eval time = X ms / N runs` lines are parsed into prompt + decode
  components (monotonic). The `total time` line repeats both counts and is
  ignored so it can never double-count. v0.2.0's heuristics matched none of
  these lines, so the documented quickstart never produced per-token rates.
  The legacy `token N` / `n_cur = N` patterns remain as a fallback.

### m9 — SIGHUP survival
- SIGHUP (dropped SSH connection, closed terminal) now cancels attach like
  Ctrl-C instead of terminating the process with the default action — the
  trace is finalized and written on the disconnect path too. v0.2.0 lost the
  whole captured session there.

### m10 — bounded capture
- New `attach --duration SECONDS` stops the capture after N seconds and
  writes the trace through the same path as Ctrl-C. Default 0 keeps the
  run-until-interrupt behavior unchanged.

### m11 — example + version hygiene
- The example fixture's `expected_min_read_per_token` was 25,769,797,776;
  the baseline the code uses is 16 active × 1,610,612,736 packed bytes =
  25,769,803,776 (the example's own reuse ratio was computed from the
  correct value). The fixture and every rendered demo text (both READMEs,
  docs/demo-results.json) are regenerated from the real binary, and a test
  pins the fixture to the topo constants.
- Version surfaces bumped v0.2.0 → v0.3.0 in lockstep.

## [v0.2.0] — 2026-09-09

Bug-fix release from the post-ship grill: attach can no longer panic or
lose a captured trace, and the verdict math is correct across token-counter
resets.

### m4 — attach robustness
- `--interval-ms 0` no longer panics with an integer divide-by-zero in the
  attach banner (Linux), and negative values no longer print nonsense Hz;
  cadence and Hz are sanitized from one place.
- When the sampled pid dies mid-attach (crash, OOM-kill), the captured
  trace is finalized and written before the error is surfaced — v0.1.0
  lost the whole session.
- The default attach mode (no `--token-source`, the README quickstart
  path) can now write `trace.json`: the degenerate verdict branches used
  to put `+Inf` in `reuse_ratio`, which JSON cannot serialize. The
  not-computable ratio now reports `0`, rendered "n/a" in the summary.

### m5 — token-counter reset
- llama.cpp restarts per-prompt token counting; a mid-session counter
  reset no longer underflows the uint64 token delta into a phantom
  near-zero rate that biased the final verdict toward healthy_warmup.

### m6 — bounded shutdown
- Ctrl-C now exits promptly when `--token-source` is a fifo held open by
  llama.cpp (v0.1.0 hung until a second interrupt), and the token-source
  file is closed instead of leaking for the session.

## [v0.1.0] — 2026-08-05

First release: the per-token NVMe expert-residency / reuse-ratio thrash
verdict for Kimi K3 (Moonshot AI 1.56 TB sparse-MoE, 896 experts / 16 active)
that `llama-bench` structurally cannot emit (it crashes on K3 and only gives
aggregate tps).

### m1 — sample + attach
- `k3thrash attach --pid <pid>` resolves the llama.cpp K3 pid, samples
  `/proc/<pid>/io.read_bytes` at 10 Hz, and prints a live `read_bytes/s` line
  to stdout.
- Raw samples are written to `trace.json` (atomic tmp-then-rename write).
- Linux-only procfs sampler; cross-platform stub keeps `go build ./...` green
  on macOS dev hosts.

### m2 — verdict correlate
- `--token-source PATH` tails llama.cpp stderr token-timing (fifo/file/stdin)
  and recovers the cumulative decode-token count.
- Per-token NVMe read-rate `Δread_bytes/Δtokens` is computed against the
  kimi-k3 topology (`16 active × ~1.6 GiB packed-expert` pathological
  baseline).
- Rolling one-line verdict (`healthy_warmup` / `partial_warm` /
  `pathological_thrash`) streams to stdout; ≥ 2× re-read rate ⇒ pathological.

### m3 — report render
- `k3thrash report trace.json` renders the shareable ASCII report: verdict
  one-liner + detail block + re-read-rate unicode sparkline.
- House-style README (`README.md` zh-primary + `README.en.md` sibling),
  animated hero/atlas dark-light SVGs, demo gif (`assets/demo/k3thrash-demo.gif`),
  goreleaser release workflow, vhs demo workflow.

### honesty note
- v0.1 granularity is **aggregate NVMe-read-rate** (per-token, summed across
  all experts, no expert identity). Per-expert identity via eBPF/uprobe is the
  v0.2 north star, deliberately out of scope.
