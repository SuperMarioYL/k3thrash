// Package thrash computes the per-token expert-residency / reuse-ratio thrash
// verdict — the derived signal that aggregate-tps benchmarks (llama-bench)
// structurally cannot emit. The verdict is a printable one-liner an operator
// pastes into the issue thread that reported the drifting-tps symptom.
//
// v0.1 granularity is honest: aggregate NVMe read-rate summed across all
// experts, no per-expert identity. Per-expert identity via eBPF/uprobe is the
// v0.2 north star (deliberately out of scope here).
package thrash

import (
	"fmt"
	"math"

	"github.com/SuperMarioYL/k3thrash/internal/topo"
)

// Verdict is the printable judgement of whether the observed NVMe read-rate
// looks like healthy expert warmup, partial warming, or pathological
// expert-re-read thrash.
type Verdict struct {
	// ReuseRatio = ExpectedMinReadPerToken / actualReadPerToken.
	// >1 means the bus is reading less than the all-active-re-read baseline
	// (experts are being reused); <1 means the bus is re-reading faster than
	// reuse (thrash). 0 means the ratio is not computable (no measurable
	// NVMe read, or a degenerate topology); RereadRateX stays the primary
	// signal either way.
	ReuseRatio float64 `json:"reuse_ratio"`
	// RereadRateX = 1 / ReuseRatio — "re-read rate times reuse".
	// <1 = healthy; ~1 = boundary; >2 = pathological.
	RereadRateX float64 `json:"reread_rate_x"`
	// Classification is the human-readable bucket. It stays HealthyWarmup in
	// the not-computable branches (ReuseRatio/RereadRateX 0) so the serialized
	// schema keeps its three documented values; the rendered lines say "not
	// computable" instead of claiming a healthy measurement.
	Classification string `json:"classification"`
	// NvmeBytesPerToken is the measured Δread_bytes/Δtokens feeding the verdict.
	NvmeBytesPerToken float64 `json:"nvme_bytes_per_token"`
	// ExpectedMinReadPerToken is the topo-derived all-active-re-read baseline.
	ExpectedMinReadPerToken float64 `json:"expected_min_read_per_token"`
	// Measured reports whether a token delta was observed at all, so the
	// rendered block can print n/a rather than a fabricated 0.00 B/token when
	// nothing could be measured. Not serialized: it is derived from the trace's
	// own samples.
	Measured bool `json:"-"`
}

// Classification buckets.
const (
	HealthyWarmup      = "healthy_warmup"
	PartialWarm        = "partial_warm"
	PathologicalThrash = "pathological_thrash"
)

// PathologicalThreshold is the re-read rate above which the run is flagged as
// pathological thrash (per mvp_plan §2: "A rate above ~2× reuse ⇒
// pathological"). Below 1.0 is healthy; 1.0–2.0 is partial-warm.
const PathologicalThreshold = 2.0

// Judge computes a Verdict from the measured NVMe bytes-per-token rate against
// the supplied MoE topology. actualReadPerToken is Δread_bytes / Δtokens
// (zero is valid — fully resident, no NVMe reads). A positive rate is treated
// as measured; callers that know the observed token delta use
// JudgeWithTokenDelta instead.
func Judge(actualReadPerToken float64, t topo.Topo) Verdict {
	var measuredTokens uint64
	if actualReadPerToken > 0 {
		measuredTokens = 1
	}
	return JudgeWithTokenDelta(actualReadPerToken, measuredTokens, t)
}

