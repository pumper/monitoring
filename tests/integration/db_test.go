package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/server/db"
	"github.com/pumper/monitoring/internal/testutil/testenv"
)

func TestMigrationsAndPartitions(t *testing.T) {
	testenv.RequireIntegration(t)
	pool, _, _ := testenv.StartPostgres(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil { // idempotent
		t.Fatal(err)
	}
	// Tampered migration is refused.
	if _, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum='x' WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err == nil || !strings.Contains(err.Error(), "modified") {
		t.Fatalf("expected checksum refusal, got %v", err)
	}
	ms, _ := db.Migrations()
	if _, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum=$1 WHERE version=1`, ms[0].Checksum); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -100), now.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, now, now); err != nil { // idempotent
		t.Fatal(err)
	}
	count := func(table string) int {
		var n int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM pg_inherits i JOIN pg_class p ON p.oid=i.inhparent WHERE p.relname=$1`, table).Scan(&n)
		return n
	}
	if count("raw_events") != 104 || count("legs") != 104 {
		t.Fatalf("partitions raw=%d legs=%d", count("raw_events"), count("legs"))
	}
	// Data in an old partition and a recent one.
	for _, d := range []time.Time{now.AddDate(0, 0, -5), now} {
		if _, err := pool.Exec(ctx, `INSERT INTO raw_events (event_id, occurred_at, received_at, node_id, event_type, envelope)
			VALUES ($1,$2,$2,'n','HEARTBEAT','{}')`, d.Format("20060102"), d); err != nil {
			t.Fatal(err)
		}
	}
	dropped, err := db.DropExpiredPartitions(ctx, pool, now, db.DefaultRetention())
	if err != nil {
		t.Fatal(err)
	}
	// raw: keep days whose end is within 72h: today, -1, -2, -3 (end = -2d) ... ; legs/calls: 90 days
	if count("raw_events") != 4+3 || count("legs") != 91+3 || count("calls") != 91+3 {
		t.Fatalf("after retention raw=%d legs=%d calls=%d dropped=%d", count("raw_events"), count("legs"), count("calls"), len(dropped))
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM raw_events`).Scan(&n)
	if n != 1 {
		t.Fatalf("rows left %d", n)
	}
	if err := db.DeleteExpiredRows(ctx, pool, now, db.DefaultRetention()); err != nil {
		t.Fatal(err)
	}
}
