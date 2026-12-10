// Command processor consumes JetStream, builds legs and calls, computes KPI
// slots and writes the monitoring PostgreSQL.
package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pumper/monitoring/internal/kpi"
	"github.com/pumper/monitoring/internal/server/bus"
	"github.com/pumper/monitoring/internal/server/common"
	"github.com/pumper/monitoring/internal/server/db"
	"github.com/pumper/monitoring/internal/server/processor"
)

func main() {
	log := common.Logger("processor")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dsn, err := common.Secret("DATABASE_URL")
	if err != nil {
		log.Error("config", "err", err.Error())
		os.Exit(2)
	}
	kcfg, err := kpi.LoadConfig(common.Env("KPI_CONFIG", "/etc/monitoring/kpi.yaml"))
	if err != nil {
		log.Error("kpi config", "err", err.Error())
		os.Exit(2)
	}
	priv := &processor.Privacy{Mode: kcfg.Privacy.Mode, KeepPrefix: kcfg.Privacy.KeepPrefix, KeepSuffix: kcfg.Privacy.KeepSuffix}
	if priv.Mode == "hash" {
		k, err := os.ReadFile(kcfg.Privacy.HashKeyFile)
		if err != nil || len(k) < 16 {
			log.Error("privacy hash mode needs a key file of >= 16 bytes", "file", kcfg.Privacy.HashKeyFile)
			os.Exit(2)
		}
		priv.Key = k
	}
	var pool *pgxpool.Pool
	for { // wait for the database; the processor never takes the agent side down
		pool, err = pgxpool.New(ctx, dsn)
		if err == nil {
			if err = pool.Ping(ctx); err == nil {
				break
			}
			pool.Close()
		}
		log.Warn("database not ready", "err", err.Error())
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		log.Error("migrate", "err", err.Error())
		os.Exit(1)
	}
	nc, js, err := bus.Connect(ctx, bus.Config{URL: common.Env("NATS_URL", "nats://nats:4222"),
		MaxBytes: int64(common.EnvInt("JS_MAX_BYTES_GB", 20)) << 30, MaxAge: common.EnvDuration("JS_MAX_AGE", 48*time.Hour),
		DuplicateWindow: common.EnvDuration("JS_DUPLICATE_WINDOW", 30*time.Minute), Replicas: common.EnvInt("JS_REPLICAS", 1)}, "processor")
	if err != nil {
		log.Error("nats", "err", err.Error())
		os.Exit(1)
	}
	defer nc.Drain()
	reg := common.Registry()
	ret := db.DefaultRetention()
	ret.RawEvents = common.EnvDuration("RETENTION_RAW_EVENTS", ret.RawEvents)
	ret.Legs = common.EnvDuration("RETENTION_LEGS", ret.Legs)
	ret.Slots5m = common.EnvDuration("RETENTION_SLOTS_5M", ret.Slots5m)
	p := processor.New(processor.Config{Retention: ret, Privacy: priv}, &processor.Store{Pool: pool}, kcfg, js, log, reg)
	go func() {
		ms := &http.Server{Addr: common.Env("METRICS_ADDR", ":9102"), Handler: common.MetricsMux(reg, func() error {
			return pool.Ping(context.Background())
		}), ReadHeaderTimeout: 5 * time.Second}
		_ = common.Serve(ctx, ms, "", "")
	}()
	log.Info("processor running")
	for ctx.Err() == nil {
		if err := p.Run(ctx); err != nil {
			log.Warn("processor loop", "err", err.Error())
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}
}
