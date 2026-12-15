package trace

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuperMarioYL/k3thrash/internal/thrash"
	"github.com/SuperMarioYL/k3thrash/internal/topo"
)

func TestAppendAndDelta(t *testing.T) {
	tr := New("kimi-k3", 4242, topo.KimiK3())
	now := time.Now().UTC()

	// First sample: no previous → BytesPerToken stays 0.
	rate0 := tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	if rate0 != 0 {
		t.Errorf("first Append rate = %g, want 0", rate0)
	}

	// Second sample: +1 token, +1.6 GiB read → ~1.6 GiB/token.
	rate1 := tr.Append(Sample{T: now.Add(100 * time.Millisecond), ReadBytes: 1_610_612_736, TokensSoFar: 1})
	if rate1 <= 0 {
		t.Errorf("second Append rate = %g, want > 0", rate1)
	}
	// expect ≈ 1.6 GiB
	if rate1 < 1_500_000_000 || rate1 > 1_700_000_000 {
		t.Errorf("second Append rate = %g, want ~1.6 GiB", rate1)
	}

	if len(tr.Samples) != 2 {
		t.Errorf("len(samples) = %d, want 2", len(tr.Samples))
	}
}

func TestAppendNoTokenAdvance(t *testing.T) {
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	tr.Append(Sample{T: now, ReadBytes: 100, TokensSoFar: 5})
	// Δtokens == 0 → rate must be 0 (no divide-by-zero).
	rate := tr.Append(Sample{T: now.Add(100 * time.Millisecond), ReadBytes: 200, TokensSoFar: 5})
	if rate != 0 {
		t.Errorf("rate with Δtokens=0 = %g, want 0", rate)
	}
}

func TestRateSeries(t *testing.T) {
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})                        // no delta
	tr.Append(Sample{T: now.Add(time.Second), ReadBytes: 100, TokensSoFar: 1})     // 100 B/tok
	tr.Append(Sample{T: now.Add(2 * time.Second), ReadBytes: 350, TokensSoFar: 2}) // 250 B/tok
	got := tr.RateSeries()
	if len(got) != 2 {
		t.Fatalf("len(RateSeries) = %d, want 2", len(got))
	}
	if got[0] != 100 || got[1] != 250 {
		t.Errorf("RateSeries = %v, want [100 250]", got)
	}
}

func TestFinalizeSetsVerdict(t *testing.T) {
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	baseline := 25_000_000_000.0 // pathological ~25 GiB/token
	// 3 samples each ~3× baseline → pathological
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(Sample{T: now.Add(time.Second), ReadBytes: uint64(3 * baseline), TokensSoFar: 1})
	tr.Append(Sample{T: now.Add(2 * time.Second), ReadBytes: uint64(6 * baseline), TokensSoFar: 2})

	v := tr.Finalize()
	if v.Classification == "" {
		t.Error("Finalize verdict classification empty")
	}
	if tr.FinalVerdict == nil {
		t.Error("FinalVerdict not set on trace")
	}
	if !tr.EndedAt.IsZero() && tr.EndedAt.Before(tr.StartedAt) {
		t.Error("EndedAt before StartedAt")
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	tr := New("kimi-k3", 7777, topo.KimiK3())
	now := time.Now().UTC().Truncate(time.Second)
	tr.StartedAt = now
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(Sample{T: now.Add(time.Second), ReadBytes: 1_610_612_736, TokensSoFar: 1})
	tr.Finalize()

	dir := t.TempDir()
	path := filepath.Join(dir, "trace.json")
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	loaded, err := ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if loaded.Model != tr.Model {
		t.Errorf("Model = %q, want %q", loaded.Model, tr.Model)
	}
	if loaded.PID != tr.PID {
		t.Errorf("PID = %d, want %d", loaded.PID, tr.PID)
	}
	if len(loaded.Samples) != 2 {
		t.Errorf("loaded samples = %d, want 2", len(loaded.Samples))
	}
	if loaded.FinalVerdict == nil {
		t.Error("loaded FinalVerdict nil")
	}
}

func TestWriteFileAtomicTmp(t *testing.T) {
	tr := New("kimi-k3", 1, topo.KimiK3())
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// .tmp sidecar must be gone after rename.
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("expected .tmp to be removed, stat err = %v", err)
	}
	// valid JSON
	b, _ := os.ReadFile(path)
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Errorf("output not valid JSON: %v", err)
	}
}

