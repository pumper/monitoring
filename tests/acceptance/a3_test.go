package acceptance

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/agent"
	"github.com/pumper/monitoring/internal/agent/config"
	"github.com/pumper/monitoring/internal/testutil/mockesl"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

// A3 needs the real server stack (docker compose) running. Environment:
//
//	A3_PROJECT       compose project name (e.g. montest)
//	A3_COMPOSE_ARGS  extra compose args, space separated (e.g. "-f docker-compose.yml -f docker-compose.test.yml --env-file /tmp/montest.env")
//	A3_URL           ingest URL reachable from here (e.g. https://127.0.0.1:18443/api/v1/ingest/events)
//	A3_SERVER_NAME   TLS server name (e.g. monitor.test)
//	A3_CA_FILE       CA of the reverse proxy certificate
//	A3_NODE, A3_TOKEN  a registered agent token (scripts/new-agent-token.sh)
type a3env struct {
	project, url, serverName, caFile, node, token string
	args                                          []string
	dir                                           string
}

func loadA3(t *testing.T) a3env {
	t.Helper()
	if os.Getenv("MONITORING_INTEGRATION") != "1" {
		t.Skip("set MONITORING_INTEGRATION=1")
	}
	e := a3env{project: os.Getenv("A3_PROJECT"), url: os.Getenv("A3_URL"), serverName: os.Getenv("A3_SERVER_NAME"),
		caFile: os.Getenv("A3_CA_FILE"), node: os.Getenv("A3_NODE"), token: os.Getenv("A3_TOKEN"),
		args: strings.Fields(os.Getenv("A3_COMPOSE_ARGS")), dir: repoRoot(t) + "/deployments/server"}
	if e.project == "" || e.url == "" || e.node == "" || e.token == "" {
		t.Skip("A3 needs a running server stack: set A3_PROJECT, A3_URL, A3_NODE, A3_TOKEN (see docs/runbooks/acceptance-automated.md)")
	}
	return e
}

func (e a3env) compose(t *testing.T, args ...string) string {
	t.Helper()
	full := append(append([]string{"compose", "-p", e.project}, e.args...), args...)
	cmd := exec.Command("docker", full...)
	cmd.Dir = e.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(full, " "), err, out)
	}
	return string(out)
}

