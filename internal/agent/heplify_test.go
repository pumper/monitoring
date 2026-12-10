package agent

import (
	"strings"
	"testing"
)

func TestSumCounters(t *testing.T) {
	txt := `# HELP heplify_hep_dropped_count x
heplify_hep_dropped_count 7
heplify_packet_count{type="sip"} 100
heplify_hep_dropped_count{addr="a"} 3
`
	v, ok := SumCounters(strings.NewReader(txt), []string{"heplify_hep_dropped_count"})
	if !ok || v != 10 {
		t.Fatalf("%d %v", v, ok)
	}
	if _, ok := SumCounters(strings.NewReader(txt), []string{"nope"}); ok {
		t.Fatal("found missing metric")
	}
}
