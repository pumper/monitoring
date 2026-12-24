package integration

import (
	"context"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/sipkpi"
	"github.com/pumper/monitoring/internal/testutil/pipeline"
)

// sip-kpi's per-leg round-trip samples upsert and accumulate in rtcp_rtt.
func TestWriteRTTUpsert(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	start := time.Now().UTC().Truncate(time.Minute)
	for _, a := range []*sipkpi.RTTAgg{{N: 2, SumMs: 30, MaxMs: 20}, {N: 1, SumMs: 50, MaxMs: 50}} {
		if err := sipkpi.WriteRTT(context.Background(), e.Pool, "pbx-1", start, map[string]*sipkpi.RTTAgg{"cid@h": a}); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.Count(`SELECT count(*) FROM rtcp_rtt WHERE samples=3 AND sum_ms=80 AND max_ms=50`); n != 1 {
		t.Fatalf("accumulated rows %d", n)
	}
}
