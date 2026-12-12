// Package report builds offline reports from the monitoring database. The
// capacity report turns a registered test run into a load curve and finds
// the capacity knee.
//
// Offered CPS, AHT and Erlang are the owner's PLANNED values from the
// test_runs row. They are labelled "planned" everywhere and are never
// presented as measured. Everything else comes from kpi_slots (traffic class
// test_run) and node_samples.
package report

import (
	"context"

	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/pumper/monitoring/internal/kpi"
	"gopkg.in/yaml.v3"
)

// Thresholds configure knee detection and the capacity limits.
type Thresholds struct {
	// Carried CPS below this fraction of planned offered CPS = not following.
	FollowRatio float64 `yaml:"follow_ratio" json:"follow_ratio"`
	// Internal blocking above this percent.
	BlockingMaxPct float64 `yaml:"blocking_max_pct" json:"blocking_max_pct"`
	// Failure (5xx + 408 + timeouts) share of outbound INVITEs above this percent...
	FailureMaxPct float64 `yaml:"failure_max_pct" json:"failure_max_pct"`
	// ...or rising by more than this many percentage points over the baseline.
	FailureRisePts float64 `yaml:"failure_rise_pts" json:"failure_rise_pts"`
	// P99 of D_Create or SRD above factor x baseline AND above the absolute floor.
	P99JumpFactor float64 `yaml:"p99_jump_factor" json:"p99_jump_factor"`
	P99FloorMs    float64 `yaml:"p99_floor_ms" json:"p99_floor_ms"`
	// Absolute P99 limits used for the signaling capacity figure.
	DCreateP99MaxMs float64 `yaml:"d_create_p99_max_ms" json:"d_create_p99_max_ms"`
	SRDP99MaxMs     float64 `yaml:"srd_p99_max_ms" json:"srd_p99_max_ms"`
	// Media limits.
	LossMaxPct float64 `yaml:"loss_max_pct" json:"loss_max_pct"`
	MOSMin     float64 `yaml:"mos_p05_min" json:"mos_p05_min"`
	// ASR drop (percentage points under baseline) that counts as a knee signal.
	ASRDropPts float64 `yaml:"asr_drop_pts" json:"asr_drop_pts"`
	// Points (ordered by load) used as the baseline.
	BaselinePoints int `yaml:"baseline_points" json:"baseline_points"`
	// Minimum seizures in a point for its ratios to count.
	MinSeizures float64 `yaml:"min_seizures" json:"min_seizures"`
}

// DefaultThresholds are starting values; tune them per installation.
func DefaultThresholds() Thresholds {
	return Thresholds{FollowRatio: 0.95, BlockingMaxPct: 1, FailureMaxPct: 2, FailureRisePts: 1,
		P99JumpFactor: 2, P99FloorMs: 50, DCreateP99MaxMs: 500, SRDP99MaxMs: 3000,
		LossMaxPct: 1, MOSMin: 3.8, ASRDropPts: 10, BaselinePoints: 1, MinSeizures: 20}
}

// LoadThresholds reads a YAML file over the defaults (unknown keys refused).
func LoadThresholds(path string) (Thresholds, error) {
	th := DefaultThresholds()
	if path == "" {
		return th, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return th, err
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&th); err != nil {
		return th, fmt.Errorf("%s: %w", path, err)
	}
	return th, nil
}

// Run is a registered test run.
type Run struct {
	ID            int64
	Label         string
	Start, End    time.Time
	PlannedCPS    json.RawMessage
	PlannedAHTs   *float64
	PlannedErlang *float64
}

type cpsStep struct {
	From time.Time `json:"from"`
	CPS  float64   `json:"cps"`
}

// PlannedCPSAt returns the owner's planned offered CPS at t (constant or a
// step profile [{"from": RFC3339, "cps": n}, ...]); nil when not planned.
func (r Run) PlannedCPSAt(t time.Time) *float64 {
	if len(r.PlannedCPS) == 0 || string(r.PlannedCPS) == "null" {
		return nil
	}
	var c float64
	if json.Unmarshal(r.PlannedCPS, &c) == nil {
		return &c
	}
	var steps []cpsStep
	if json.Unmarshal(r.PlannedCPS, &steps) != nil || len(steps) == 0 {
		return nil
	}
	sort.Slice(steps, func(i, j int) bool { return steps[i].From.Before(steps[j].From) })
	var cur *float64
	for _, s := range steps {
		if !s.From.After(t) {
			v := s.CPS
			cur = &v
		}
	}
	return cur
}

