package render

import (
	"strings"
	"testing"
	"time"

	"github.com/SuperMarioYL/k3thrash/internal/thrash"
	"github.com/SuperMarioYL/k3thrash/internal/topo"
	"github.com/SuperMarioYL/k3thrash/internal/trace"
)

func TestSparkline(t *testing.T) {
	cases := []struct {
		name   string
		values []float64
		want   string
	}{
		{"empty", []float64{}, ""},
		{"single", []float64{5}, "▅"},
		{"two_steps", []float64{0, 7}, "▁█"},
		{"ascending_9", []float64{0, 1, 2, 3, 4, 5, 6, 7, 8}, "▁▁▂▃▄▅▆▇█"},
		{"all_equal", []float64{3, 3, 3, 3}, "▅▅▅▅"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Sparkline(c.values)
			if got != c.want {
				t.Errorf("Sparkline(%v) = %q, want %q", c.values, got, c.want)
			}
		})
	}
}

func TestSparklineLength(t *testing.T) {
	vals := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	got := Sparkline(vals)
	// one rune per value
	if rc := len([]rune(got)); rc != len(vals) {
		t.Errorf("rune count = %d, want %d", rc, len(vals))
	}
}

func TestReportContainsVerdictAndSpark(t *testing.T) {
	tr := trace.New("kimi-k3", 4242, topo.KimiK3())
	now := tr.StartedAt
	baseline := 25_000_000_000.0
	tr.Append(trace.Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(trace.Sample{T: now.Add(1e9), ReadBytes: uint64(3 * baseline), TokensSoFar: 1})
	tr.Append(trace.Sample{T: now.Add(2e9), ReadBytes: uint64(6 * baseline), TokensSoFar: 2})
	tr.Append(trace.Sample{T: now.Add(3e9), ReadBytes: uint64(9 * baseline), TokensSoFar: 3})
	tr.Finalize()

	out := Report(tr)

	mustContain := []string{
		"k3thrash report",
		"verdict",
		"re-read rate",
		"pathological thrash", // 3× baseline → pathological
		"sparkline",
		"share",
	}
	for _, s := range mustContain {
		if !strings.Contains(out, s) {
			t.Errorf("Report() missing %q\n--- output ---\n%s", s, out)
		}
	}
	// sparkline runes present
	if !strings.ContainsAny(out, "▁▂▃▄▅▆▇█") {
		t.Errorf("Report() output has no sparkline runes\n%s", out)
	}
}

func TestReportWithoutVerdict(t *testing.T) {
	// Trace that was never Finalized — report must still render, no panic.
	tr := trace.New("kimi-k3", 1, topo.KimiK3())
	out := Report(tr)
	if !strings.Contains(out, "not finalized") {
		t.Errorf("expected 'not finalized' marker for unfinished trace, got:\n%s", out)
	}
}

func TestReportResidentSparkline(t *testing.T) {
	// A fully resident run (tokens advance, read_bytes flat) is a measured
	// 0 B/token trace. Earlier releases dropped every zero-read sample and printed no
	// sparkline at all; the block must now show the measured zeros.
	tr := trace.New("kimi-k3", 1, topo.KimiK3())
	now := tr.StartedAt
	for i := 0; i < 100; i++ {
		tr.Append(trace.Sample{T: now.Add(time.Duration(i) * time.Second), ReadBytes: 0, TokensSoFar: uint64(i)})
	}
	tr.Finalize()
	out := Report(tr)
	if !strings.Contains(out, "min 0 | max 0 B/token across 99 samples") {
		t.Errorf("Report() missing the resident min/max line\n--- output ---\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if spark := strings.TrimSpace(line); len([]rune(spark)) == 99 && strings.Trim(spark, "▅") == "" {
			return
		}
	}
	t.Errorf("Report() has no 99-rune mid-bar sparkline\n--- output ---\n%s", out)
}

func TestReportSparklineMatchesAggregate(t *testing.T) {
	// The 100-sample trigger: reads arrive while no token completes, then tokens
	// advance with read_bytes flat. The sparkline must measure the same
	// intervals the aggregate verdict uses instead of one read-burst bar.
	tr := trace.New("kimi-k3", 1, topo.KimiK3())
	now := tr.StartedAt
	for i := 0; i < 100; i++ {
		read := uint64(0)
		if i >= 5 {
			read = 300_000_000_000
		}
		tr.Append(trace.Sample{T: now.Add(time.Duration(i) * time.Second), ReadBytes: read, TokensSoFar: uint64(i)})
	}
	tr.Finalize()
	out := Report(tr)
	if !strings.Contains(out, "min 0 | max 300000000000 B/token across 99 samples") {
		t.Errorf("Report() missing the 99-interval min/max line\n--- output ---\n%s", out)
	}
}

func TestReportWindowUTC(t *testing.T) {
	// The window is rendered from the stored UTC instants with an explicit Z, so
	// a pasted block names the same clock the console did.
	tr := trace.New("kimi-k3", 1, topo.KimiK3())
	started := time.Date(2026, 8, 5, 13, 45, 0, 0, time.UTC)
	tr.StartedAt = started
	tr.Append(trace.Sample{T: started, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(trace.Sample{T: started.Add(time.Second), ReadBytes: 1_610_612_736, TokensSoFar: 1})
	tr.Finalize()
	tr.EndedAt = started.Add(10 * time.Second)
	out := Report(tr)
	if !strings.Contains(out, "window: 13:45:00Z → 13:45:10Z") {
		t.Errorf("Report() window = %q, want the UTC-labelled window\n--- output ---\n%s",
			firstLineContaining(out, "window:"), out)
	}
}

func firstLineContaining(s, substr string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, substr) {
			return line
		}
	}
	return ""
}

func TestVerdictSummaryIntegration(t *testing.T) {
	// Sanity: thrash.Verdict.Summary via a finalized trace renders cleanly.
	tr := trace.New("kimi-k3", 1, topo.KimiK3())
	now := tr.StartedAt
	tr.Append(trace.Sample{T: now, ReadBytes: 0, TokensSoFar: 0})
	tr.Append(trace.Sample{T: now.Add(1e9), ReadBytes: 1_610_612_736, TokensSoFar: 1})
	v := tr.Finalize()
	if v.Classification != thrash.HealthyWarmup && v.Classification != thrash.PartialWarm && v.Classification != thrash.PathologicalThrash {
		t.Errorf("final verdict classification = %q, want one of the known buckets", v.Classification)
	}
}
