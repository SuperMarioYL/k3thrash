# Changelog

All notable changes to k3thrash are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [v0.5.0] — 2026-12-16

Release bookkeeping for the capture-path fixes in this amendment. `VERSION`,
the Go `Version` constant, `web/site.json` `meta.content_version` and this
heading now read v0.5.0 in lockstep, so the release tag cannot disagree with
the binary or the site. The per-fix notes land with the slices that implement
them.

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
