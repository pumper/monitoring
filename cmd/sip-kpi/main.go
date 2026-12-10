// Command sip-kpi receives the second HEP stream from heplify and exposes SIP
// transaction KPIs (Prometheus) and Top-N source tables (PostgreSQL).
package main

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/pumper/monitoring/internal/server/common"
	"github.com/pumper/monitoring/internal/sipkpi"
)

// fileConfig is /etc/monitoring/sip-kpi.yaml.
type fileConfig struct {
	NodeID         string   `yaml:"node_id"`
	PBXAddresses   []string `yaml:"pbx_addresses"`
	HEPAllow       []string `yaml:"hep_allow"`
	DiscardMethods []string `yaml:"discard_methods"` // methods HOMER does not store; counted per source here
	Peers          []struct {
		Name string `yaml:"name"`
		CIDR string `yaml:"cidr"`
	} `yaml:"peers"`
	TopN   int           `yaml:"top_n"`
	Window time.Duration `yaml:"window"`
}

func prefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		return netip.ParsePrefix(s)
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func main() {
	log := common.Logger("sip-kpi")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	b, err := os.ReadFile(common.Env("SIPKPI_CONFIG", "/etc/monitoring/sip-kpi.yaml"))
	if err != nil {
		log.Error("config", "err", err.Error())
		os.Exit(2)
	}
	var fc fileConfig
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&fc); err != nil {
		log.Error("config", "err", err.Error())
		os.Exit(2)
	}
	cfg := sipkpi.Config{TopN: fc.TopN, Window: fc.Window, DiscardMethods: fc.DiscardMethods}
	if env := os.Getenv("HOMER_DISCARD_METHODS"); env != "" {
		cfg.DiscardMethods = strings.Split(env, ",")
	}
	for _, a := range fc.PBXAddresses {
		ad, err := netip.ParseAddr(a)
		if err != nil {
			log.Error("pbx_addresses", "err", err.Error())
			os.Exit(2)
		}
		cfg.PBXAddrs = append(cfg.PBXAddrs, ad)
	}
	for _, p := range fc.Peers {
		pf, err := prefix(p.CIDR)
		if err != nil || p.Name == "" {
			log.Error("peers", "name", p.Name)
			os.Exit(2)
		}
		cfg.Peers = append(cfg.Peers, sipkpi.Peer{Name: p.Name, Prefix: pf})
	}
	if len(cfg.PBXAddrs) == 0 {
		log.Error("pbx_addresses is required (producer and direction depend on it)")
		os.Exit(2)
	}
	reg := common.Registry()
	c := sipkpi.New(cfg, reg)
	srv := &sipkpi.Server{C: c, Log: log}
	for _, a := range fc.HEPAllow {
		pf, err := prefix(a)
		if err != nil {
			log.Error("hep_allow", "err", err.Error())
			os.Exit(2)
		}
		srv.Allow = append(srv.Allow, pf)
	}
	var pool *pgxpool.Pool
	if dsn, err := common.Secret("DATABASE_URL"); err == nil {
		pool, err = pgxpool.New(ctx, dsn)
		if err != nil {
			log.Error("database", "err", err.Error())
			os.Exit(1)
		}
		defer pool.Close()
	} else {
		log.Warn("DATABASE_URL not set: Top-N tables are not written")
	}
	w := &sipkpi.TopNWriter{C: c, Pool: pool, Node: fc.NodeID, Log: log}
	go w.Run(ctx)
	go func() {
		ms := &http.Server{Addr: common.Env("METRICS_ADDR", ":9103"), Handler: common.MetricsMux(reg, nil), ReadHeaderTimeout: 5 * time.Second}
		_ = common.Serve(ctx, ms, "", "")
	}()
	tlsAddr := os.Getenv("HEP_TLS_ADDR")
	if tlsAddr != "" {
		cert, err := tls.LoadX509KeyPair(os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE"))
		if err != nil {
			log.Error("tls", "err", err.Error())
			os.Exit(2)
		}
		srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	}
	udp, tcp := common.Env("HEP_UDP_ADDR", ""), common.Env("HEP_TCP_ADDR", ":9062")
	log.Info("sip-kpi listening", "udp", udp, "tcp", tcp, "tls", tlsAddr)
	if err := srv.RunWithTLS(ctx, udp, tcp, tlsAddr); err != nil {
		log.Error("server", "err", err.Error())
		os.Exit(1)
	}
}