// Point is one slot of the run.
type Point struct {
	Start time.Time `json:"start"`
	Len   int       `json:"slot_seconds"`
	// Planned (owner supplied, NOT measured).
	PlannedCPS    *float64 `json:"planned_offered_cps"`
	PlannedErlang *float64 `json:"planned_offered_erlang"`
	// Measured.
	CarriedCPSIn         *float64 `json:"carried_cps_in"`
	CarriedCPSOut        *float64 `json:"carried_cps_out"`
	CarriedCPSOutPeak    *float64 `json:"carried_cps_out_peak"`
	Concurrent           *float64 `json:"concurrent_bridged_erlang"`
	ErlangIn             *float64 `json:"erlang_in"`
	Seizures             float64  `json:"seizures"`
	BlockingPct          *float64 `json:"blocking_pct"`
	ABRp                 *float64 `json:"abr_pct"`
	ASRp                 *float64 `json:"asr_pct"`
	NERp                 *float64 `json:"ner_pct"`
	DCreateP95ms         *float64 `json:"d_create_p95_ms"`
	DCreateP99ms         *float64 `json:"d_create_p99_ms"`
	SRDP95ms             *float64 `json:"srd_p95_ms"`
	SRDP99ms             *float64 `json:"srd_p99_ms"`
	Rate4xxPct           *float64 `json:"rate_4xx_pct"`
	Rate5xxPct           *float64 `json:"rate_5xx_pct"`
	TimeoutPct           *float64 `json:"timeout_408_pct"`
	FailurePct           *float64 `json:"failure_pct"`
	RetransPct           *float64 `json:"retransmission_pct"` // retransmitted SIP messages / all SIP messages (sip_kpi_windows); nil = sip-kpi wrote nothing
	RTCPLossPct          *float64 `json:"rtcp_loss_pct"`      // mean RTCP fraction_lost over SR/RR report blocks; nil = no RTCP seen
	RTCPLossMaxPct       *float64 `json:"rtcp_loss_max_pct"`
	RTCPReports          float64  `json:"rtcp_reports"`
	LossPct              *float64 `json:"rtp_loss_pct"`
	MOSP05               *float64 `json:"mos_p05"`
	JitterMs             *float64 `json:"jitter_ms"` // worst-direction RMS jitter P95 (FreeSWITCH interarrival variance rooted)
	CPUPct               *float64 `json:"host_cpu_pct"`
	MemUsedPct           *float64 `json:"host_mem_used_pct"`
	Sessions             *float64 `json:"fs_sessions_max"`
	Violations           []string `json:"violations,omitempty"`
	SignalingOK, MediaOK bool     `json:"-"`
}

// HostSample is one host_metrics or HEARTBEAT sample.
type HostSample struct {
	At          time.Time
	CPUPct      *float64
	MemUsedPct  *float64
	SessionsMax *float64
}

// SIPWindow is one sip_kpi_windows row.
type SIPWindow struct {
	Start       time.Time
	Len         int
	Messages    int64
	Retrans     int64
	RTCPReports int64
	RTCPLossSum float64
	RTCPLossMax float64
}

