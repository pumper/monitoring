package agent

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// heplifyDropMetrics are counter names (Prometheus text format) whose sum is
// reported as capture drops. Names verified in docs/VERIFICATION.md (V7).
var heplifyDropMetrics = []string{"heplify_packets_dropped_total", "heplify_pcap_dropped_total", "heplify_dropped_total", "heplify_kernel_drops_total"}

// heplifyLoop scrapes heplify's local Prometheus endpoint (if configured) and
// carries the capture-drop counter inside agent_status. Best effort.
func (a *Agent) heplifyLoop(ctx context.Context) {
	cl := &http.Client{Timeout: 3 * time.Second}
	t := time.NewTicker(a.cfg.Host.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.Heplify.StatsURL, nil)
		resp, err := cl.Do(req)
		if err != nil {
			a.heplifyDropsOK.Store(false)
			continue
		}
		v, ok := SumCounters(io.LimitReader(resp.Body, 4<<20), heplifyDropMetrics)
		resp.Body.Close()
		a.heplifyDropsOK.Store(ok)
		a.heplifyDrops.Store(v)
	}
}

// SumCounters sums samples of the named metrics in Prometheus text format.
func SumCounters(r io.Reader, names []string) (int64, bool) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var sum float64
	found := false
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		name := line
		if i := strings.IndexAny(line, "{ "); i >= 0 {
			name = line[:i]
		}
		match := false
		for _, n := range names {
			if n == name {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		f := strings.Fields(line[strings.LastIndexByte(line, '}')+1:])
		if strings.IndexByte(line, '}') < 0 {
			f = strings.Fields(line)[1:]
		}
		if len(f) == 0 {
			continue
		}
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			sum += v
			found = true
		}
	}
	return int64(sum), found
}
