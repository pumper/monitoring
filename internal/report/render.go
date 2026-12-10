package report

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"strings"
)

func f(p *float64, prec int) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf("%.*f", prec, *p)
}

// WriteText prints the human-readable report.
func WriteText(w io.Writer, r Result) {
	fmt.Fprintf(w, "Capacity report: run %d %q (%s .. %s)\n", r.RunID, r.RunLabel, r.Run.Start.UTC().Format("2006-01-02 15:04"), r.Run.End.UTC().Format("2006-01-02 15:04 MST"))
	fmt.Fprintf(w, "Points ordered by %s. Planned values are the owner's plan, not measurements.\n\n", r.OrderedBy)
	fmt.Fprintf(w, "%-3s %-16s %8s %8s %8s %8s %7s %6s %6s %6s %8s %8s %6s %6s %6s %6s %5s %5s\n",
		"#", "slot (UTC)", "plan_cps", "plan_erl", "cps_in", "cps_out", "erl_br", "blk%", "ASR%", "NER%", "dcP99ms", "srdP99ms", "5xx%", "408%", "loss%", "MOS05", "cpu%", "knee")
	for i, p := range r.Points {
		mark := ""
		if r.KneeIndex != nil && i == *r.KneeIndex {
			mark = "<--"
		}
		fmt.Fprintf(w, "%-3d %-16s %8s %8s %8s %8s %7s %6s %6s %6s %8s %8s %6s %6s %6s %6s %5s %5s\n", i, p.Start.UTC().Format("01-02 15:04"),
			f(p.PlannedCPS, 2), f(p.PlannedErlang, 1), f(p.CarriedCPSIn, 2), f(p.CarriedCPSOut, 2), f(p.Concurrent, 1), f(p.BlockingPct, 2),
			f(p.ASRp, 1), f(p.NERp, 1), f(p.DCreateP99ms, 0), f(p.SRDP99ms, 0), f(p.Rate5xxPct, 2), f(p.TimeoutPct, 2), f(p.LossPct, 2),
			f(p.MOSP05, 2), f(p.CPUPct, 0), mark)
	}
	fmt.Fprintln(w)
	if r.KneeIndex != nil {
		p := r.Points[*r.KneeIndex]
		fmt.Fprintf(w, "Capacity knee: point %d (slot %s, planned CPS %s, carried CPS in %s)\n", *r.KneeIndex, p.Start.UTC().Format("15:04"), f(p.PlannedCPS, 2), f(p.CarriedCPSIn, 2))
		for _, s := range r.KneeReasons {
			fmt.Fprintf(w, "  - %s\n", s)
		}
	} else {
		fmt.Fprintln(w, "Capacity knee: not reached in this run")
	}
	fmt.Fprintf(w, "Signaling capacity (max carried CPS out, no blocking/failure, P99 within limits, below the knee): %s\n", f(r.SignalingCapacityCPS, 2))
	fmt.Fprintf(w, "Media capacity (max concurrent relayed calls within loss and MOS limits): %s\n", f(r.MediaCapacityConcurrent, 1))
	fmt.Fprintf(w, "  note: %s\n", r.MediaNote)
	for _, n := range r.Notes {
		fmt.Fprintf(w, "Note: %s\n", n)
	}
}

// WriteJSON writes the full result.
func WriteJSON(w io.Writer, r Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// WriteCSV writes one row per point.
func WriteCSV(w io.Writer, r Result) error {
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"index", "slot_start", "planned_offered_cps", "planned_offered_erlang", "carried_cps_in", "carried_cps_out",
		"carried_cps_out_peak", "concurrent_bridged_erlang", "blocking_pct", "abr_pct", "asr_pct", "ner_pct", "d_create_p95_ms", "d_create_p99_ms",
		"srd_p95_ms", "srd_p99_ms", "rate_4xx_pct", "rate_5xx_pct", "timeout_408_pct", "rtp_loss_pct", "mos_p05", "host_cpu_pct",
		"host_mem_used_pct", "fs_sessions_max", "knee", "violations"})
	for i, p := range r.Points {
		knee := ""
		if r.KneeIndex != nil && i == *r.KneeIndex {
			knee = "knee"
		}
		_ = cw.Write([]string{fmt.Sprint(i), p.Start.UTC().Format("2006-01-02T15:04:05Z"), f(p.PlannedCPS, 3), f(p.PlannedErlang, 3),
			f(p.CarriedCPSIn, 3), f(p.CarriedCPSOut, 3), f(p.CarriedCPSOutPeak, 0), f(p.Concurrent, 3), f(p.BlockingPct, 3),
			f(p.ABRp, 3), f(p.ASRp, 3), f(p.NERp, 3), f(p.DCreateP95ms, 2), f(p.DCreateP99ms, 2), f(p.SRDP95ms, 2), f(p.SRDP99ms, 2),
			f(p.Rate4xxPct, 3), f(p.Rate5xxPct, 3), f(p.TimeoutPct, 3), f(p.LossPct, 3), f(p.MOSP05, 3), f(p.CPUPct, 1),
			f(p.MemUsedPct, 1), f(p.Sessions, 0), knee, strings.Join(p.Violations, "; ")})
	}
	cw.Flush()
	return cw.Error()
}

type series struct {
	name  string
	color string
	get   func(Point) *float64
}

