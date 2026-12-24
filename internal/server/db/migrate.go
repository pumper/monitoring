// Package db owns the monitoring PostgreSQL schema: an append-only,
// checksummed migration runner, partition management and retention jobs.
package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migration is one embedded SQL file.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

var fileRe = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// Migrations returns the embedded migrations in order. It fails on gaps or
// duplicate versions.
func Migrations() ([]Migration, error) {
	ents, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range ents {
		m := fileRe.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration file %q does not match NNNN_name.sql", e.Name())
		}
		b, _ := migrationFS.ReadFile("migrations/" + e.Name())
		v, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("migration file %q: %w", e.Name(), err)
		}
		out = append(out, Migration{Version: v, Name: m[2], SQL: string(b), Checksum: checksum(string(b))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		if m.Version != i+1 {
			return nil, fmt.Errorf("migration versions must be 1..n without gaps; got %d at position %d", m.Version, i+1)
		}
	}
	return out, nil
}

// checksum ignores whitespace differences.
func checksum(s string) string {
	h := sha256.Sum256([]byte(strings.Join(strings.Fields(s), " ")))
	return hex.EncodeToString(h[:])
}

// Migrate applies pending migrations, each in its own transaction, under an
// advisory lock. It refuses to run if an applied migration changed.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	ms, err := Migrations()
	if err != nil {
		return err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(727001)`); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(727001)`) }()
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version integer PRIMARY KEY, name text NOT NULL, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	applied := map[int]string{}
	rows, err := conn.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var v int
		var c string
		if err := rows.Scan(&v, &c); err != nil {
			rows.Close()
			return err
		}
		applied[v] = c
	}
	rows.Close()
	for _, m := range ms {
		if c, ok := applied[m.Version]; ok {
			if c != m.Checksum {
				return fmt.Errorf("migration %04d_%s was modified after being applied (checksum mismatch); add a new migration instead", m.Version, m.Name)
			}
			continue
		}
		err := pgx.BeginFunc(ctx, conn.Conn(), func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				return fmt.Errorf("migration %04d_%s: %w", m.Version, m.Name, err)
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1,$2,$3)`, m.Version, m.Name, m.Checksum)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Partitioned tables and their partition granularity (always daily, UTC).
var PartitionedTables = []string{"raw_events", "legs", "calls"}

// PartitionName returns the partition name for a table and UTC day.
func PartitionName(table string, day time.Time) string {
	return fmt.Sprintf("%s_p%s", table, day.UTC().Format("20060102"))
}

// EnsurePartitions creates daily partitions from `from` to `to` (inclusive
// days) for all partitioned tables. Idempotent.
func EnsurePartitions(ctx context.Context, pool *pgxpool.Pool, from, to time.Time) error {
	d := from.UTC().Truncate(24 * time.Hour)
	end := to.UTC().Truncate(24 * time.Hour)
	for ; !d.After(end); d = d.Add(24 * time.Hour) {
		for _, t := range PartitionedTables {
			sql := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
				pgx.Identifier{PartitionName(t, d)}.Sanitize(), t, d.Format(time.RFC3339), d.Add(24*time.Hour).Format(time.RFC3339))
			if _, err := pool.Exec(ctx, sql); err != nil {
				return fmt.Errorf("create partition %s: %w", PartitionName(t, d), err)
			}
		}
	}
	return nil
}

// Retention per table.
type Retention struct {
	RawEvents  time.Duration // default 72h
	Legs       time.Duration // default 90 days (legs and calls)
	Slots5m    time.Duration // default 13 months (5m and 15m)
	SlotsHour  time.Duration // default 25 months
	SlotsDay   time.Duration // default 5 years
	SipSources time.Duration // default 7 days
	Samples    time.Duration // default 30 days (node_samples, agent_status)
}

// DefaultRetention returns the documented defaults.
func DefaultRetention() Retention {
	return Retention{RawEvents: 72 * time.Hour, Legs: 90 * 24 * time.Hour, Slots5m: 396 * 24 * time.Hour,
		SlotsHour: 762 * 24 * time.Hour, SlotsDay: 5 * 366 * 24 * time.Hour, SipSources: 7 * 24 * time.Hour, Samples: 30 * 24 * time.Hour}
}

var partRe = regexp.MustCompile(`^([a-z_]+)_p(\d{8})$`)

// DropExpiredPartitions drops whole daily partitions whose upper bound is
// older than the retention. A partition is kept while any part of it is
// within retention. Returns dropped partition names.
func DropExpiredPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time, r Retention) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_class p ON p.oid = i.inhparent WHERE p.relname = ANY($1)`, PartitionedTables)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	var dropped []string
	for _, n := range names {
		m := partRe.FindStringSubmatch(n)
		if m == nil {
			continue
		}
		day, err := time.Parse("20060102", m[2])
		if err != nil {
			continue
		}
		keep := r.Legs
		if m[1] == "raw_events" {
			keep = r.RawEvents
		}
		if day.Add(24 * time.Hour).Before(now.Add(-keep)) {
			if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{n}.Sanitize()); err != nil {
				return dropped, err
			}
			dropped = append(dropped, n)
		}
	}
	return dropped, nil
}

// DeleteExpiredRows applies retention to non-partitioned tables.
func DeleteExpiredRows(ctx context.Context, pool *pgxpool.Pool, now time.Time, r Retention) error {
	stmts := []struct {
		sql string
		arg time.Time
	}{
		{`DELETE FROM kpi_slots WHERE slot_len IN (300, 900) AND slot_start < $1`, now.Add(-r.Slots5m)},
		{`DELETE FROM kpi_slots WHERE slot_len = 3600 AND slot_start < $1`, now.Add(-r.SlotsHour)},
		{`DELETE FROM kpi_slots WHERE slot_len = 86400 AND slot_start < $1`, now.Add(-r.SlotsDay)},
		{`DELETE FROM sip_sources WHERE window_start < $1`, now.Add(-r.SipSources)},
		{`DELETE FROM sip_kpi_windows WHERE window_start < $1`, now.Add(-r.Samples)},
		{`DELETE FROM rtcp_rtt WHERE window_start < $1`, now.Add(-r.Legs)},
		{`DELETE FROM node_samples WHERE at < $1`, now.Add(-r.Samples)},
		{`DELETE FROM agent_status WHERE reported_at < $1`, now.Add(-r.Samples)},
		{`DELETE FROM gateway_state_changes WHERE at < $1`, now.Add(-r.Legs)},
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s.sql, s.arg); err != nil {
			return err
		}
	}
	return nil
}
