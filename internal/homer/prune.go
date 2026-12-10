// Package homer contains the HOMER retention job. heplify-server rotates
// whole days only (DBDropDays, daily at 03:45); this job enforces an exact
// hour-granular retention (default 72 h) by dropping hourly partitions of the
// HOMER data tables (DBPartSip=1h) whose upper bound is older than the
// retention. It touches only partitions named hep_proto_<n>_<table>_YYYYMMDD_HHMM
// of the HOMER database (homer_data); never the monitoring database.
package homer

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var partRe = regexp.MustCompile(`^(hep_proto_\d+_[a-z]+)_(\d{8})_(\d{4})$`)

// Partition is one HOMER partition.
type Partition struct {
	Name   string
	Parent string
	Start  time.Time
}

// ParsePartition parses a partition name (UTC timestamps in the name).
func ParsePartition(name string) (Partition, bool) {
	m := partRe.FindStringSubmatch(name)
	if m == nil {
		return Partition{}, false
	}
	t, err := time.Parse("20060102 1504", m[2]+" "+m[3])
	if err != nil {
		return Partition{}, false
	}
	return Partition{Name: name, Parent: m[1], Start: t.UTC()}, true
}

// Expired returns the partitions to drop: a partition is dropped when the
// start of the NEXT partition of the same parent (its upper bound) is older
// than now-retention. The newest partition of a parent is never dropped.
func Expired(parts []Partition, now time.Time, retention time.Duration) []Partition {
	byParent := map[string][]Partition{}
	for _, p := range parts {
		byParent[p.Parent] = append(byParent[p.Parent], p)
	}
	cut := now.Add(-retention)
	var out []Partition
	for _, ps := range byParent {
		sortParts(ps)
		for i := 0; i+1 < len(ps); i++ {
			if !ps[i+1].Start.After(cut) {
				out = append(out, ps[i])
			}
		}
	}
	return out
}

func sortParts(ps []Partition) {
	for i := 1; i < len(ps); i++ {
		for j := i; j > 0 && ps[j].Start.Before(ps[j-1].Start); j-- {
			ps[j], ps[j-1] = ps[j-1], ps[j]
		}
	}
}

// Prune lists and drops expired partitions. Returns dropped names.
func Prune(ctx context.Context, pool *pgxpool.Pool, now time.Time, retention time.Duration, dryRun bool) ([]string, error) {
	if retention < time.Hour {
		return nil, fmt.Errorf("retention %v too small", retention)
	}
	rows, err := pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid
		JOIN pg_class p ON p.oid=i.inhparent WHERE p.relname LIKE 'hep_proto_%'`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var parts []Partition
	for _, n := range names {
		if p, ok := ParsePartition(n); ok {
			parts = append(parts, p)
		}
	}
	var dropped []string
	for _, p := range Expired(parts, now, retention) {
		if !dryRun {
			if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{p.Name}.Sanitize()); err != nil {
				return dropped, err
			}
		}
		dropped = append(dropped, p.Name)
	}
	return dropped, nil
}