func TestWriteFileZeroRateVerdict(t *testing.T) {
	// Default attach mode (--token-source empty): TokensSoFar never advances,
	// so every BytesPerToken is 0 and Finalize judges a zero rate. The verdict
	// must stay JSON-serializable — v0.1.0 put +Inf in reuse_ratio and the
	// trace could never be written.
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(Sample{T: now.Add(100 * time.Millisecond), ReadBytes: 5_000_000, TokensSoFar: 0})
	v := tr.Finalize()
	if v.Classification != "healthy_warmup" {
		t.Errorf("zero-rate classification = %q, want healthy_warmup", v.Classification)
	}
	path := filepath.Join(t.TempDir(), "trace.json")
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("default no-token-source trace cannot be written: %v", err)
	}
	loaded, err := ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if loaded.FinalVerdict == nil {
		t.Fatal("round-tripped trace lost the final verdict")
	}
	if math.IsInf(loaded.FinalVerdict.ReuseRatio, 0) || math.IsNaN(loaded.FinalVerdict.ReuseRatio) {
		t.Errorf("round-tripped reuse_ratio = %v, want finite", loaded.FinalVerdict.ReuseRatio)
	}
}

func TestAppendTokenCounterReset(t *testing.T) {
	// llama.cpp restarts per-prompt token counting, so the cumulative count
	// can go backwards mid-session. The delta must be skipped (rate 0), not
	// underflowed into a huge uint64 that yields a phantom near-zero rate and
	// biases the final verdict toward healthy_warmup.
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	tr.Append(Sample{T: now, ReadBytes: 1_000, TokensSoFar: 10})
	rate := tr.Append(Sample{T: now.Add(100 * time.Millisecond), ReadBytes: 5_000, TokensSoFar: 2})
	if rate != 0 {
		t.Errorf("rate after token reset = %g, want 0", rate)
	}
	if got := tr.RateSeries(); len(got) != 0 {
		t.Errorf("RateSeries after reset = %v, want empty", got)
	}
	// Counting resumes: the next forward delta must be computed normally.
	rate = tr.Append(Sample{T: now.Add(200 * time.Millisecond), ReadBytes: 6_000, TokensSoFar: 4})
	if rate != 500 { // 1000 bytes over 2 tokens
		t.Errorf("rate after counting resumes = %g, want 500", rate)
	}
}

func TestAggregateBytesPerToken(t *testing.T) {
	// Nine tokens read nothing, the tenth reads 26e9 B. The aggregate rate must
	// divide by all ten tokens (2.6e9 B/token), not average only the one
	// reading sample (26e9 B/token, a 10x overestimate that classified a
	// 0.10x-baseline run as partial warm at v0.3.0).
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	for i := 0; i < 9; i++ {
		tr.Append(Sample{T: now.Add(time.Duration(i) * time.Second), ReadBytes: 0, TokensSoFar: uint64(i)})
	}
	tr.Append(Sample{T: now.Add(9 * time.Second), ReadBytes: 26_000_000_000, TokensSoFar: 10})

	if got := AggregateBytesPerToken(tr.Samples); got != 2_600_000_000 {
		t.Errorf("AggregateBytesPerToken = %g, want 2.6e9 (26e9 over 10 tokens)", got)
	}
	v := tr.Finalize()
	if v.NvmeBytesPerToken != 2_600_000_000 {
		t.Errorf("final nvme_bytes_per_token = %g, want 2.6e9", v.NvmeBytesPerToken)
	}
	if v.Classification != "healthy_warmup" {
		t.Errorf("classification = %q, want healthy_warmup (0.10x baseline)", v.Classification)
	}
	// The sparkline now measures every advancing interval: eight intervals that
	// read nothing plus the 8->10 interval (26e9 over 2 tokens = 13e9).
	series := tr.RateSeries()
	if got := len(series); got != 9 {
		t.Fatalf("RateSeries length = %d, want 9", got)
	}
	for i := 0; i < 8; i++ {
		if series[i] != 0 {
			t.Errorf("RateSeries[%d] = %g, want 0 (no reads in that interval)", i, series[i])
		}
	}
	if series[8] != 13_000_000_000 {
		t.Errorf("RateSeries[8] = %g, want 13e9 (26e9 over 2 tokens)", series[8])
	}
}

