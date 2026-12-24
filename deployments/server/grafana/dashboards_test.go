// Package grafana holds provisioning checks for the dashboards-as-code.
package grafana

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/server/db"
	"github.com/pumper/monitoring/internal/testutil/testenv"
	"gopkg.in/yaml.v3"
)

type target struct {
	RefID  string         `json:"refId"`
	Expr   string         `json:"expr"`
	RawSQL string         `json:"rawSql"`
	DS     map[string]any `json:"datasource"`
}

type panel struct {
	ID         int            `json:"id"`
	Type       string         `json:"type"`
	Title      string         `json:"title"`
	Datasource map[string]any `json:"datasource"`
	Targets    []target       `json:"targets"`
}

type dashboard struct {
	UID        string  `json:"uid"`
	Title      string  `json:"title"`
	Panels     []panel `json:"panels"`
	Templating struct {
		List []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Query any    `json:"query"`
		} `json:"list"`
	} `json:"templating"`
}

func loadDashboards(t *testing.T) map[string]dashboard {
	t.Helper()
	files, err := filepath.Glob("dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboards: %v", err)
	}
	out := map[string]dashboard{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var d dashboard
		dec := json.NewDecoder(bytes.NewReader(b))
		if err := dec.Decode(&d); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out[f] = d
	}
	return out
}

func datasourceUIDs(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("provisioning/datasources/datasources.yml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Datasources []struct {
			UID  string `yaml:"uid"`
			Type string `yaml:"type"`
		} `yaml:"datasources"`
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, d := range cfg.Datasources {
		m[d.UID] = d.Type
	}
	return m
}

// TestDashboardsStructure checks that every provisioned dashboard parses,
// has a unique uid and id-unique panels, and only uses provisioned datasources.
func TestDashboardsStructure(t *testing.T) {
	ds := datasourceUIDs(t)
	uids := map[string]string{}
	want := []string{"pbx-overview", "pbx-traffic", "pbx-quality", "pbx-delays", "pbx-codes", "pbx-sip", "pbx-gateways",
		"pbx-media", "pbx-host", "pbx-security", "pbx-pipeline", "pbx-call-search", "pbx-call-detail", "pbx-gateway-report", "pbx-capacity"}
	for f, d := range loadDashboards(t) {
		if d.UID == "" || d.Title == "" {
			t.Errorf("%s: missing uid/title", f)
		}
		if prev, ok := uids[d.UID]; ok {
			t.Errorf("uid %s in %s and %s", d.UID, prev, f)
		}
		uids[d.UID] = f
		ids := map[int]bool{}
		for _, p := range d.Panels {
			if ids[p.ID] {
				t.Errorf("%s: duplicate panel id %d", f, p.ID)
			}
			ids[p.ID] = true
			check := func(m map[string]any, where string) {
				if m == nil {
					return
				}
				uid, _ := m["uid"].(string)
				typ, _ := m["type"].(string)
				if ds[uid] == "" || ds[uid] != typ {
					t.Errorf("%s panel %q: %s datasource %s/%s not provisioned", f, p.Title, where, typ, uid)
				}
			}
			check(p.Datasource, "panel")
			for _, tg := range p.Targets {
				check(tg.DS, "target")
				if p.Type != "text" && p.Type != "row" && tg.Expr == "" && tg.RawSQL == "" {
					t.Errorf("%s panel %q: empty target", f, p.Title)
				}
			}
		}
	}
	for _, u := range want {
		if uids[u] == "" {
			t.Errorf("dashboard %s missing", u)
		}
	}
}

var (
	metricRe   = regexp.MustCompile(`\b((?:pbx|freeswitch|monitoring|host|sipkpi|heplify|pg|node|gateway)[_:][a-zA-Z0-9_:]+)`)
	selectorRe = regexp.MustCompile(`\{[^}]*\}`)
	groupingRe = regexp.MustCompile(`\b(?:by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)`)
)

// metricNames returns the metric names in a PromQL expression (label
// selectors and grouping clauses removed first).
func metricNames(expr string) []string {
	expr = selectorRe.ReplaceAllString(expr, "")
	expr = groupingRe.ReplaceAllString(expr, "")
	return metricRe.FindAllString(expr, -1)
}

var nameRe = regexp.MustCompile(`(?:Name:\s*|\b(?:gv|cv|hv)\()"([a-z_:][a-z0-9_:]*)"`)

