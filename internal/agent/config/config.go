// Package config loads and validates the agent configuration (YAML plus
// secrets from environment variables or root-only files). Fail fast.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pumper/monitoring/internal/agent/hostmetrics"
)

// Config of the monitoring agent.
type Config struct {
	NodeID string `yaml:"node_id"`
	ESL    struct {
		Addr         string        `yaml:"addr"`
		PasswordEnv  string        `yaml:"password_env"`  // default ESL_PASSWORD
		PasswordFile string        `yaml:"password_file"` // alternative, must be 0600/0400
		ReadTimeout  time.Duration `yaml:"read_timeout"`
		Subclasses   []string      `yaml:"subclasses"` // default sofia::gateway_state
		BackoffMin   time.Duration `yaml:"backoff_min"`
		BackoffMax   time.Duration `yaml:"backoff_max"`
		ReaderBuffer int           `yaml:"reader_buffer"` // raw-event channel size
	} `yaml:"esl"`
	Server struct {
		URL               string        `yaml:"url"`
		TokenEnv          string        `yaml:"token_env"` // default MONITORING_AGENT_TOKEN
		TokenFile         string        `yaml:"token_file"`
		CAFile            string        `yaml:"ca_file"`
		TLSServerName     string        `yaml:"tls_server_name"` // when url uses an IP address
		BatchSize         int           `yaml:"batch_size"`
		FlushInterval     time.Duration `yaml:"flush_interval"`
		InFlight          int           `yaml:"in_flight"`
		Timeout           time.Duration `yaml:"timeout"`
		MaxRetries        int           `yaml:"max_retries"`
		AllowInsecureHTTP bool          `yaml:"allow_insecure_http"` // tests only
	} `yaml:"server"`
	Queue struct {
		MaxEvents int `yaml:"max_events"`
		MaxBytes  int `yaml:"max_bytes"`
	} `yaml:"queue"`
	Commands struct {
		Enabled  *bool         `yaml:"enabled"` // default true
		Interval time.Duration `yaml:"interval"`
		Profiles []string      `yaml:"profiles"` // empty = discovered from "sofia xmlstatus"
		Gateways []string      `yaml:"gateways"` // empty = discovered
	} `yaml:"commands"`
	Host struct {
		Interval time.Duration       `yaml:"interval"`
		Mounts   []string            `yaml:"mounts"`
		Groups   []hostmetrics.Group `yaml:"groups"`
	} `yaml:"host"`
	TestTrafficVars []string `yaml:"test_traffic_vars"`
	Health          struct {
		Listen string `yaml:"listen"` // 127.0.0.1 only
	} `yaml:"health"`
	Heplify struct {
		StatsURL string `yaml:"stats_url"` // optional local heplify Prometheus endpoint (127.0.0.1)
	} `yaml:"heplify"`
	LogLevel string `yaml:"log_level"`

	// Resolved secrets (never serialized).
	ESLPassword string `yaml:"-"`
	Token       string `yaml:"-"`
}