func TestAggregateCarriesStalledReads(t *testing.T) {
	// The aggregate must be total Δread_bytes / total Δtokens however the same
	// totals are distributed across samples. Earlier releases skipped every interval where
	// no token completed, so a batched trace discarded most of its reads.
	const perToken = 77_309_411_328
	now := time.Now().UTC()
	perTick := make([]Sample, 0, 11)
	batched := make([]Sample, 0, 11)
	for i := 0; i <= 10; i++ {
		perTick = append(perTick, Sample{
			T:           now.Add(time.Duration(i) * 100 * time.Millisecond),
			ReadBytes:   uint64(perToken * i),
			TokensSoFar: uint64(i),
		})
		// The batched-identical trace reports the same totals without a token
		// completing until the last sample.
		tokens, read := uint64(0), uint64(0)
		if i == 10 {
			tokens, read = 10, uint64(perToken)*10
		}
		batched = append(batched, Sample{
			T:           now.Add(time.Duration(i) * 100 * time.Millisecond),
			ReadBytes:   read,
			TokensSoFar: tokens,
		})
	}
	// The reproduced finding's trace ends 1,000,000 B above the per-tick final
	// sample over the same ten tokens.
	batchedFinding := make([]Sample, len(batched))
	copy(batchedFinding, batched)
	batchedFinding[len(batchedFinding)-1].ReadBytes += 1_000_000

	realistic := []Sample{
		{ReadBytes: 0, TokensSoFar: 0},
		{ReadBytes: 10_000_000_000, TokensSoFar: 0},
		{ReadBytes: 20_000_000_000, TokensSoFar: 1},
		{ReadBytes: 30_000_000_000, TokensSoFar: 1},
		{ReadBytes: 40_000_000_000, TokensSoFar: 2},
	}

	cases := []struct {
		name       string
		samples    []Sample
		want       float64
		wantClass  string
		wantReread float64
	}{
		{"per_tick", perTick, perToken, "pathological_thrash", 3.0},
		{"batched_identical", batched, perToken, "pathological_thrash", 3.0},
		{"batched_finding", batchedFinding, perToken + 100_000, "pathological_thrash", 3.0},
		{"realistic_carried", realistic, 20_000_000_000, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := AggregateBytesPerToken(c.samples)
			if math.Abs(got-c.want) > 1 {
				t.Errorf("AggregateBytesPerToken = %.0f, want %.0f (±1)", got, c.want)
			}
			if got := TokenDelta(c.samples); got != 10 && c.name != "realistic_carried" {
				t.Errorf("TokenDelta = %d, want 10", got)
			}
			if c.wantClass == "" {
				return
			}
			v := thrash.Judge(got, topo.KimiK3())
			if v.Classification != c.wantClass {
				t.Errorf("classification = %q, want %q", v.Classification, c.wantClass)
			}
			if math.Abs(v.RereadRateX-c.wantReread) > 0.01 {
				t.Errorf("reread_rate_x = %.6f, want %.1f", v.RereadRateX, c.wantReread)
			}
		})
	}
}

