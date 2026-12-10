// Command ingestion serves POST /api/v1/ingest/events and the read-only
// JSON API (GET /api/v1/calls, /api/v1/calls/{id}, POST /api/v1/test-runs).
// TLS is terminated by the reverse proxy in the default deployment; set
// TLS_CERT_FILE/TLS_KEY_FILE to terminate here instead (TLS >= 1.2).
package main

import (
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pumper/monitoring/internal/server/api"
	"github.com/pumper/monitoring/internal/server/bus"
	"github.com/pumper/monitoring/internal/server/common"
	"github.com/pumper/monitoring/internal/server/ingest"
)

func main() {
	log := common.Logger("ingestion")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	tokens, err := ingest.LoadTokens(common.Env("INGEST_TOKENS_FILE", "/run/secrets/ingest_tokens.yaml"))
	if err != nil {
		log.Error("tokens", "err", err.Error())
		os.Exit(2)
	}
	nc, js, err := bus.Connect(ctx, bus.Config{URL: common.Env("NATS_URL", "nats://nats:4222"),
		MaxBytes: int64(common.EnvInt("JS_MAX_BYTES_GB", 20)) << 30, MaxAge: common.EnvDuration("JS_MAX_AGE", 48*time.Hour),
		DuplicateWindow: common.EnvDuration("JS_DUPLICATE_WINDOW", 30*time.Minute), Replicas: common.EnvInt("JS_REPLICAS", 1)}, "ingestion")
	if err != nil {
		log.Error("nats", "err", err.Error())
		os.Exit(1)
	}
	defer nc.Drain()
	reg := common.Registry()
	h := ingest.New(ingest.Config{RatePerSecond: float64(common.EnvInt("INGEST_RATE_PER_AGENT", 20000))},
		tokens, ingest.JSPublisher{JS: js}, log, reg)
	go func() { // token revocation without restart
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := tokens.Reload(); err != nil {
					log.Warn("token reload", "err", err.Error())
				}
			}
		}
	}()
	mux := http.NewServeMux()
	mux.Handle("/api/v1/ingest/events", h)
	if dsn, err := common.Secret("API_DATABASE_URL"); err == nil {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			log.Error("api database", "err", err.Error())
			os.Exit(1)
		}
		defer pool.Close()
		apiTokens, err := api.LoadReadTokens(common.Env("API_TOKENS_FILE", "/run/secrets/api_tokens.yaml"))
		if err != nil {
			log.Error("api tokens", "err", err.Error())
			os.Exit(2)
		}
		a := api.New(pool, apiTokens, api.Options{HomerURL: common.Env("HOMER_PUBLIC_URL", ""),
			HomerRetention: common.EnvDuration("HOMER_RETENTION", 72*time.Hour), PrivacyMode: common.Env("PRIVACY_MODE", "masked"),
			HashKeyFile: common.Env("NUMBER_HASH_KEY_FILE", "")}, log)
		a.Register(mux)
	} else {
		log.Warn("read API disabled (API_DATABASE_URL not set)")
	}
	go func() {
		ms := &http.Server{Addr: common.Env("METRICS_ADDR", ":9101"), Handler: common.MetricsMux(reg, func() error {
			if !nc.IsConnected() {
				return errNATS
			}
			return nil
		}), ReadHeaderTimeout: 5 * time.Second}
		_ = common.Serve(ctx, ms, "", "")
	}()
	srv := &http.Server{Addr: common.Env("LISTEN_ADDR", ":8080"), Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	log.Info("ingestion listening", "addr", srv.Addr)
	if err := common.Serve(ctx, srv, os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE")); err != nil {
		log.Error("server", "err", err.Error())
		os.Exit(1)
	}
}

type constErr string

func (e constErr) Error() string { return string(e) }

const errNATS = constErr("nats disconnected")