// BuildPoints derives one point per slot. slots must be totals rows of the
// run's traffic (test_run). sip may be nil.
func BuildPoints(run Run, slots []*kpi.Slot, host []HostSample, sip []SIPWindow) []Point {
	sort.Slice(slots, func(i, j int) bool { return slots[i].Key.Start.Before(slots[j].Key.Start) })
	var pts []Point
	for _, s := range slots {
		d := s.Derive()
		mid := s.Key.Start.Add(time.Duration(s.Key.Len) * time.Second / 2)
		p := Point{Start: s.Key.Start, Len: s.Key.Len, PlannedCPS: run.PlannedCPSAt(mid)}
		if p.PlannedCPS != nil && run.PlannedAHTs != nil {
			v := *p.PlannedCPS * *run.PlannedAHTs
			p.PlannedErlang = &v
		} else if run.PlannedErlang != nil {
			p.PlannedErlang = run.PlannedErlang
		}
		p.CarriedCPSIn, p.CarriedCPSOut, p.CarriedCPSOutPeak = d.CPSInAvg, d.CPSOutAvg, d.CPSOutPeak
		p.Concurrent, p.ErlangIn = d.ErlangBridged, d.ErlangIn
		p.Seizures = s.C["seizures"]
		p.BlockingPct, p.ABRp, p.ASRp, p.NERp = d.BlockingPct, d.ABR, d.ASR, d.NER
		p.DCreateP95ms, p.DCreateP99ms = d.P95["d_create_ms"], d.P99["d_create_ms"]
		p.SRDP95ms, p.SRDP99ms = d.P95["srd_ms"], d.P99["srd_ms"]
		inv := s.C["invites"]
		if inv > 0 {
			var c4, c5, c408 float64
			for code, n := range s.M["sip_code"] {
				var k int
				if _, err := fmt.Sscan(code, &k); err != nil {
					continue
				}
				switch {
				case k == 408:
					c408 += float64(n)
					c4 += float64(n)
				case k >= 400 && k < 500:
					c4 += float64(n)
				case k >= 500 && k < 600:
					c5 += float64(n)
				}
			}
			p.Rate4xxPct, p.Rate5xxPct, p.TimeoutPct = pct(c4, inv), pct(c5, inv), pct(c408, inv)
			p.FailurePct = pct(s.C["invites_isa"], inv) // 408, 500, 503, 504 (RFC 6076 ISA)
		}
		switch {
		case d.RTPLossAPct != nil && d.RTPLossBPct != nil:
			p.LossPct = ptr(math.Max(*d.RTPLossAPct, *d.RTPLossBPct))
		case d.RTPLossAPct != nil:
			p.LossPct = d.RTPLossAPct
		default:
			p.LossPct = d.RTPLossBPct
		}
		p.MOSP05 = d.MOSP05
		p.JitterMs = d.P95["jitter_ms"]
		end := s.Key.Start.Add(time.Duration(s.Key.Len) * time.Second)
		var msgs, retr, rep int64
		var lossSum, lossMax float64
		for _, w := range sip {
			if w.Start.Before(s.Key.Start) || !w.Start.Before(end) {
				continue
			}
			msgs += w.Messages
			retr += w.Retrans
			rep += w.RTCPReports
			lossSum += w.RTCPLossSum
			lossMax = math.Max(lossMax, w.RTCPLossMax)
		}
		if msgs > 0 {
			p.RetransPct = pct(float64(retr), float64(msgs))
		}
		if rep > 0 {
			p.RTCPReports = float64(rep)
			p.RTCPLossPct = ptr(100 * lossSum / float64(rep))
			p.RTCPLossMaxPct = ptr(100 * lossMax)
		}
		var cpuSum, memSum float64
		var cpuN, memN int
		for _, h := range host {
			if h.At.Before(s.Key.Start) || !h.At.Before(end) {
				continue
			}
			if h.CPUPct != nil {
				cpuSum += *h.CPUPct
				cpuN++
			}
			if h.MemUsedPct != nil {
				memSum += *h.MemUsedPct
				memN++
			}
			if h.SessionsMax != nil && (p.Sessions == nil || *h.SessionsMax > *p.Sessions) {
				p.Sessions = ptr(*h.SessionsMax)
			}
		}
		if cpuN > 0 {
			p.CPUPct = ptr(cpuSum / float64(cpuN))
		}
		if memN > 0 {
			p.MemUsedPct = ptr(memSum / float64(memN))
		}
		pts = append(pts, p)
	}
	return pts
}

// Result of the analysis.
type Result struct {
	Run        Run        `json:"-"`
	RunID      int64      `json:"run_id"`
	RunLabel   string     `json:"run_label"`
	OrderedBy  string     `json:"ordered_by"`
	Thresholds Thresholds `json:"thresholds"`
	Points     []Point    `json:"points"`
	// Knee: first point (by load) that violates a threshold; nil = none found.
	KneeIndex   *int     `json:"knee_index"`
	KneeReasons []string `json:"knee_reasons,omitempty"`
	// Signaling capacity: max carried CPS out below the first signaling
	// violation (blocking, failures, not following, P99 jump or absolute limit).
	SignalingCapacityCPS *float64 `json:"signaling_capacity_cps"`
	// Media capacity: max concurrent bridged calls below the first media violation.
	MediaCapacityConcurrent *float64 `json:"media_capacity_concurrent"`
	MediaNote               string   `json:"media_note"`
	Notes                   []string `json:"notes"`
}

