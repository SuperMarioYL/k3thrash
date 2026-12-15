package thrash

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/SuperMarioYL/k3thrash/internal/topo"
)

func TestJudge(t *testing.T) {
	tt := topo.KimiK3()
	baseline := topo.ExpectedMinReadPerToken(tt) // ~25.7 GiB/token

	cases := []struct {
		name        string
		actual      float64
		wantClass   string
		wantRereadX float64 // approximate
	}{
		{"zero_read_resident", 0, HealthyWarmup, 0},
		{"half_baseline_healthy", baseline * 0.5, HealthyWarmup, 0.5},
		{"near_baseline_0p9_healthy", baseline * 0.9, HealthyWarmup, 0.9},
		{"boundary_1p0_partial", baseline * 1.0, PartialWarm, 1.0},
		{"1p5_partial", baseline * 1.5, PartialWarm, 1.5},
		{"2p0_pathological", baseline * 2.0, PathologicalThrash, 2.0},
		{"3p2_pathological", baseline * 3.2, PathologicalThrash, 3.2},
		{"10x_pathological", baseline * 10.0, PathologicalThrash, 10.0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := Judge(c.actual, tt)
			if v.Classification != c.wantClass {
				t.Errorf("classification = %q, want %q", v.Classification, c.wantClass)
			}
			if math.Abs(v.RereadRateX-c.wantRereadX) > 0.01 {
				t.Errorf("reread_rate_x = %.4f, want %.4f", v.RereadRateX, c.wantRereadX)
			}
			// inverse relationship
			if v.RereadRateX > 0 {
				wantReuse := 1 / v.RereadRateX
				if math.Abs(v.ReuseRatio-wantReuse) > 0.01 {
					t.Errorf("reuse_ratio = %.4f, want %.4f (1/reread_rate_x)", v.ReuseRatio, wantReuse)
				}
			}
		})
	}
}

func TestVerdictOneLine(t *testing.T) {
	tt := topo.KimiK3()
	baseline := topo.ExpectedMinReadPerToken(tt)

	v := Judge(baseline*3.2, tt)
	got := v.OneLine()
	if want := "re-read rate 3.20× reuse: pathological thrash"; got != want {
		t.Errorf("OneLine() = %q, want %q", got, want)
	}

	v2 := Judge(baseline*0.9, tt)
	got2 := v2.OneLine()
	if want := "re-read rate 0.90× reuse: healthy warmup"; got2 != want {
		t.Errorf("OneLine() = %q, want %q", got2, want)
	}
}