// Defaults applied before validation.
func (c *Config) applyDefaults() {
	if c.ESL.Addr == "" {
		c.ESL.Addr = "127.0.0.1:8021"
	}
	if c.ESL.PasswordEnv == "" {
		c.ESL.PasswordEnv = "ESL_PASSWORD"
	}
	if c.ESL.ReadTimeout == 0 {
		c.ESL.ReadTimeout = 60 * time.Second // HEARTBEAT every 20s keeps it alive
	}
	if c.ESL.Subclasses == nil {
		c.ESL.Subclasses = []string{"sofia::gateway_state"}
	}
	if c.ESL.BackoffMin == 0 {
		c.ESL.BackoffMin = time.Second
	}
	if c.ESL.BackoffMax == 0 {
		c.ESL.BackoffMax = 30 * time.Second
	}
	if c.ESL.ReaderBuffer == 0 {
		c.ESL.ReaderBuffer = 16384
	}
	if c.Server.TokenEnv == "" {
		c.Server.TokenEnv = "MONITORING_AGENT_TOKEN"
	}
	if c.Queue.MaxEvents == 0 {
		c.Queue.MaxEvents = 200000
	}
	if c.Queue.MaxBytes == 0 {
		c.Queue.MaxBytes = 256 << 20
	}
	if c.Commands.Enabled == nil {
		t := true
		c.Commands.Enabled = &t
	}
	if c.Commands.Interval == 0 {
		c.Commands.Interval = 15 * time.Second
	}
	if c.Host.Interval == 0 {
		c.Host.Interval = 15 * time.Second
	}
	if c.Host.Groups == nil {
		c.Host.Groups = []hostmetrics.Group{
			{Name: "freeswitch", Comm: "^freeswitch$"},
			{Name: "heplify", Comm: "^heplify$"},
			{Name: "monitoring-agent", Comm: "^monitoring-agen"},
		}
	}
	if len(c.TestTrafficVars) == 0 {
		c.TestTrafficVars = []string{"relay_call"}
	}
	if c.Health.Listen == "" {
		c.Health.Listen = "127.0.0.1:9781"
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
}

// Load reads, defaults, resolves secrets and validates.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse parses YAML bytes.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.applyDefaults()
	var err error
	if c.ESLPassword, err = secret(c.ESL.PasswordEnv, c.ESL.PasswordFile); err != nil {
		return nil, fmt.Errorf("config: esl password: %w", err)
	}
	if c.Token, err = secret(c.Server.TokenEnv, c.Server.TokenFile); err != nil {
		return nil, fmt.Errorf("config: server token: %w", err)
	}
	return &c, c.Validate()
}

func secret(env, file string) (string, error) {
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	if file == "" {
		return "", fmt.Errorf("set env %s or a secret file", env)
	}
	st, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must not be group/world accessible (mode %v)", file, st.Mode().Perm())
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Validate checks semantic constraints.
func (c *Config) Validate() error {
	var errs []error
	if c.NodeID == "" || len(c.NodeID) > 64 || strings.ContainsAny(c.NodeID, " \t/") {
		errs = append(errs, errors.New("node_id required (<=64 chars, no spaces or /)"))
	}
	if _, _, err := net.SplitHostPort(c.ESL.Addr); err != nil {
		errs = append(errs, fmt.Errorf("esl.addr: %w", err))
	}
	u, err := url.Parse(c.Server.URL)
	switch {
	case err != nil || u.Host == "":
		errs = append(errs, errors.New("server.url must be an absolute URL"))
	case u.Scheme == "http" && !c.Server.AllowInsecureHTTP:
		errs = append(errs, errors.New("server.url must be https"))
	case u.Scheme != "https" && u.Scheme != "http":
		errs = append(errs, errors.New("server.url scheme must be https"))
	}
	host, _, err := net.SplitHostPort(c.Health.Listen)
	if err != nil || (host != "127.0.0.1" && host != "::1" && host != "localhost") {
		errs = append(errs, errors.New("health.listen must bind 127.0.0.1"))
	}
	if c.Queue.MaxEvents < 1000 || c.Queue.MaxBytes < 1<<20 {
		errs = append(errs, errors.New("queue limits too small (>=1000 events, >=1MiB)"))
	}
	if c.Commands.Interval < 5*time.Second {
		errs = append(errs, errors.New("commands.interval must be >= 5s"))
	}
	if c.Host.Interval < 5*time.Second {
		errs = append(errs, errors.New("host.interval must be >= 5s"))
	}
	if c.Heplify.StatsURL != "" {
		hu, err := url.Parse(c.Heplify.StatsURL)
		if err != nil || !isLoopbackHost(hu.Hostname()) {
			errs = append(errs, errors.New("heplify.stats_url must be a local URL"))
		}
	}
	return errors.Join(errs...)
}

// isLoopbackHost accepts only an exact loopback host (a prefix check would let
// "127.0.0.1.example.com" through).
func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
