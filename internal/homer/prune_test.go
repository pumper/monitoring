package homer

import (
	"testing"
	"time"
)

func TestExpired(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 30, 0, 0, time.UTC)
	var parts []Partition
	for h := -80; h <= 2; h++ {
		ts := now.Truncate(time.Hour).Add(time.Duration(h) * time.Hour)
		for _, tb := range []string{"hep_proto_1_call", "hep_proto_1_default"} {
			p, ok := ParsePartition(tb + "_" + ts.Format("20060102_1504"))
			if !ok {
				t.Fatal("parse")
			}
			parts = append(parts, p)
		}
	}
	ex := Expired(parts, now, 72*time.Hour)
	cut := now.Add(-72 * time.Hour) // 2026-12-07 12:30
	for _, p := range ex {
		if p.Start.Add(time.Hour).After(cut) {
			t.Fatalf("dropped %s that still holds data younger than 72h", p.Name)
		}
	}
	// now truncated = 12:00; partitions start at -80h..-73h (11:00 Dec 7, ends 12:00 <= cut 12:30) = 8 per table
	if len(ex) != 16 {
		t.Fatalf("expired %d", len(ex))
	}
	if _, ok := ParsePartition("hep_proto_1_call"); ok {
		t.Fatal("parent parsed as partition")
	}
	if _, ok := ParsePartition("legs_p20261210"); ok {
		t.Fatal("foreign table parsed")
	}
}
