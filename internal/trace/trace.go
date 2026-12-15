// Package trace records the per-token NVMe-read trace and exports it as JSON
// for pasting into the issue thread that reported the drifting-tps symptom.
package trace

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/SuperMarioYL/k3thrash/internal/thrash"
	"github.com/SuperMarioYL/k3thrash/internal/topo"
)

// Sample is one observation point in the trace: when it was taken, the
// cumulative /proc/<pid>/io.read_bytes at that instant, and the cumulative
// decode-token count the tokensource reported at the same instant.
type Sample struct {
	T             time.Time `json:"t"`
	ReadBytes     uint64    `json:"read_bytes"`
	TokensSoFar   uint64    `json:"tokens_so_far"`
	BytesPerToken float64   `json:"bytes_per_token,omitempty"` // derived Δread_bytes/Δtokens vs prev sample
}

// Trace is the exportable record of one attach session.
type Trace struct {
	Model        string          `json:"model"`
	Topo         topo.Topo       `json:"topo"`
	PID          int             `json:"pid"`
	StartedAt    time.Time       `json:"started_at"`
	EndedAt      time.Time       `json:"ended_at,omitempty"`
	Samples      []Sample        `json:"samples"`
	FinalVerdict *thrash.Verdict `json:"final_verdict,omitempty"`
}

// New constructs an empty Trace for the given model/pid/topo with a start ts.
func New(model string, pid int, t topo.Topo) *Trace {
	return &Trace{
		Model:     model,
		Topo:      t,
		PID:       pid,
		StartedAt: time.Now().UTC(),
		Samples:   make([]Sample, 0, 600), // ~1 min @10Hz
	}
}

// Append records a raw sample (T + ReadBytes + TokensSoFar) and back-fills the
// derived BytesPerToken delta against the previous sample. Returns the
// computed per-token rate (0 if this is the first sample or Δtokens == 0).
func (tr *Trace) Append(s Sample) float64 {
	if len(tr.Samples) > 0 {
		prev := tr.Samples[len(tr.Samples)-1]
		// Compare before subtracting: llama.cpp restarts per-prompt token
		// counting, so TokensSoFar can go backwards mid-session; a raw uint64
		// subtraction would underflow and yield a phantom near-zero rate that
		// biases the verdict toward healthy_warmup.
		if s.TokensSoFar > prev.TokensSoFar && s.ReadBytes >= prev.ReadBytes {
			s.BytesPerToken = float64(s.ReadBytes-prev.ReadBytes) /
				float64(s.TokensSoFar-prev.TokensSoFar)
		}
	}
	tr.Samples = append(tr.Samples, s)
	return s.BytesPerToken
}

// eachCountedInterval walks the cumulative counters once and calls fn with the
// read and token deltas of every interval in which the token counter advanced.
//
// Reads accumulate between token completions, so they are carried from the last
// counted point rather than sampled per tick: a batched trace that reads for ten
// ticks and completes ten tokens at the end must produce the same rate as the
// per-tick trace of the same totals. When either counter goes backwards — a read
// counter regression, or llama.cpp restarting its per-prompt token count — the
// interval is dropped and the walk re-bases on that sample, so the broken
// interval contributes nothing.
func eachCountedInterval(samples []Sample, fn func(readDelta, tokenDelta uint64)) {
	if len(samples) == 0 {
		return
	}
	baseRead := samples[0].ReadBytes
	prevTokens := samples[0].TokensSoFar
	for _, cur := range samples[1:] {
		if cur.ReadBytes < baseRead || cur.TokensSoFar < prevTokens {
			baseRead = cur.ReadBytes
			prevTokens = cur.TokensSoFar
			continue
		}
		if cur.TokensSoFar == prevTokens {
			// No token completed: leave the read base untouched so these bytes
			// are credited to the next advancing interval.
			continue
		}
		fn(cur.ReadBytes-baseRead, cur.TokensSoFar-prevTokens)
		baseRead = cur.ReadBytes
		prevTokens = cur.TokensSoFar
	}
}

// RateSeries returns the per-token read-rate series suitable for sparkline
// rendering: one entry per advancing token interval, including a measured 0
// B/token (tokens advanced while the process read nothing — a fully resident
// run). Derived from the same counter walk as AggregateBytesPerToken, so the
// sparkline and the verdict cannot contradict each other.
func (tr *Trace) RateSeries() []float64 {
	out := make([]float64, 0, len(tr.Samples))
	eachCountedInterval(tr.Samples, func(readDelta, tokenDelta uint64) {
		out = append(out, float64(readDelta)/float64(tokenDelta))
	})
	return out
}