// JudgeWithTokenDelta is Judge plus the observed token delta, which tells a
// measured 0 B/token (tokens advanced, nothing read — a fully resident run)
// apart from an unmeasured run (no token advanced at all, e.g. attach without
// --token-source). Only the human rendering uses the distinction; the
// serialized verdict is unchanged.
func JudgeWithTokenDelta(actualReadPerToken float64, tokenDelta uint64, t topo.Topo) Verdict {
	expectedMin := topo.ExpectedMinReadPerToken(t)
	v := Verdict{
		ExpectedMinReadPerToken: expectedMin,
		NvmeBytesPerToken:       actualReadPerToken,
		Measured:                tokenDelta > 0,
	}
	switch {
	case expectedMin <= 0:
		// Degenerate topology: cannot compute a baseline. Treat as healthy
		// (no baseline to exceed); the reuse ratio is not computable.
		v.ReuseRatio = 0
		v.RereadRateX = 0
		v.Classification = HealthyWarmup
	case actualReadPerToken <= 0:
		// No NVMe reads at all — experts fully resident (or no token delta
		// to measure, e.g. attach without --token-source). The ratio would be
		// +Inf, which encoding/json refuses to serialize — v0.1.0 therefore
		// failed to write trace.json in this mode. Report the
		// not-computable sentinel 0 so the trace can always be written.
		v.ReuseRatio = 0
		v.RereadRateX = 0
		v.Classification = HealthyWarmup
	default:
		v.ReuseRatio = expectedMin / actualReadPerToken
		v.RereadRateX = actualReadPerToken / expectedMin // = 1/ReuseRatio
		v.Classification = classify(v.RereadRateX)
	}
	return v
}

func classify(rereadRateX float64) string {
	switch {
	case rereadRateX >= PathologicalThreshold:
		return PathologicalThrash
	case rereadRateX >= 1.0:
		return PartialWarm
	default:
		return HealthyWarmup
	}
}

// notComputable is the rendered text for the degenerate branches: RereadRateX
// 0 means no per-token rate could be measured (no token delta, or no NVMe read
// at all), so there is no reuse reading to report.
const notComputable = "not computable (no measurable read per token)"

// shownRate quantizes the re-read rate to the two decimals the human lines
// print, so the printed digits and their bucket label are derived from the same
// value. Previously the exact ratio was classified but printed with %.1f: 0.96x read
// "1.0× reuse: healthy warmup" (the rule puts 1.0 in partial), and 1.96x read
// "2.0× reuse: partial warm" (the rule puts 2.0 in pathological).
func shownRate(x float64) float64 {
	return math.Round(x*100) / 100
}

// OneLine renders the rolling one-line verdict an operator reads live and
// pastes into an issue thread, e.g.:
//
//	re-read rate 3.20× reuse: pathological thrash
//	re-read rate 0.90× reuse: healthy warmup
//	re-read rate n/a: not computable (no measurable read per token)
//
// The "× reuse" suffix echoes the mvp_plan readme pitch so the verdict an
// operator shares matches the README's framing verbatim. The n/a line matters:
// the default attach mode (no --token-source) never advances the token counter,
// and printing "0.0× reuse: healthy warmup" there told a thrashing rig it was
// healthy.
func (v Verdict) OneLine() string {
	if v.RereadRateX <= 0 {
		return "re-read rate n/a: " + notComputable
	}
	shown := shownRate(v.RereadRateX)
	return fmt.Sprintf("re-read rate %.2f× reuse: %s", shown, prettify(classify(shown)))
}

func prettify(c string) string {
	switch c {
	case HealthyWarmup:
		return "healthy warmup"
	case PartialWarm:
		return "partial warm"
	case PathologicalThrash:
		return "pathological thrash"
	}
	return c
}

// Summary renders the multi-line block used at the top of the ASCII report.
// The not-computable branches render n/a for both the rate and the
// classification so the block never reports a measurement it does not have.
// The nvme line is n/a only when nothing was measured: a measured 0 B/token
// (a fully resident run) keeps its 0.00.
func (v Verdict) Summary() string {
	reuse := "n/a"
	if v.ReuseRatio > 0 {
		reuse = fmt.Sprintf("%.2f", v.ReuseRatio)
	}
	rate, class := "n/a", notComputable
	if v.RereadRateX > 0 {
		shown := shownRate(v.RereadRateX)
		rate = fmt.Sprintf("%.2f× reuse", shown)
		class = prettify(classify(shown))
	}
	nvme := "n/a"
	if v.Measured {
		nvme = fmt.Sprintf("%.2f", v.NvmeBytesPerToken)
	}
	return fmt.Sprintf(
		"re-read rate %s | reuse ratio %s | classification: %s\nnvme read %s B/token (pathological baseline %.2f B/token)",
		rate, reuse, class,
		nvme, v.ExpectedMinReadPerToken,
	)
}
