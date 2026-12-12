package report

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/kpi"
)

func pt(cps, carried, blk, fail, dc99, loss, mos, conc float64) Point {
	return Point{PlannedCPS: ptr(cps), CarriedCPSIn: ptr(carried), CarriedCPSOut: ptr(carried), BlockingPct: ptr(blk),
		FailurePct: ptr(fail), DCreateP99ms: ptr(dc99), SRDP99ms: ptr(900), LossPct: ptr(loss), MOSP05: ptr(mos),
		Concurrent: ptr(conc), Seizures: 1000, ASRp: ptr(60)}
}

func TestPlannedCPSProfile(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	r := Run{PlannedCPS: json.RawMessage(`[{"from":"2026-01-01T10:05:00Z","cps":20},{"from":"2026-01-01T10:00:00Z","cps":10}]`)}
	if v := r.PlannedCPSAt(t0.Add(time.Minute)); v == nil || *v != 10 {
		t.Fatalf("got %v", v)
	}
	if v := r.PlannedCPSAt(t0.Add(6 * time.Minute)); v == nil || *v != 20 {
		t.Fatalf("got %v", v)
	}
	if v := r.PlannedCPSAt(t0.Add(-time.Minute)); v != nil {
		t.Fatalf("before profile: %v", *v)
	}
	if v := (Run{PlannedCPS: json.RawMessage(`7.5`)}).PlannedCPSAt(t0); v == nil || *v != 7.5 {
		t.Fatal("constant")
	}
	if (Run{}).PlannedCPSAt(t0) != nil {
		t.Fatal("no plan must be nil, never 0")
	}
}

func TestAnalyzeKneeAndCapacities(t *testing.T) {
	pts := []Point{ // deliberately unsorted
		pt(30, 30, 0, 0.2, 30, 0.5, 4.2, 300),
		pt(10, 10, 0, 0.1, 25, 0.2, 4.3, 100),
		pt(40, 31, 4, 6, 300, 3, 3.1, 310), // knee: not following, blocking, failures, P99, loss, MOS
		pt(20, 20, 0, 0.1, 26, 0.3, 4.3, 200),
		pt(50, 25, 9, 12, 900, 5, 2.5, 250),
	}
	r := Analyze(Run{ID: 1}, pts, DefaultThresholds())
	if r.KneeIndex == nil || *r.KneeIndex != 3 {
		t.Fatalf("knee %v", r.KneeIndex)
	}
	want := []string{"carried CPS in", "internal blocking", "5xx/timeout share", "D_Create P99", "RTP loss", "MOS P05"}
	joined := strings.Join(r.KneeReasons, "|")
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Errorf("knee reasons %q miss %q", joined, w)
		}
	}
	if r.SignalingCapacityCPS == nil || *r.SignalingCapacityCPS != 30 {
		t.Fatalf("signaling capacity %v", r.SignalingCapacityCPS)
	}
	if r.MediaCapacityConcurrent == nil || *r.MediaCapacityConcurrent != 300 {
		t.Fatalf("media capacity %v", r.MediaCapacityConcurrent)
	}
}

// Media and signaling limits are reported separately: a media-only problem
// does not cut signaling capacity.
func TestAnalyzeMediaOnly(t *testing.T) {
	pts := []Point{pt(10, 10, 0, 0, 25, 0.1, 4.3, 100), pt(20, 20, 0, 0, 25, 2.5, 3.9, 200), pt(30, 30, 0, 0, 25, 3, 3.5, 300)}
	r := Analyze(Run{}, pts, DefaultThresholds())
	if r.MediaCapacityConcurrent == nil || *r.MediaCapacityConcurrent != 100 {
		t.Fatalf("media %v", r.MediaCapacityConcurrent)
	}
	if r.SignalingCapacityCPS == nil || *r.SignalingCapacityCPS != 30 {
		t.Fatalf("signaling %v", r.SignalingCapacityCPS)
	}
	if r.KneeIndex == nil || *r.KneeIndex != 1 {
		t.Fatalf("knee (any layer) %v", r.KneeIndex)
	}
}

func TestAnalyzeSignalingOnly(t *testing.T) {
	pts := []Point{pt(10, 10, 0, 0, 25, 0.1, 4.3, 100), pt(20, 20, 0, 0, 250, 0.1, 4.3, 200), pt(30, 30, 0, 0, 25, 0.1, 4.3, 300)}
	r := Analyze(Run{}, pts, DefaultThresholds())
	if r.SignalingCapacityCPS == nil || *r.SignalingCapacityCPS != 10 {
		t.Fatalf("signaling %v", r.SignalingCapacityCPS)
	}
	if r.MediaCapacityConcurrent == nil || *r.MediaCapacityConcurrent != 300 {
		t.Fatalf("media %v", r.MediaCapacityConcurrent)
	}
}

