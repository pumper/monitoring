// Package testenv starts throwaway dependencies for integration tests: an
// embedded NATS JetStream server and a PostgreSQL container (docker). Tests
// that need docker are skipped unless MONITORING_INTEGRATION=1, and FAIL (not
// skip) when that variable is set but docker is unavailable, so CI cannot
// silently skip them.
package testenv

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats-server/v2/server"
)

// StartNATS starts an in-process JetStream server.
func StartNATS(t testing.TB) (*server.Server, string) {
	t.Helper()
	opts := &server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoLog: true, NoSigs: true}
	s, err := server.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	t.Cleanup(s.Shutdown)
	return s, s.ClientURL()
}

// RequireIntegration skips unless MONITORING_INTEGRATION=1.
func RequireIntegration(t testing.TB) {
	t.Helper()
	if os.Getenv("MONITORING_INTEGRATION") != "1" {
		t.Skip("set MONITORING_INTEGRATION=1 to run docker-based integration tests")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Fatalf("MONITORING_INTEGRATION=1 but docker is unavailable: %v", err)
	}
}

// PostgresImage pinned for tests and deployment.
const PostgresImage = "postgres:17.6-alpine"

// StartPostgres runs a disposable PostgreSQL container and returns a pool.
func StartPostgres(t testing.TB) (*pgxpool.Pool, string, func()) {
	t.Helper()
	name := fmt.Sprintf("montest-pg-%d", time.Now().UnixNano())
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-e", "POSTGRES_PASSWORD=test",
		"-e", "POSTGRES_DB=monitoring", "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data",
		PostgresImage, "-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off").CombinedOutput()
	if err != nil {
		t.Fatalf("docker run postgres: %v %s", err, out)
	}
	stop := func() { _ = exec.Command("docker", "rm", "-f", name).Run() }
	port, err := exec.Command("docker", "port", name, "5432/tcp").Output()
	if err != nil {
		stop()
		t.Fatal(err)
	}
	hp := strings.TrimSpace(strings.Split(string(port), "\n")[0])
	dsn := "postgres://postgres:test@" + hp + "/monitoring?sslmode=disable"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var pool *pgxpool.Pool
	for ctx.Err() == nil {
		pool, err = pgxpool.New(ctx, dsn)
		if err == nil {
			if err = pool.Ping(ctx); err == nil {
				// The image restarts once after init; wait until stable.
				time.Sleep(300 * time.Millisecond)
				if err = pool.Ping(ctx); err == nil {
					break
				}
			}
			pool.Close()
		}
		time.Sleep(300 * time.Millisecond)
	}
	if err != nil {
		stop()
		t.Fatalf("postgres not ready: %v", err)
	}
	t.Cleanup(func() { pool.Close(); stop() })
	return pool, dsn, stop
}
