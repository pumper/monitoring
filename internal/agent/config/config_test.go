package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `
node_id: pbx-1
server:
  url: https://mon.example.com/api/v1/ingest/events
`

func TestParseDefaults(t *testing.T) {
	t.Setenv("ESL_PASSWORD", "x")
	t.Setenv("MONITORING_AGENT_TOKEN", "y")
	c, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if c.ESL.Addr != "127.0.0.1:8021" || !*c.Commands.Enabled || c.TestTrafficVars[0] != "relay_call" || c.Health.Listen != "127.0.0.1:9781" {
		t.Fatalf("%+v", c)
	}
	if c.ESL.Subclasses[0] != "sofia::gateway_state" {
		t.Fatal("subclass default")
	}
}

func TestValidationFailsFast(t *testing.T) {
	t.Setenv("ESL_PASSWORD", "x")
	t.Setenv("MONITORING_AGENT_TOKEN", "y")
	cases := map[string]string{
		"http":     "node_id: a\nserver:\n  url: http://x/api\n",
		"node":     "server:\n  url: https://x/api\n",
		"health":   good + "health:\n  listen: 0.0.0.0:9781\n",
		"unknown":  good + "bogus: 1\n",
		"interval": good + "commands:\n  interval: 1s\n",
	}
	for name, y := range cases {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	c, err := Parse([]byte(good + "commands:\n  enabled: false\n"))
	if err != nil || *c.Commands.Enabled {
		t.Fatal("commands.enabled=false not honoured")
	}
}

func TestSecretFilePermissions(t *testing.T) {
	t.Setenv("ESL_PASSWORD", "")
	t.Setenv("MONITORING_AGENT_TOKEN", "y")
	dir := t.TempDir()
	f := filepath.Join(dir, "pw")
	os.WriteFile(f, []byte("secret\n"), 0o644)
	y := good + "esl:\n  password_file: " + f + "\n"
	if _, err := Parse([]byte(y)); err == nil || !strings.Contains(err.Error(), "accessible") {
		t.Fatalf("world-readable secret accepted: %v", err)
	}
	os.Chmod(f, 0o600)
	c, err := Parse([]byte(y))
	if err != nil || c.ESLPassword != "secret" {
		t.Fatalf("%v", err)
	}
}

func TestHeplifyStatsURLMustBeLoopback(t *testing.T) {
	for host, ok := range map[string]bool{"127.0.0.1:9096": true, "localhost:9096": true, "[::1]:9096": true,
		"127.0.0.1.evil.example:9096": false, "localhost.evil.example": false, "10.0.0.5:9096": false} {
		if got := isLoopbackHost(strings.Split(strings.TrimPrefix(strings.TrimSuffix(host, ":9096"), "["), "]")[0]); got != ok {
			t.Errorf("%s: loopback %v want %v", host, got, ok)
		}
	}
}
