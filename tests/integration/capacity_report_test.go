package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/report"
	"github.com/pumper/monitoring/internal/testutil/pipeline"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

// TestCapacityReport replays a stepped test run (planned 1, 2, 3, 4 CPS in
// 5-minute steps) through the real agent -> ingestion -> JetStream ->
// processor -> PostgreSQL path. The last step is degraded on purpose: only 3
// CPS are actually offered (carried no longer follows the plan), 25% of calls
// fail with 503, D_Create jumps to 400 ms and RTP loss is 4%. The report
// command must put the knee on that step, give signaling capacity = 3 CPS and
// keep planned values labelled as planned.
func TestCapacityReport(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-48*time.Hour + 10*time.Hour)
	step := 5 * time.Minute
	profile := `[{"from":"` + base.Format(time.RFC3339) + `","cps":1},{"from":"` + base.Add(step).Format(time.RFC3339) + `","cps":2},` +
		`{"from":"` + base.Add(2*step).Format(time.RFC3339) + `","cps":3},{"from":"` + base.Add(3*step).Format(time.RFC3339) + `","cps":4}]`
	var runID int64
	if err := e.Pool.QueryRow(context.Background(), `INSERT INTO test_runs (label, start_at, end_at, planned_cps, planned_aht_s)
		VALUES ('step 1-4 cps', $1, $2, $3, 33) RETURNING id`, base, base.Add(4*step), profile).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	g := synth.NewGen(11)
	total := 0
	for s := 0; s < 4; s++ {
		offered := s + 1
		degraded := s == 3
		if degraded {
			offered = 3
		}
		for sec := 0; sec < int(step/time.Second); sec++ {
			for k := 0; k < offered; k++ {
				c := &synth.Call{Start: base.Add(time.Duration(s)*step + time.Duration(sec)*time.Second + time.Duration(k)*time.Second/time.Duration(offered)),
					DCreate: 20 * time.Millisecond, SRD: 800 * time.Millisecond, RingTime: 3 * time.Second, Hold: 30 * time.Second,
					Outcome: synth.Answered, InGateway: "gwIn", OutGateway: "gwOut", Destination: "100", Test: true,
					RTPInPackets: 1500, RTPOutPackets: 1500, RTPLossRate: 0.002}
				if degraded {
					c.DCreate = 400 * time.Millisecond
					c.RTPLossRate = 0.04
					if total%4 == 0 {
						c.Outcome = synth.Unavailable
					}
				}
				for _, ev := range g.Events(c) {
					e.ESL.Broadcast(ev.Headers)
				}
				total++
			}
			if sec%15 == 0 {
				at := base.Add(time.Duration(s)*step + time.Duration(sec)*time.Second)
				e.ESL.Broadcast(g.Heartbeat(at, offered*33))
			}
		}
	}
	e.WaitFor(5*time.Minute, "calls", func() bool { return e.Count(`SELECT count(*) FROM calls`) == int64(total) })
	e.WaitFor(2*time.Minute, "slots", func() bool {
		return e.Count(`SELECT COALESCE(sum((counters->>'calls')::numeric),0)::bigint FROM kpi_slots WHERE slot_len=300 AND traffic_class='test_run'
			AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*'`) == int64(total)
	})

	r, err := report.Capacity(context.Background(), e.Pool, runID, 300, "", report.DefaultThresholds())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Points) != 4 {
		t.Fatalf("points %d", len(r.Points))
	}
	for i, p := range r.Points {
		t.Logf("point %d planned %.0f carried in %.3f out %.3f ASR %.1f dcP99 %.1f loss %.2f MOS05 %.2f sessions %v",
			i, *p.PlannedCPS, *p.CarriedCPSIn, *p.CarriedCPSOut, *p.ASRp, *p.DCreateP99ms, *p.LossPct, *p.MOSP05, p.Sessions)
	}
	if r.KneeIndex == nil || *r.KneeIndex != 3 {
		t.Fatalf("knee %v reasons %v", r.KneeIndex, r.KneeReasons)
	}
	reasons := strings.Join(r.KneeReasons, "|")
	for _, w := range []string{"carried CPS in", "5xx/timeout share", "D_Create P99", "RTP loss"} {
		if !strings.Contains(reasons, w) {
			t.Errorf("knee reasons %q missing %q", reasons, w)
		}
	}
	// Carried CPS is measured: the 5-minute averages are exactly the offered rates.
	for i, want := range []float64{1, 2, 3, 3} {
		if got := *r.Points[i].CarriedCPSIn; got != want {
			t.Errorf("point %d carried CPS in %.4f want %.0f", i, got, want)
		}
	}
	if r.SignalingCapacityCPS == nil || *r.SignalingCapacityCPS != 3 {
		t.Fatalf("signaling capacity %v", r.SignalingCapacityCPS)
	}
	if r.MediaCapacityConcurrent == nil {
		t.Fatal("media capacity nil")
	}
	t.Logf("signaling capacity %.2f CPS, media capacity %.1f concurrent", *r.SignalingCapacityCPS, *r.MediaCapacityConcurrent)

	// The real command against the same database.
	bin := filepath.Join(t.TempDir(), "monitoring-report")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/monitoring-report").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	cmd := exec.Command(bin, "capacity", "--run", strconv.FormatInt(runID, 10))
	cmd.Env = append(os.Environ(), "MONITORING_DSN="+e.DSN)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("report: %v\n%s", err, out)
	}
	txt := string(out)
	t.Logf("report output:\n%s", txt)
	for _, w := range []string{"Capacity knee: point 3", "Signaling capacity", ": 3.00", "planned offered CPS", "not measurements"} {
		if !strings.Contains(txt, w) {
			t.Errorf("report output missing %q", w)
		}
	}
	for _, f := range []string{"csv", "json", "svg"} {
		c := exec.Command(bin, "capacity", "--run", strconv.FormatInt(runID, 10), "--format", f, "--out", filepath.Join(t.TempDir(), "r."+f))
		c.Env = cmd.Env
		if o, err := c.CombinedOutput(); err != nil {
			t.Errorf("format %s: %v %s", f, err, o)
		}
	}
}