func TestAnalyzeNoKneeAndEmpty(t *testing.T) {
	r := Analyze(Run{}, []Point{pt(10, 10, 0, 0, 25, 0.1, 4.3, 100), pt(20, 20, 0, 0, 26, 0.1, 4.3, 200)}, DefaultThresholds())
	if r.KneeIndex != nil || r.SignalingCapacityCPS == nil || *r.SignalingCapacityCPS != 20 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(strings.Join(r.Notes, " "), "no knee") {
		t.Fatal(r.Notes)
	}
	e := Analyze(Run{}, nil, DefaultThresholds())
	if e.KneeIndex != nil || e.SignalingCapacityCPS != nil || len(e.Notes) == 0 {
		t.Fatalf("%+v", e)
	}
}

func TestRenderers(t *testing.T) {
	r := Analyze(Run{ID: 7, Label: `a<b>"c`}, []Point{pt(10, 10, 0, 0, 25, 0.1, 4.3, 100), pt(20, 14, 5, 3, 300, 2, 3, 140)}, DefaultThresholds())
	var b strings.Builder
	WriteText(&b, r)
	if !strings.Contains(b.String(), "Capacity knee: point 1") || !strings.Contains(b.String(), "not measurements") {
		t.Fatal(b.String())
	}
	b.Reset()
	if err := WriteCSV(&b, r); err != nil || strings.Count(b.String(), "\n") != 3 || !strings.Contains(b.String(), ",knee,") {
		t.Fatal(b.String(), err)
	}
	b.Reset()
	if err := WriteSVG(&b, r); err != nil || !strings.HasPrefix(b.String(), "<svg") || strings.Contains(b.String(), "a<b>") {
		t.Fatal("svg", err)
	}
	b.Reset()
	if err := WriteJSON(&b, r); err != nil || !strings.Contains(b.String(), `"planned_offered_cps": 10`) {
		t.Fatal(b.String())
	}
}

func TestLoadThresholdsRejectsUnknown(t *testing.T) {
	p := t.TempDir() + "/th.yaml"
	if err := writeFile(p, "loss_max_pct: 2\n"); err != nil {
		t.Fatal(err)
	}
	th, err := LoadThresholds(p)
	if err != nil || th.LossMaxPct != 2 || th.FollowRatio != 0.95 {
		t.Fatalf("%+v %v", th, err)
	}
	_ = writeFile(p, "loss_max: 2\n")
	if _, err := LoadThresholds(p); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func writeFile(p, s string) error { return os.WriteFile(p, []byte(s), 0o600) }

// The shipped thresholds file documents exactly the built-in defaults.
func TestShippedThresholdsEqualDefaults(t *testing.T) {
	th, err := LoadThresholds("../../config/capacity-thresholds.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if th != DefaultThresholds() {
		t.Fatalf("config/capacity-thresholds.yaml %+v != defaults %+v", th, DefaultThresholds())
	}
}

func TestBuildPointsSIPWindows(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	run := Run{Start: t0, End: t0.Add(10 * time.Minute)}
	s := kpi.NewSlot(kpi.Key{Start: t0, Len: 300})
	s2 := kpi.NewSlot(kpi.Key{Start: t0.Add(5 * time.Minute), Len: 300})
	sip := []SIPWindow{
		{Start: t0, Len: 60, Messages: 900, Retrans: 9, RTCPReports: 2, RTCPLossSum: 0.1, RTCPLossMax: 0.08},
		{Start: t0.Add(time.Minute), Len: 60, Messages: 100, Retrans: 1, RTCPReports: 2, RTCPLossSum: 0.3, RTCPLossMax: 0.25},
	}
	pts := BuildPoints(run, []*kpi.Slot{s, s2}, nil, sip)
	if p := pts[0]; p.RetransPct == nil || *p.RetransPct != 1 || p.RTCPLossPct == nil || *p.RTCPLossPct != 10 || *p.RTCPLossMaxPct != 25 || p.RTCPReports != 4 {
		t.Fatalf("slot 0: %+v", p)
	}
	if p := pts[1]; p.RetransPct != nil || p.RTCPLossPct != nil {
		t.Fatalf("slot without sip-kpi data must be nil, not 0: %+v", p)
	}
}