func TestRateSeriesIncludesResidentTokens(t *testing.T) {
	// A token that read nothing is a measured 0 B/token, not a missing value.
	// The 100-sample trigger (tokens 0..99, read_bytes 0 through token 4 then
	// 300e9 from token 5) must yield 99 entries with min 0 / max 300e9 — earlier
	// releases rendered a one-bar sparkline reading only the single reading sample.
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	for i := 0; i < 100; i++ {
		read := uint64(0)
		if i >= 5 {
			read = 300_000_000_000
		}
		tr.Append(Sample{T: now.Add(time.Duration(i) * time.Second), ReadBytes: read, TokensSoFar: uint64(i)})
	}
	got := tr.RateSeries()
	if len(got) != 99 {
		t.Fatalf("len(RateSeries) = %d, want 99 advancing intervals", len(got))
	}
	if got[0] != 0 || got[4] != 300_000_000_000 || got[98] != 0 {
		t.Errorf("RateSeries edges = [%g ... %g ... %g], want [0 ... 3e11 ... 0]", got[0], got[4], got[98])
	}
	if mn, mx := minMax(got); mn != 0 || mx != 300_000_000_000 {
		t.Errorf("RateSeries min/max = %g/%g, want 0/3e11", mn, mx)
	}

	// A fully resident 100-sample fixture (tokens advance, read_bytes flat)
	// yields 99 measured zeros instead of no series at all.
	resident := New("kimi-k3", 1, topo.KimiK3())
	for i := 0; i < 100; i++ {
		resident.Append(Sample{T: now.Add(time.Duration(i) * time.Second), ReadBytes: 0, TokensSoFar: uint64(i)})
	}
	residentSeries := resident.RateSeries()
	if len(residentSeries) != 99 {
		t.Fatalf("resident len(RateSeries) = %d, want 99", len(residentSeries))
	}
	for i, v := range residentSeries {
		if v != 0 {
			t.Fatalf("resident RateSeries[%d] = %g, want 0", i, v)
		}
	}
}

func minMax(xs []float64) (float64, float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	mn, mx := xs[0], xs[0]
	for _, x := range xs {
		if x < mn {
			mn = x
		}
		if x > mx {
			mx = x
		}
	}
	return mn, mx
}

func TestAggregateSkipsTokenReset(t *testing.T) {
	// The token-reset interval contributes neither bytes nor tokens (Append
	// skips it too); the forward pair 2 -> 4 gives 1000 B over 2 tokens.
	samples := []Sample{
		{TokensSoFar: 10, ReadBytes: 1_000},
		{TokensSoFar: 2, ReadBytes: 5_000},
		{TokensSoFar: 4, ReadBytes: 6_000},
	}
	if got := AggregateBytesPerToken(samples); got != 500 {
		t.Errorf("AggregateBytesPerToken = %g, want 500", got)
	}
	if got := AggregateBytesPerToken(nil); got != 0 {
		t.Errorf("AggregateBytesPerToken(nil) = %g, want 0", got)
	}
	if got := AggregateBytesPerToken([]Sample{{TokensSoFar: 7, ReadBytes: 90}}); got != 0 {
		t.Errorf("AggregateBytesPerToken(single sample) = %g, want 0", got)
	}
}

