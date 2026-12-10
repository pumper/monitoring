// Command monitoring-report produces offline reports from the monitoring
// database. Subcommand: capacity --run <id>.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pumper/monitoring/internal/report"
	"github.com/pumper/monitoring/internal/server/common"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage: monitoring-report capacity --run <id> [--format text|json|csv|svg] [--out file]
                                     [--slot 300] [--node <node_id>] [--thresholds file.yaml]
database: MONITORING_DSN or MONITORING_DSN_FILE (read-only role recommended)`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 || os.Args[1] != "capacity" {
		usage()
	}
	fs := flag.NewFlagSet("capacity", flag.ExitOnError)
	run := fs.Int64("run", 0, "test run id")
	format := fs.String("format", "text", "text, json, csv or svg")
	out := fs.String("out", "", "output file (default stdout)")
	slot := fs.Int("slot", 300, "slot length in seconds (300, 900, 3600)")
	node := fs.String("node", "", "only this node (default all nodes summed)")
	thFile := fs.String("thresholds", "", "YAML thresholds file (defaults are used for missing keys)")
	_ = fs.Parse(os.Args[2:])
	if *run <= 0 {
		usage()
	}
	th, err := report.LoadThresholds(*thFile)
	if err != nil {
		fatal(err)
	}
	dsn, err := common.Secret("MONITORING_DSN")
	if err != nil || dsn == "" {
		fatal(fmt.Errorf("MONITORING_DSN or MONITORING_DSN_FILE required"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		fatal(err)
	}
	defer pool.Close()
	r, err := report.Capacity(ctx, pool, *run, *slot, *node, th)
	if err != nil {
		fatal(err)
	}
	var w io.Writer = os.Stdout
	if *out != "" {
		fh, err := os.Create(*out)
		if err != nil {
			fatal(err)
		}
		defer fh.Close()
		w = fh
	}
	switch strings.ToLower(*format) {
	case "text":
		report.WriteText(w, r)
	case "json":
		err = report.WriteJSON(w, r)
	case "csv":
		err = report.WriteCSV(w, r)
	case "svg":
		err = report.WriteSVG(w, r)
	default:
		usage()
	}
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "monitoring-report:", err)
	os.Exit(1)
}