// loadKey orders points by planned offered CPS when every point has one,
// otherwise by carried inbound CPS.
func loadKey(pts []Point) (func(Point) float64, string) {
	planned := len(pts) > 0
	for _, p := range pts {
		if p.PlannedCPS == nil {
			planned = false
		}
	}
	if planned {
		return func(p Point) float64 { return *p.PlannedCPS }, "planned offered CPS"
	}
	return func(p Point) float64 { return val(p.CarriedCPSIn) }, "carried CPS in (no complete planned profile)"
}

// Analyze orders points by load, evaluates thresholds and finds the knee.
func Analyze(run Run, pts []Point, th Thresholds) Result {
	key, by := loadKey(pts)
	sort.SliceStable(pts, func(i, j int) bool { return key(pts[i]) < key(pts[j]) })
	r := Result{Run: run, RunID: run.ID, RunLabel: run.Label, OrderedBy: by, Thresholds: th, Points: pts,
		MediaNote: "jitter_ms is the P95 of the worst leg's RMS jitter per slot (root of FreeSWITCH interarrival variance, ms^2); media limits use RTP loss and E-model MOS P05"}
	if len(pts) == 0 {
		r.Notes = append(r.Notes, "no test_run slots in the run window (was the traffic tagged and the run registered?)")
		return r
	}
	nb := th.BaselinePoints
	if nb < 1 {
		nb = 1
	}
	if nb > len(pts) {
		nb = len(pts)
	}
	var baseD, baseS, baseF, baseASR []float64
	for _, p := range pts[:nb] {
		appendIf(&baseD, p.DCreateP99ms)
		appendIf(&baseS, p.SRDP99ms)
		appendIf(&baseF, p.FailurePct)
		if p.Seizures >= th.MinSeizures {
			appendIf(&baseASR, p.ASRp)
		}
	}
	bD, bS, bF, bASR := mean(baseD), mean(baseS), mean(baseF), mean(baseASR)
	for i := range pts {
		p := &pts[i]
		var v []string
		enough := p.Seizures >= th.MinSeizures
		if p.PlannedCPS != nil && *p.PlannedCPS > 0 && p.CarriedCPSIn != nil && *p.CarriedCPSIn < th.FollowRatio**p.PlannedCPS {
			v = append(v, fmt.Sprintf("carried CPS in %.2f < %.0f%% of planned %.2f", *p.CarriedCPSIn, th.FollowRatio*100, *p.PlannedCPS))
		}
		if p.BlockingPct != nil && *p.BlockingPct > th.BlockingMaxPct {
			v = append(v, fmt.Sprintf("internal blocking %.2f%% > %.2f%%", *p.BlockingPct, th.BlockingMaxPct))
		}
		if enough && p.FailurePct != nil {
			if *p.FailurePct > th.FailureMaxPct {
				v = append(v, fmt.Sprintf("5xx/timeout share %.2f%% > %.2f%%", *p.FailurePct, th.FailureMaxPct))
			} else if bF != nil && i >= nb && *p.FailurePct-*bF > th.FailureRisePts {
				v = append(v, fmt.Sprintf("5xx/timeout share rose %.2f pts over baseline", *p.FailurePct-*bF))
			}
		}
		jump := func(name string, cur, base *float64) {
			if cur != nil && base != nil && i >= nb && *cur > th.P99FloorMs && *cur > th.P99JumpFactor**base {
				v = append(v, fmt.Sprintf("%s P99 %.0f ms > %.1fx baseline %.0f ms", name, *cur, th.P99JumpFactor, *base))
			}
		}
		jump("D_Create", p.DCreateP99ms, bD)
		jump("SRD", p.SRDP99ms, bS)
		if enough && bASR != nil && p.ASRp != nil && i >= nb && *bASR-*p.ASRp > th.ASRDropPts {
			v = append(v, fmt.Sprintf("ASR %.1f%% dropped %.1f pts under baseline", *p.ASRp, *bASR-*p.ASRp))
		}
		mediaBad := false
		if p.LossPct != nil && *p.LossPct > th.LossMaxPct {
			v = append(v, fmt.Sprintf("RTP loss %.2f%% > %.2f%%", *p.LossPct, th.LossMaxPct))
			mediaBad = true
		}
		if p.MOSP05 != nil && *p.MOSP05 < th.MOSMin {
			v = append(v, fmt.Sprintf("MOS P05 %.2f < %.2f", *p.MOSP05, th.MOSMin))
			mediaBad = true
		}
		p.Violations = v
		p.SignalingOK = onlyMedia(v)
		if p.DCreateP99ms != nil && *p.DCreateP99ms > th.DCreateP99MaxMs || p.SRDP99ms != nil && *p.SRDP99ms > th.SRDP99MaxMs {
			p.SignalingOK = false
		}
		p.MediaOK = !mediaBad && p.LossPct != nil
		if len(v) > 0 && r.KneeIndex == nil {
			idx := i
			r.KneeIndex = &idx
			r.KneeReasons = v
		}
	}
	// Each capacity is taken below its own first violation only: a lucky
	// point after the system already degraded is not capacity. Signaling and
	// media limits are independent (a media-only problem does not cut
	// signaling capacity and vice versa).
	slimit := len(pts)
	for i, p := range pts {
		if !p.SignalingOK {
			slimit = i
			break
		}
	}
	for _, p := range pts[:slimit] {
		if p.CarriedCPSOut != nil && (r.SignalingCapacityCPS == nil || *p.CarriedCPSOut > *r.SignalingCapacityCPS) {
			r.SignalingCapacityCPS = ptr(*p.CarriedCPSOut)
		}
	}
	mlimit := len(pts)
	for i, p := range pts {
		if !p.MediaOK && p.LossPct != nil {
			mlimit = i
			break
		}
	}
	for _, p := range pts[:mlimit] {
		if p.MediaOK && p.Concurrent != nil && (r.MediaCapacityConcurrent == nil || *p.Concurrent > *r.MediaCapacityConcurrent) {
			r.MediaCapacityConcurrent = ptr(*p.Concurrent)
		}
	}
	if r.KneeIndex == nil {
		r.Notes = append(r.Notes, "no knee inside the run: capacity is at least the highest load tested")
	}
	if r.KneeIndex != nil && *r.KneeIndex == 0 {
		r.Notes = append(r.Notes, "the first point already violates a threshold: lower the starting load or check thresholds")
	}
	r.Notes = append(r.Notes, "planned values are the owner's plan, not measurements; retransmission and RTCP figures come from sip-kpi windows (sip_kpi_windows) and are empty when sip-kpi wrote nothing in a slot")
	return r
}

