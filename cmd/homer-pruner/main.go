// Command homer-pruner enforces the HOMER raw SIP retention (default 72 h)
// hourly by dropping expired hourly partitions in the HOMER database.
package main

import (
	"context"
	"flag"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/pumper/monitoring/internal/homer"
	"github.com/pumper/monitoring/internal/server/common"
)

func main() {
	once := flag.Bool("once", false, "run once and exit")
	dry := flag.Bool("dry-run", false, "list only")
	flag.Parse()
	log := common.Logger("homer-pruner")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dsn, err := common.Secret("HOMER_DATABASE_URL")
	if err != nil {
		log.Error("config", "err", err.Error())
		os.Exit(2)
	}
	ret := common.EnvDuration("HOMER_RETENTION", 72*time.Hour)
	reg := common.Registry()
	dropped := prometheus.NewCounter(prometheus.CounterOpts{Name: "homer_pruner_partitions_dropped_total", Help: "HOMER partitions dropped."})
	lastOK := prometheus.NewGauge(prometheus.GaugeOpts{Name: "homer_pruner_last_success_timestamp_seconds", Help: "Last successful prune."})
	retG := prometheus.NewGauge(prometheus.GaugeOpts{Name: "homer_retention_hours", Help: "Configured HOMER raw SIP retention."})
	reg.MustRegister(dropped, lastOK, retG)
	retG.Set(ret.Hours())
	if !*once {
		go func() {
			ms := &http.Server{Addr: common.Env("METRICS_ADDR", ":9104"), Handler: common.MetricsMux(reg, nil), ReadHeaderTimeout: 5 * time.Second}
			_ = common.Serve(ctx, ms, "", "")
		}()
	}
	run := func() {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			log.Warn("connect", "err", err.Error())
			return
		}
		defer pool.Close()
		names, err := homer.Prune(ctx, pool, time.Now().UTC(), ret, *dry)
		if err != nil {
			log.Warn("prune", "err", err.Error())
			return
		}
		dropped.Add(float64(len(names)))
		lastOK.SetToCurrentTime()
		if len(names) > 0 {
			log.Info("pruned HOMER partitions", "count", len(names), "dry_run", *dry, "first", names[0])
		}
	}
	run()
	if *once {
		return
	}
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}