// knownMetrics collects metric names registered by this project's Go code,
// the recording rules, and the third-party exporters the dashboards use.
func knownMetrics(t *testing.T) map[string]bool {
	t.Helper()
	known := map[string]bool{}
	root := filepath.Join("..", "..", "..")
	err := filepath.Walk(filepath.Join(root, "internal"), func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range nameRe.FindAllStringSubmatch(string(b), -1) {
			known[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rb, err := os.ReadFile(filepath.Join("..", "prometheus", "rules", "recording.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`record:\s*(\S+)`).FindAllStringSubmatch(string(rb), -1) {
		known[m[1]] = true
	}
	// Third-party series (heplify-server, postgres-exporter), checked against
	// docs/research-homer.md and the exporter's documented collectors.
	for _, m := range []string{"heplify_packets_total", "pg_database_size_bytes"} {
		known[m] = true
	}
	return known
}

// TestDashboardMetricsExist fails when a PromQL expression references a metric
// the stack does not produce (typos and renames otherwise show "No data" forever).
func TestDashboardMetricsExist(t *testing.T) {
	known := knownMetrics(t)
	for f, d := range loadDashboards(t) {
		for _, p := range d.Panels {
			for _, tg := range p.Targets {
				for _, m := range metricNames(tg.Expr) {
					base := m
					for _, suf := range []string{"_bucket", "_count", "_sum"} {
						if strings.HasSuffix(base, suf) && known[strings.TrimSuffix(base, suf)] {
							base = strings.TrimSuffix(base, suf)
						}
					}
					if !known[base] {
						t.Errorf("%s panel %q: unknown metric %s", f, p.Title, m)
					}
				}
			}
		}
	}
}

// TestDashboardsInSync regenerates the dashboards and compares them with the
// committed files.
func TestDashboardsInSync(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed; CI runs this check")
	}
	dir := t.TempDir()
	cmd := exec.Command(py, "-I", "gen/build_dashboards.py")
	cmd.Env = append(os.Environ(), "DASHBOARD_OUT="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generator: %v %s", err, out)
	}
	gen, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	have, _ := filepath.Glob("dashboards/*.json")
	if len(gen) != len(have) {
		t.Fatalf("generator wrote %d dashboards, %d committed", len(gen), len(have))
	}
	for _, g := range gen {
		a, _ := os.ReadFile(g)
		b, err := os.ReadFile(filepath.Join("dashboards", filepath.Base(g)))
		if err != nil || !bytes.Equal(a, b) {
			t.Errorf("%s is out of date: run python3 deployments/server/grafana/gen/build_dashboards.py", filepath.Base(g))
		}
	}
}

// Grafana macro and variable expansion, close enough to Grafana's to execute
// every SQL panel against the real schema.
var (
	timeFilterRe = regexp.MustCompile(`\$__timeFilter\(([^)]+)\)`)
	sqlVarRe     = regexp.MustCompile(`\$\{(\w+):sqlstring\}`)
)

func expandSQL(sql string, vars map[string]string) string {
	sql = timeFilterRe.ReplaceAllString(sql, "$1 BETWEEN now() - interval '6 hours' AND now()")
	return sqlVarRe.ReplaceAllStringFunc(sql, func(m string) string {
		name := sqlVarRe.FindStringSubmatch(m)[1]
		v := vars[name]
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	})
}

// TestDashboardSQLExecutes runs every SQL target as the read-only Grafana role
// against a freshly migrated database, with seeded rows so the JSON paths and
// casts are exercised. It also runs with hostile variable values to prove the
// :sqlstring quoting holds.
func TestDashboardSQLExecutes(t *testing.T) {
	testenv.RequireIntegration(t)
	pool, _, _ := testenv.StartPostgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := pool.Exec(ctx, `CREATE ROLE grafana_ro LOGIN PASSWORD 'x'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.EnsurePartitions(ctx, pool, now.Add(-48*time.Hour), now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	seed := []string{
		`INSERT INTO calls (call_id, start_at, end_at, node_id, call_type, traffic_class, in_gateway, out_gateway, answered,
		   final_sip_code, response_class, producer, release_party, hangup_cause, act_ms, pdd_ms, mos_worst, media, sip_call_ids)
		 VALUES ('c1', now() - interval '1 hour', now() - interval '59 minutes', 'pbx-1', 'outbound', 'production', '', 'gw1', true,
		   200, '2xx', 'remote', 'caller', 'NORMAL_CLEARING', 60000, 900, 4.3,
		   '{"a":{"loss_pct":1,"mos":4.3,"r_factor":90},"b":{"loss_pct":0,"mos":4.4,"r_factor":93},"worst_r":90,"sys_loss_a_to_b_pct":0.1}',
		   ARRAY['abc@host'])`,
		`INSERT INTO legs (leg_id, created_at, call_id, node_id, leg_role, first_event_at, last_event_at, rtp)
		 VALUES ('l1', now() - interval '1 hour', 'c1', 'pbx-1', 'a_leg', now() - interval '1 hour', now(), '{"rtp_in_media_packet_count":100}')`,
		`INSERT INTO kpi_slots (slot_start, slot_len, node_id, in_gateway, out_gateway, call_type, destination_group, traffic_class, counters, histograms, maps)
		 VALUES (date_trunc('hour', now()) - interval '1 hour', 300, 'pbx-1', '*', '*', '*', '*', 'production',
		   '{"seizures":10,"seizures_answered":5,"bids":12,"occ_bridged_s":600,"aht_sum_ms":1000,"aht_count":1,"act_sum_ms":800,"act_count":1,"eligible":10,"blocked":1,"sysloss_ab_sum":1,"sysloss_ab_n":1}',
		   '{"h":{"d_create_ms":{"c":[1],"s":25,"n":1,"min":25,"max":25}},"cps_in":[1,2,0],"cps_out":[0,1]}', '{}'),
		        (date_trunc('hour', now()) - interval '1 hour', 300, 'pbx-1', '*', '*', '*', 'mobile', 'test_run',
		   '{"seizures":10}', '{"h":{},"cps_in":[],"cps_out":[]}', '{}')`,
		`INSERT INTO test_runs (label, start_at, end_at, planned_aht_s) VALUES ('run1', now() - interval '3 hours', now(), 90)`,
		`INSERT INTO gateway_states (node_id, gateway, state, ping_status, changed_at, last_seen) VALUES ('pbx-1', 'gw1', 'REGED', 'UP', now(), now())`,
		`INSERT INTO sip_sources (window_start, window_len, node_id, source_ip, category, count) VALUES (now() - interval '1 hour', 60, 'pbx-1', '192.0.2.1', 'resp_401', 5)`,
		`INSERT INTO alert_annotations (at, source, title) VALUES (now() - interval '1 hour', 'test', 'run1')`,
	}
	for _, s := range seed {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("seed: %v\n%s", err, s)
		}
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET ROLE grafana_ro`); err != nil {
		t.Fatal(err)
	}
	var runID string
	if err := conn.QueryRow(ctx, `SELECT id::text FROM test_runs LIMIT 1`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	benign := map[string]string{"node": "pbx-1", "traffic": "production", "category": ".*", "call_id": "c1", "run": runID,
		"gateway": "", "result": "", "cause": "", "number": "", "sip_call_id": "", "min_duration_s": "0",
		"homer_url": "https://homer.example", "homer_retention": "72 hours", "bucket": "5 minutes"}
	hostile := map[string]string{}
	for k, v := range benign {
		hostile[k] = v
	}
	for _, k := range []string{"gateway", "result", "cause", "number", "sip_call_id", "call_id", "node", "traffic"} {
		hostile[k] = `x'; DROP TABLE calls; --`
	}
	ran := 0
	for f, d := range loadDashboards(t) {
		// Template-variable queries.
		for _, v := range d.Templating.List {
			if q, ok := v.Query.(string); ok && v.Type == "query" && strings.HasPrefix(strings.ToUpper(q), "SELECT") {
				if _, err := conn.Exec(ctx, q); err != nil {
					t.Errorf("%s variable %s: %v", f, v.Name, err)
				}
			}
		}
		for _, p := range d.Panels {
			for _, tg := range p.Targets {
				if tg.RawSQL == "" {
					continue
				}
				for label, vars := range map[string]map[string]string{"benign": benign, "hostile": hostile} {
					sql := expandSQL(tg.RawSQL, vars)
					rows, err := conn.Query(ctx, sql)
					if err == nil {
						for rows.Next() {
						}
						err = rows.Err()
						rows.Close()
					}
					if err != nil {
						t.Errorf("%s panel %q (%s vars): %v\n%s", f, p.Title, label, err, sql)
					}
					ran++
				}
			}
		}
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM calls`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("calls table damaged: n=%d err=%v", n, err)
	}
	// The seeded call must come back from the search panel with a HOMER deep link.
	for f, d := range loadDashboards(t) {
		if d.UID != "pbx-call-search" {
			continue
		}
		rows, err := conn.Query(ctx, expandSQL(d.Panels[1].Targets[0].RawSQL, benign))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			link, _ := vals[len(vals)-1].(string)
			if vals[0] == "c1" {
				found = true
				if !strings.HasPrefix(link, "https://homer.example/search/result?%7B%22timestamp%22") ||
					!strings.Contains(link, "%22callid%22:[%22abc@host%22]") || !strings.HasSuffix(link, "=") {
					t.Errorf("%s: bad HOMER link %q", f, link)
				}
			}
		}
		rows.Close()
		if !found {
			t.Errorf("%s: seeded call not returned", f)
		}
	}
	names := []string{}
	for f := range loadDashboards(t) {
		names = append(names, f)
	}
	sort.Strings(names)
	t.Logf("executed %d SQL targets across %d dashboards", ran, len(names))
}