// onlyMedia reports whether every violation is a media one (true when none).
func onlyMedia(v []string) bool {
	for _, s := range v {
		if !strings.HasPrefix(s, "RTP loss") && !strings.HasPrefix(s, "MOS P05") {
			return false
		}
	}
	return true
}

func pct(n, d float64) *float64 {
	if d <= 0 {
		return nil
	}
	return ptr(100 * n / d)
}

func ptr(v float64) *float64 { return &v }

func val(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func appendIf(s *[]float64, v *float64) {
	if v != nil {
		*s = append(*s, *v)
	}
}

func mean(s []float64) *float64 {
	if len(s) == 0 {
		return nil
	}
	var t float64
	for _, v := range s {
		t += v
	}
	return ptr(t / float64(len(s)))
}

// Capacity loads a run and analyzes it.
func Capacity(ctx context.Context, pool *pgxpool.Pool, runID int64, slotLen int, node string, th Thresholds) (Result, error) {
	run, err := LoadRun(ctx, pool, runID)
	if err != nil {
		return Result{}, err
	}
	slots, err := LoadSlots(ctx, pool, run, slotLen, node)
	if err != nil {
		return Result{}, err
	}
	host, err := LoadHost(ctx, pool, run, node)
	if err != nil {
		return Result{}, err
	}
	sip, err := LoadSIPWindows(ctx, pool, run, node)
	if err != nil {
		return Result{}, err
	}
	return Analyze(run, BuildPoints(run, slots, host, sip), th), nil
}
