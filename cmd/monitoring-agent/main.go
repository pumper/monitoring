// Command monitoring-agent runs on the PBX host (native, systemd). It reads
// FreeSWITCH events read-only over ESL and ships them to the monitoring
// server. It never sends control commands to FreeSWITCH.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pumper/monitoring/internal/agent"
	"github.com/pumper/monitoring/internal/agent/config"
)

func main() {
	path := flag.String("config", "/etc/monitoring-agent/agent.yaml", "config file")
	check := flag.Bool("check-config", false, "validate configuration and exit")
	version := flag.Bool("version", false, "print version")
	flag.Parse()
	if *version {
		fmt.Println(agent.Version)
		return
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid configuration:", err)
		os.Exit(2)
	}
	lvl := slog.LevelInfo
	_ = lvl.UnmarshalText([]byte(cfg.LogLevel))
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
	a, err := agent.New(cfg, log)
	if *check {
		// agent.New also loads the CA file and builds the sender, so a missing
		// or unreadable ca_file fails here (visible in ExecStartPre) instead of
		// as a silent restart loop. It opens no sockets.
		if err != nil {
			fmt.Fprintln(os.Stderr, "invalid configuration:", err)
			os.Exit(2)
		}
		fmt.Println("configuration OK")
		return
	}
	if err != nil {
		log.Error("startup failed", "err", err.Error())
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	log.Info("monitoring-agent starting", "version", agent.Version, "node_id", cfg.NodeID, "esl", cfg.ESL.Addr)
	_ = a.Run(ctx)
	log.Info("monitoring-agent stopped")
}