func TestDisplayedRateMatchesBucket(t *testing.T) {
	// The printed rate and its label must come from the same quantized value:
	// rounding across a documented threshold may not leave the label in the old
	// bucket (earlier releases printed "1.0× healthy" and "2.0× partial").
	tt := topo.KimiK3()
	baseline := topo.ExpectedMinReadPerToken(tt)
	rows := []struct {
		multiplier float64
		rate       string
		label      string
	}{
		{0.96, "0.96", "healthy warmup"},
		{1.04, "1.04", "partial warm"},
		{1.96, "1.96", "partial warm"},
		{2.04, "2.04", "pathological thrash"},
		{3.2, "3.20", "pathological thrash"},
	}
	shownPattern := regexp.MustCompile(`re-read rate ([\d.]+)× reuse`)
	for _, row := range rows {
		t.Run(row.rate, func(t *testing.T) {
			v := Judge(baseline*row.multiplier, tt)
			oneLine := v.OneLine()
			if !strings.Contains(oneLine, "× reuse: "+row.label) {
				t.Errorf("OneLine = %q, want label %q", oneLine, row.label)
			}
			m := shownPattern.FindStringSubmatch(oneLine)
			if m == nil || m[1] != row.rate {
				t.Fatalf("OneLine = %q, want displayed rate %s", oneLine, row.rate)
			}
			sum := v.Summary()
			if !strings.HasPrefix(sum, "re-read rate "+row.rate+"× reuse") {
				t.Errorf("Summary = %q, want the same %s rate digits", sum, row.rate)
			}
			if !strings.Contains(sum, "classification: "+row.label) {
				t.Errorf("Summary = %q, want label %q", sum, row.label)
			}
			// The label is the documented bucket of the printed rate.
			parsed, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				t.Fatalf("parse displayed rate %q: %v", m[1], err)
			}
			if got := prettify(classify(parsed)); got != row.label {
				t.Errorf("classify(%.2f) = %q, want the printed label %q", parsed, got, row.label)
			}
			// The serialized verdict keeps its exact, unquantized values.
			if math.Abs(v.RereadRateX-row.multiplier) > 0.01 {
				t.Errorf("serialized reread_rate_x = %.4f, want %.2f", v.RereadRateX, row.multiplier)
			}
		})
	}

	// The 0.96x verdict still serializes the exact value and the exact bucket.
	raw, err := json.Marshal(Judge(baseline*0.96, tt))
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	for _, want := range []string{`"reread_rate_x":0.96`, `"classification":"healthy_warmup"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("serialized verdict = %s, want %s", raw, want)
		}
	}
}

func TestJudgeDegenerate(t *testing.T) {
	// Empty topology: baseline 0 → verdict should be healthy, not panic.
	empty := topo.Topo{}
	v := Judge(12345.0, empty)
	if v.Classification != HealthyWarmup {
		t.Errorf("degenerate topo classification = %q, want %q", v.Classification, HealthyWarmup)
	}
	if v.RereadRateX != 0 {
		t.Errorf("degenerate topo reread_rate_x = %v, want 0", v.RereadRateX)
	}
}

func TestSummaryNonEmpty(t *testing.T) {
	tt := topo.KimiK3()
	v := Judge(topo.ExpectedMinReadPerToken(tt)*2.5, tt)
	if v.Summary() == "" {
		t.Error("Summary() returned empty string")
	}
}

func TestJudgeDegenerateJSONSafe(t *testing.T) {
	// The degenerate branches (no measurable read / degenerate topo) must not
	// put +Inf in ReuseRatio: encoding/json refuses to serialize it, which
	// made v0.1.0 unable to write trace.json for the default attach mode.
	tt := topo.KimiK3()
	for _, v := range []Verdict{Judge(0, tt), Judge(12345.0, topo.Topo{})} {
		if v.ReuseRatio != 0 {
			t.Errorf("degenerate ReuseRatio = %v, want 0 (not-computable sentinel)", v.ReuseRatio)
		}
		if v.RereadRateX != 0 {
			t.Errorf("degenerate RereadRateX = %v, want 0", v.RereadRateX)
		}
		if v.Classification != HealthyWarmup {
			t.Errorf("degenerate classification = %q, want %q", v.Classification, HealthyWarmup)
		}
		if _, err := json.Marshal(v); err != nil {
			t.Errorf("json.Marshal(verdict) failed: %v", err)
		}
		if !strings.Contains(v.Summary(), "n/a") {
			t.Errorf("Summary for not-computable reuse should render n/a: %q", v.Summary())
		}
	}
}

func TestNotComputableRendering(t *testing.T) {
	// The default attach mode (no --token-source) never advances the token
	// counter, so every rate is 0 and the verdict lands in the not-computable
	// branch. The human strings must say so instead of printing
	// "0.0× reuse: healthy warmup" — v0.3.0 told a thrashing rig it was healthy
	// while the adjacent Summary line said "reuse ratio n/a".
	tt := topo.KimiK3()
	for name, v := range map[string]Verdict{
		"no_token_delta": Judge(0, tt),
		"degenerate":     Judge(12_345, topo.Topo{}),
	} {
		t.Run(name, func(t *testing.T) {
			line := v.OneLine()
			if strings.Contains(line, "0.0×") {
				t.Errorf("OneLine claims a 0.0x reading for an unmeasured run: %q", line)
			}
			if !strings.Contains(line, "n/a") || !strings.Contains(line, "not computable") {
				t.Errorf("OneLine = %q, want n/a + not computable", line)
			}
			sum := v.Summary()
			if !strings.Contains(sum, "classification: not computable") {
				t.Errorf("Summary = %q, want classification: not computable", sum)
			}
			if strings.Contains(sum, "classification: healthy warmup") {
				t.Errorf("Summary claims a healthy measurement it does not have: %q", sum)
			}
			// The serialized contract keeps the v0.2.0 sentinel values.
			if v.Classification != HealthyWarmup || v.ReuseRatio != 0 || v.RereadRateX != 0 {
				t.Errorf("serialized sentinel changed: %+v", v)
			}
		})
	}
}

func TestMeasuredRenderingUnchanged(t *testing.T) {
	tt := topo.KimiK3()
	baseline := topo.ExpectedMinReadPerToken(tt)
	if got, want := Judge(baseline*3.0, tt).Summary(),
		"re-read rate 3.00× reuse | reuse ratio 0.33 | classification: pathological thrash"; !strings.HasPrefix(got, want) {
		t.Errorf("Summary = %q, want prefix %q", got, want)
	}
}

func TestJudgeWithTokenDeltaMeasuredRendering(t *testing.T) {
	// The zero-rate sentinel covers two different facts. A measured 0 B/token
	// (tokens advanced, none read — fully resident) keeps its 0.00; an
	// unmeasured run (no token delta at all) renders n/a.
	tt := topo.KimiK3()
	sum := JudgeWithTokenDelta(0, 50, tt).Summary()
	if !strings.Contains(sum, "nvme read 0.00 B/token") {
		t.Errorf("measured 0 B/token Summary = %q, want nvme read 0.00 B/token", sum)
	}
	if !strings.Contains(sum, "classification: not computable") {
		t.Errorf("measured 0 B/token Summary = %q, want the not-computable classification", sum)
	}

	for name, v := range map[string]Verdict{
		"zero_delta": JudgeWithTokenDelta(0, 0, tt),
		"judge":      Judge(0, tt),
	} {
		t.Run(name, func(t *testing.T) {
			sum := v.Summary()
			if !strings.Contains(sum, "nvme read n/a") {
				t.Errorf("Summary = %q, want nvme read n/a", sum)
			}
			if strings.Contains(sum, "nvme read 0.00") {
				t.Errorf("Summary pasted an unmeasured 0.00: %q", sum)
			}
			if v.Measured {
				t.Errorf("Measured = true for an unmeasured verdict")
			}
		})
	}
}

func TestVerdictMeasuredNotSerialized(t *testing.T) {
	// The trace schema must not gain the display-only Measured flag.
	b, err := json.Marshal(JudgeWithTokenDelta(0, 50, topo.KimiK3()))
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(strings.ToLower(string(b)), "measured") {
		t.Errorf("serialized verdict carries the display flag: %s", b)
	}
}