func TestReadFileRejectsNonTrace(t *testing.T) {
	// report used to accept any JSON object and render a confident "healthy
	// warmup" diagnosis; an empty object, a foreign document or a trace with no
	// topology must be rejected instead.
	cases := map[string]string{
		"empty object":    `{}`,
		"foreign json":    `{"schema":1,"steps":[]}`,
		"no topo":         `{"model":"kimi-k3","samples":[]}`,
		"zero baseline":   `{"model":"kimi-k3","topo":{"name":"kimi-k3"}}`,
		"missing experts": `{"model":"kimi-k3","topo":{"name":"kimi-k3","n_active":16,"expert_packed_bytes":1610612736}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "trace.json")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			if _, err := ReadFile(path); err == nil {
				t.Fatal("ReadFile accepted a non-trace document")
			} else if !strings.Contains(err.Error(), "not a k3thrash trace") {
				t.Errorf("error = %q, want it to name the trace contract", err)
			}
		})
	}
}

func TestReadFileAcceptsEmptySampleTrace(t *testing.T) {
	// An attach stopped before its first tick still writes a valid trace.
	tr := New("kimi-k3", 1, topo.KimiK3())
	tr.Finalize()
	path := filepath.Join(t.TempDir(), "trace.json")
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	loaded, err := ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile rejected a zero-sample capture: %v", err)
	}
	if len(loaded.Samples) != 0 {
		t.Errorf("samples = %d, want 0", len(loaded.Samples))
	}
}

func TestTokenDelta(t *testing.T) {
	cases := []struct {
		name    string
		samples []Sample
		want    uint64
	}{
		{"empty", nil, 0},
		{"single", []Sample{{TokensSoFar: 7}}, 0},
		{"advance_0_to_10", []Sample{{TokensSoFar: 0}, {TokensSoFar: 10}}, 10},
		{"two_advances", []Sample{{TokensSoFar: 0}, {TokensSoFar: 10}, {TokensSoFar: 25}}, 25},
		// The per-prompt reset interval is skipped, like Append and the
		// aggregate: 10 -> 2 contributes nothing, 2 -> 4 contributes 2.
		{"token_reset", []Sample{
			{TokensSoFar: 10, ReadBytes: 1_000},
			{TokensSoFar: 2, ReadBytes: 5_000},
			{TokensSoFar: 4, ReadBytes: 6_000},
		}, 2},
		// A backwards read counter is skipped too: the pair has no usable
		// evidence even though the token counter advanced.
		{"read_regression", []Sample{
			{TokensSoFar: 0, ReadBytes: 1_000},
			{TokensSoFar: 5, ReadBytes: 500},
		}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := TokenDelta(c.samples); got != c.want {
				t.Errorf("TokenDelta = %d, want %d", got, c.want)
			}
		})
	}
}

func TestFinalizeMeasuredVerdictRendering(t *testing.T) {
	// A token delta was observed, so the verdict carries a real measurement —
	// including a measured 0 B/token, which must keep printing 0.00.
	now := time.Now().UTC()
	measured := New("kimi-k3", 1, topo.KimiK3())
	measured.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	measured.Append(Sample{T: now.Add(time.Second), ReadBytes: 1_000, TokensSoFar: 10})
	if v := measured.Finalize(); !v.Measured {
		t.Error("Finalize verdict Measured = false, want true (10 tokens advanced)")
	} else if sum := v.Summary(); !strings.Contains(sum, "nvme read 100.00 B/token") {
		t.Errorf("measured Summary = %q, want the 100.00 B/token rate", sum)
	}

	resident := New("kimi-k3", 1, topo.KimiK3())
	resident.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	resident.Append(Sample{T: now.Add(time.Second), ReadBytes: 0, TokensSoFar: 10})
	if v := resident.Finalize(); !v.Measured {
		t.Error("fully resident verdict Measured = false, want true (10 tokens advanced)")
	} else if sum := v.Summary(); !strings.Contains(sum, "nvme read 0.00 B/token") {
		t.Errorf("resident Summary = %q, want the measured 0.00 B/token", sum)
	}

	// No token advance at all: nothing was measured, so the block must say n/a
	// instead of pasting a fabricated 0.00 measurement.
	unmeasured := New("kimi-k3", 1, topo.KimiK3())
	unmeasured.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	unmeasured.Append(Sample{T: now.Add(time.Second), ReadBytes: 5_000_000, TokensSoFar: 0})
	if v := unmeasured.Finalize(); v.Measured {
		t.Error("constant-token verdict Measured = true, want false")
	} else if sum := v.Summary(); !strings.Contains(sum, "nvme read n/a") || strings.Contains(sum, "nvme read 0.00") {
		t.Errorf("unmeasured Summary = %q, want nvme read n/a and no 0.00", sum)
	}
}

func TestReadFilePreservesMeasuredRendering(t *testing.T) {
	// Measured is json:"-", so a saved trace re-derives it from its samples:
	// report must keep printing the stored rate for a measured capture.
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(Sample{T: now.Add(time.Second), ReadBytes: 1_000, TokensSoFar: 10})
	tr.Finalize()
	path := filepath.Join(t.TempDir(), "trace.json")
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	loaded, err := ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if loaded.FinalVerdict == nil || !loaded.FinalVerdict.Measured {
		t.Fatal("loaded verdict lost the measured fact")
	}
	if sum := loaded.FinalVerdict.Summary(); !strings.Contains(sum, "nvme read 100.00 B/token") {
		t.Errorf("loaded Summary = %q, want the stored 100.00 B/token rate", sum)
	}
}

func TestReadFilePreservesResidentMeasuredRendering(t *testing.T) {
	// The same re-derivation must keep a fully resident saved trace measured:
	// tokens advanced while read_bytes stayed flat, so a post-hoc report prints
	// the measured 0.00 B/token instead of n/a.
	tr := New("kimi-k3", 1, topo.KimiK3())
	now := time.Now().UTC()
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(Sample{T: now.Add(time.Second), ReadBytes: 0, TokensSoFar: 10})
	tr.Finalize()
	path := filepath.Join(t.TempDir(), "trace.json")
	if err := tr.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	loaded, err := ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if loaded.FinalVerdict == nil || !loaded.FinalVerdict.Measured {
		t.Fatal("loaded resident verdict lost the measured fact")
	}
	if sum := loaded.FinalVerdict.Summary(); !strings.Contains(sum, "nvme read 0.00 B/token") {
		t.Errorf("loaded resident Summary = %q, want the measured 0.00 B/token", sum)
	}
}

func TestPerfBlockAccumulationAggregateContract(t *testing.T) {
	// The v0.5.0 accumulation contract end-to-end: generation 1 reads 1034
	// tokens at 1.0x baseline, generation 2 reads 1034 tokens at 3.0x. With the
	// restarted counters accumulated the trace carries 2068 tokens, so the
	// aggregate is total read / 2068 = 2.0x baseline (pathological). Earlier
	// releases dropped the second pair at Append's monotonic guard and reported 1.00x
	// partial_warm over 1034 tokens.
	baseline := topo.ExpectedMinReadPerToken(topo.KimiK3())
	gen1Read := uint64(1034 * baseline)
	gen2Read := uint64(3 * 1034 * baseline)
	now := time.Now().UTC()

	tr := New("kimi-k3", 1, topo.KimiK3())
	tr.Append(Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(Sample{T: now.Add(time.Second), ReadBytes: gen1Read, TokensSoFar: 1034})
	tr.Append(Sample{T: now.Add(2 * time.Second), ReadBytes: gen1Read + gen2Read, TokensSoFar: 2068})

	want := baseline * 2.0 // 2068 tokens, 2x baseline each
	if got := AggregateBytesPerToken(tr.Samples); math.Abs(got-want) > 1 {
		t.Errorf("AggregateBytesPerToken = %.2f, want %.2f (±1)", got, want)
	}
	v := tr.Finalize()
	if math.Abs(v.NvmeBytesPerToken-want) > 1 {
		t.Errorf("final nvme_bytes_per_token = %.2f, want %.2f (±1)", v.NvmeBytesPerToken, want)
	}
	if math.Abs(v.RereadRateX-2.0) > 1e-9 {
		t.Errorf("reread_rate_x = %.6f, want 2.0", v.RereadRateX)
	}
	if v.Classification != "pathological_thrash" {
		t.Errorf("classification = %q, want pathological_thrash", v.Classification)
	}
}