func (e a3env) sql(t *testing.T, q string) (string, error) {
	full := append(append([]string{"compose", "-p", e.project}, e.args...), "exec", "-T", "postgres", "psql", "-U", "monitoring", "-d", "monitoring", "-Atc", q)
	cmd := exec.Command("docker", full...)
	cmd.Dir = e.dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (e a3env) waitHealthy(t *testing.T, svc string, timeout time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < timeout {
		st := strings.TrimSpace(e.compose(t, "ps", svc, "--format", "{{.State}} {{.Health}}"))
		if st == "running healthy" || st == "running" {
			return time.Since(start)
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("%s not healthy after %s", svc, timeout)
	return 0
}

// TestA3StackFailure stops NATS, each PostgreSQL, Grafana, HOMER (app and
// heplify-server) and Prometheus in turn while an agent streams synthetic
// calls through the real stack. The agent side must be unaffected (connected,
// reader never blocks, no drops), and after each component is started again
// everything recovers by itself: every emitted lifecycle event ends up in
// PostgreSQL and calls keep being finalized.
func TestA3StackFailure(t *testing.T) {
	env := loadA3(t)
	esl, err := mockesl.Start("pw")
	if err != nil {
		t.Fatal(err)
	}
	defer esl.Close()
	t.Setenv("ESL_PASSWORD", "pw")
	t.Setenv("MONITORING_AGENT_TOKEN", env.token)
	y := "node_id: " + env.node + "\nesl:\n  addr: " + esl.Addr() + "\n  backoff_min: 20ms\n  backoff_max: 200ms\nserver:\n  url: " + env.url +
		"\n  ca_file: " + env.caFile + "\n  tls_server_name: " + env.serverName + "\n  batch_size: 500\n  flush_interval: 200ms\n" +
		"queue:\n  max_events: 200000\n  max_bytes: 268435456\ncommands:\n  enabled: false\nhost:\n  interval: 1h\nhealth:\n  listen: 127.0.0.1:0\n"
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	ag, err := agent.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = ag.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for esl.Connected() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	seed := uint64(time.Now().UnixNano())
	g := synth.NewGen(seed)
	g.CoreUUID = fmt.Sprintf("a3000000-0000-4000-8000-%012x", seed&0xffffffffffff)
	start := time.Now().UTC().Add(-time.Minute)
	var emitted int64
	callN := 0
	feed := func(d time.Duration) {
		end := time.Now().Add(d)
		for time.Now().Before(end) {
			// 4 calls per 100 ms tick = 40 CPS, ~11 events per call.
			for k := 0; k < 4; k++ {
				c := &synth.Call{Start: start.Add(time.Duration(callN) * 25 * time.Millisecond), DCreate: 20 * time.Millisecond,
					SRD: 700 * time.Millisecond, RingTime: 2 * time.Second, Hold: 10 * time.Second, Outcome: synth.Answered,
					InGateway: "a3In", OutGateway: "a3Out", Destination: "100", RTPInPackets: 500, RTPOutPackets: 500}
				for _, ev := range g.Events(c) {
					esl.Broadcast(ev.Headers)
					emitted++
				}
				callN++
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	check := func(phase string) agent.Status {
		st := ag.StatusSnapshot()
		if !st.Connected || st.ReaderDrops != 0 || len(st.Dropped) != 0 {
			t.Fatalf("%s: agent affected: connected %v reader drops %d drops %v", phase, st.Connected, st.ReaderDrops, st.Dropped)
		}
		return st
	}
	persisted := func() int64 {
		out, err := env.sql(t, fmt.Sprintf(`SELECT count(*) FROM raw_events WHERE node_id='%s' AND envelope->>'core_uuid'='%s'`, env.node, g.CoreUUID))
		if err != nil {
			return -1
		}
		n, _ := strconv.ParseInt(out, 10, 64)
		return n
	}
	waitAll := func(phase string, timeout time.Duration) time.Duration {
		t0 := time.Now()
		for time.Since(t0) < timeout {
			if persisted() == emitted {
				return time.Since(t0)
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("%s: persisted %d of %d emitted events after %s", phase, persisted(), emitted, timeout)
		return 0
	}

	feed(10 * time.Second)
	waitAll("warm-up", 2*time.Minute)
	if out, _ := env.sql(t, `SELECT 1`); out != "1" {
		t.Fatalf("psql: %s", out)
	}
	t.Logf("A3 warm-up: %d events persisted", emitted)

	for _, svc := range []string{"nats", "postgres", "homer-db", "grafana", "homer-app", "heplify-server", "prometheus", "processor", "ingestion"} {
		env.compose(t, "stop", svc)
		feed(20 * time.Second)
		st := check(svc + " down")
		env.compose(t, "start", svc)
		healthy := env.waitHealthy(t, svc, 3*time.Minute)
		feed(5 * time.Second)
		check(svc + " restarted")
		lag := waitAll(svc, 4*time.Minute)
		t.Logf("A3 %-14s stopped 20s: agent connected, reader drops 0, drops 0, queue peak at stop %d, transport errors %d; healthy %.1fs after start; all %d events persisted %.1fs later",
			svc, st.QueueDepth, st.TransportErrors, healthy.Seconds(), emitted, lag.Seconds())
	}
	// The processor kept finalizing calls across all failures.
	out, err := env.sql(t, fmt.Sprintf(`SELECT count(*) FROM calls WHERE node_id='%s' AND in_gateway='a3In' AND start_at >= '%s'`, env.node, start.Format(time.RFC3339)))
	if err != nil {
		t.Fatal(out)
	}
	n, _ := strconv.ParseInt(out, 10, 64)
	if n < int64(callN)*9/10 {
		t.Fatalf("only %d of %d calls finalized", n, callN)
	}
	st := check("end")
	t.Logf("A3 end: %d calls emitted, %d finalized (the last ones wait for the settle window), agent uptime %.0fs without restart, transport errors %d, retries %d",
		callN, n, st.UptimeSeconds, st.TransportErrors, st.Retries)
}