// Finalize computes and stores the aggregate final verdict across all samples
// (aggregate bytes per token) and stamps the end time. Returns the verdict.
func (tr *Trace) Finalize() thrash.Verdict {
	tr.EndedAt = time.Now().UTC()
	v := thrash.JudgeWithTokenDelta(AggregateBytesPerToken(tr.Samples), TokenDelta(tr.Samples), tr.Topo)
	tr.FinalVerdict = &v
	return v
}

// TokenDelta returns the decode tokens observed between consecutive samples,
// using the same counter walk as AggregateBytesPerToken: an interval where the
// token counter did not advance, or went backwards (the per-prompt reset),
// contributes nothing. The verdict uses it to tell "nothing was measured" from
// a measured 0 B/token.
func TokenDelta(samples []Sample) uint64 {
	var delta uint64
	eachCountedInterval(samples, func(_, tokenDelta uint64) {
		delta += tokenDelta
	})
	return delta
}

// AggregateBytesPerToken returns the trace-wide NVMe read rate over the
// cumulative counters: total Δread_bytes / total Δtokens, where a token
// interval is credited with every byte read since the last counted point. Reads
// that accumulated while no token completed are therefore carried into the next
// interval instead of being discarded, and the result no longer depends on how
// the same totals happen to be distributed across samples.
//
// It deliberately does not average the per-sample BytesPerToken values: a
// resident run reads nothing during most tokens, and averaging only the samples
// that did read would score the run by its rare read bursts — a 10x
// overestimate against the trace's own counters. Pairing cumulative counters
// keeps every token in the denominator, which is what "aggregate bytes per
// token" means. Returns 0 when no token delta was observed (unmeasured or
// fully resident), the not-computable sentinel the verdict engine documents.
func AggregateBytesPerToken(samples []Sample) float64 {
	var readDelta, tokenDelta uint64
	eachCountedInterval(samples, func(r, t uint64) {
		readDelta += r
		tokenDelta += t
	})
	if tokenDelta == 0 {
		return 0
	}
	return float64(readDelta) / float64(tokenDelta)
}

// WriteFile encodes the trace as indented JSON to path. Atomic-ish: writes to
// a sibling .tmp then renames, so a Ctrl-C mid-write never leaves a half JSON.
func (tr *Trace) WriteFile(path string) error {
	b, err := json.MarshalIndent(tr, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadFile loads a trace from a JSON file (used by the report command). The
// decoded trace must pass Validate: a JSON document that merely parses (an empty
// object, a truncated write, an unrelated file) otherwise renders a confident
// "healthy warmup" report against a zero topology.
func ReadFile(path string) (*Trace, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tr Trace
	if err := json.Unmarshal(b, &tr); err != nil {
		return nil, err
	}
	if err := tr.Validate(); err != nil {
		return nil, err
	}
	// Measured is json:"-" so it is not stored; a saved trace carries the
	// evidence in its samples. Without this, report would render the stored
	// verdict's measured rate as "nvme read n/a".
	if tr.FinalVerdict != nil {
		tr.FinalVerdict.Measured = TokenDelta(tr.Samples) > 0
	}
	return &tr, nil
}

// Validate reports whether tr carries what a k3thrash trace must have: the model
// name and the expert topology the run was judged against. Samples may be empty
// — an attach stopped before its first tick is a real capture — so the sample
// list is not required.
func (tr *Trace) Validate() error {
	switch {
	case tr.Model == "":
		return fmt.Errorf("not a k3thrash trace: model is empty")
	case tr.Topo.Name == "":
		return fmt.Errorf("not a k3thrash trace: topo.name is empty")
	case tr.Topo.NExperts <= 0:
		return fmt.Errorf("not a k3thrash trace: topo.n_experts is %d", tr.Topo.NExperts)
	case tr.Topo.NActive <= 0:
		return fmt.Errorf("not a k3thrash trace: topo.n_active is %d", tr.Topo.NActive)
	case tr.Topo.ExpertPackedBytes <= 0:
		return fmt.Errorf("not a k3thrash trace: topo.expert_packed_bytes is %d", tr.Topo.ExpertPackedBytes)
	}
	return nil
}