// WriteSVG writes small-multiple line charts against the load axis.
func WriteSVG(w io.Writer, r Result) error {
	key, by := loadKey(r.Points)
	charts := []struct {
		title string
		s     []series
	}{
		{"CPS: planned offered vs carried", []series{{"planned offered", "#888", func(p Point) *float64 { return p.PlannedCPS }},
			{"carried in", "#1f77b4", func(p Point) *float64 { return p.CarriedCPSIn }}, {"carried out", "#2ca02c", func(p Point) *float64 { return p.CarriedCPSOut }}}},
		{"Blocking / 5xx / 408 %", []series{{"blocking", "#d62728", func(p Point) *float64 { return p.BlockingPct }},
			{"5xx", "#9467bd", func(p Point) *float64 { return p.Rate5xxPct }}, {"408", "#ff7f0e", func(p Point) *float64 { return p.TimeoutPct }}}},
		{"ABR / ASR / NER %", []series{{"ABR", "#1f77b4", func(p Point) *float64 { return p.ABRp }},
			{"ASR", "#2ca02c", func(p Point) *float64 { return p.ASRp }}, {"NER", "#8c564b", func(p Point) *float64 { return p.NERp }}}},
		{"P95 / P99 delays (ms)", []series{{"D_Create P95", "#aec7e8", func(p Point) *float64 { return p.DCreateP95ms }},
			{"D_Create P99", "#1f77b4", func(p Point) *float64 { return p.DCreateP99ms }}, {"SRD P95", "#ffbb78", func(p Point) *float64 { return p.SRDP95ms }},
			{"SRD P99", "#ff7f0e", func(p Point) *float64 { return p.SRDP99ms }}}},
		{"Media: RTP loss % and MOS P05", []series{{"loss %", "#d62728", func(p Point) *float64 { return p.LossPct }},
			{"MOS P05", "#2ca02c", func(p Point) *float64 { return p.MOSP05 }}}},
		{"Host CPU % / memory % / concurrent", []series{{"cpu %", "#9467bd", func(p Point) *float64 { return p.CPUPct }},
			{"mem %", "#8c564b", func(p Point) *float64 { return p.MemUsedPct }}, {"concurrent (Erlang)", "#17becf", func(p Point) *float64 { return p.Concurrent }}}},
	}
	const cw, ch, cols = 460, 240, 2
	rows := (len(charts) + cols - 1) / cols
	W, H := cols*cw+20, rows*ch+60
	fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" font-family="sans-serif" font-size="11">`+"\n", W, H)
	fmt.Fprintf(w, `<rect width="100%%" height="100%%" fill="#fff"/><text x="10" y="20" font-size="14">Capacity run %d %s (x axis: %s)</text>`+"\n",
		r.RunID, html.EscapeString(r.RunLabel), html.EscapeString(by))
	xs := make([]float64, len(r.Points))
	xmin, xmax := math.Inf(1), math.Inf(-1)
	for i, p := range r.Points {
		xs[i] = key(p)
		xmin, xmax = math.Min(xmin, xs[i]), math.Max(xmax, xs[i])
	}
	if !(xmax > xmin) {
		xmax = xmin + 1
	}
	for ci, c := range charts {
		ox, oy := 10+(ci%cols)*cw, 40+(ci/cols)*ch
		px, py, pw, ph := float64(ox+40), float64(oy+20), float64(cw-60), float64(ch-70)
		ymax := 0.0
		for _, s := range c.s {
			for _, p := range r.Points {
				if v := s.get(p); v != nil {
					ymax = math.Max(ymax, *v)
				}
			}
		}
		if ymax == 0 {
			ymax = 1
		}
		ymax *= 1.1
		fmt.Fprintf(w, `<text x="%d" y="%d" font-weight="bold">%s</text>`+"\n", ox+40, oy+12, html.EscapeString(c.title))
		fmt.Fprintf(w, `<rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" fill="none" stroke="#ccc"/>`+"\n", px, py, pw, ph)
		fmt.Fprintf(w, `<text x="%.0f" y="%.0f" text-anchor="end">%.3g</text><text x="%.0f" y="%.0f" text-anchor="end">0</text>`+"\n", px-3, py+8, ymax, px-3, py+ph)
		fmt.Fprintf(w, `<text x="%.0f" y="%.0f">%.3g</text><text x="%.0f" y="%.0f" text-anchor="end">%.3g</text>`+"\n", px, py+ph+12, xmin, px+pw, py+ph+12, xmax)
		X := func(x float64) float64 { return px + (x-xmin)/(xmax-xmin)*pw }
		Y := func(y float64) float64 { return py + ph - y/ymax*ph }
		if r.KneeIndex != nil {
			kx := X(xs[*r.KneeIndex])
			fmt.Fprintf(w, `<line x1="%.1f" y1="%.0f" x2="%.1f" y2="%.0f" stroke="#d62728" stroke-dasharray="4 3"/>`+"\n", kx, py, kx, py+ph)
		}
		for si, s := range c.s {
			var pts []string
			for i, p := range r.Points {
				if v := s.get(p); v != nil {
					pts = append(pts, fmt.Sprintf("%.1f,%.1f", X(xs[i]), Y(*v)))
				}
			}
			if len(pts) > 0 {
				fmt.Fprintf(w, `<polyline fill="none" stroke="%s" stroke-width="1.5" points="%s"/>`+"\n", s.color, strings.Join(pts, " "))
			}
			fmt.Fprintf(w, `<rect x="%.0f" y="%.0f" width="10" height="3" fill="%s"/><text x="%.0f" y="%.0f">%s</text>`+"\n",
				px+float64(si)*105, py+ph+22, s.color, px+float64(si)*105+13, py+ph+26, html.EscapeString(s.name))
		}
	}
	_, err := fmt.Fprintln(w, "</svg>")
	return err
}
