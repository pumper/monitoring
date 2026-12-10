package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/pumper/monitoring/internal/sipkpi"
	"github.com/pumper/monitoring/internal/testutil/siptrace"
	"github.com/pumper/monitoring/internal/testutil/testenv"
)

const (
	heplifyImage       = "ghcr.io/sipcapture/heplify:2.1.2"
	heplifyServerImage = "ghcr.io/sipcapture/heplify-server:1.60.11"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// writeTLS creates a CA and a server certificate for name/IP 127.0.0.1.
func writeTLS(t *testing.T, dir string) (caFile, certFile, keyFile string) {
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"}, IsCA: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "hep.test"}, DNSNames: []string{"hep.test", "localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	kb, _ := x509.MarshalECPrivateKey(key)
	caFile, certFile, keyFile = filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644)
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o644)
	return
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// TestHEPFlow: synthetic pcap -> heplify 2.1.2 (two HEP TLS destinations) ->
// heplify-server 1.60.11 with DiscardMethod=OPTIONS,REGISTER,SUBSCRIBE,NOTIFY
// -> homer-db (PostgreSQL 17.6), and -> sip-kpi. Checks: discarded methods are
// NOT stored but ARE counted by sip-kpi; INVITE, BYE, REFER ARE stored; and
// whether heplify-server metrics count discarded methods (documented: no).
func TestHEPFlow(t *testing.T) {
	testenv.RequireIntegration(t)
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	caFile, certFile, keyFile := writeTLS(t, dir)
	for _, f := range []string{caFile, certFile, keyFile} {
		os.Chmod(f, 0o644) // readable by container users (test only)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	net_ := "montest-hep-" + suffix
	docker(t, "network", "create", net_)
	t.Cleanup(func() { exec.Command("docker", "network", "rm", net_).Run() })
	db := "montest-homerdb-" + suffix
	docker(t, "run", "-d", "--rm", "--name", db, "--network", net_, "-e", "POSTGRES_USER=homer", "-e", "POSTGRES_PASSWORD=homerpw",
		"-e", "POSTGRES_DB=homer_config", "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data", testenv.PostgresImage)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", db).Run() })
	dbPort := strings.Split(docker(t, "port", db, "5432/tcp"), "\n")[0]
	ctx := context.Background()
	var pool *pgxpool.Pool
	deadline := time.Now().Add(60 * time.Second)
	for {
		p, err := pgxpool.New(ctx, "postgres://homer:homerpw@"+dbPort+"/homer_config?sslmode=disable")
		if err == nil && p.Ping(ctx) == nil {
			time.Sleep(500 * time.Millisecond)
			if p.Ping(ctx) == nil {
				pool = p
				break
			}
		}
		if p != nil {
			p.Close()
		}
		if time.Now().After(deadline) {
			t.Fatal("homer-db not ready")
		}
		time.Sleep(300 * time.Millisecond)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE DATABASE homer_data OWNER homer`); err != nil {
		t.Fatal(err)
	}
	hs := "montest-heplifyserver-" + suffix
	hepTLSPort := freePort(t)
	promPort := freePort(t)
	docker(t, "run", "-d", "--rm", "--name", hs, "--network", net_, "-v", dir+":/certs:ro",
		"-p", fmt.Sprintf("127.0.0.1:%d:9061", hepTLSPort), "-p", fmt.Sprintf("127.0.0.1:%d:9096", promPort),
		"-e", "HEPLIFYSERVER_HEPADDR=", "-e", "HEPLIFYSERVER_HEPTCPADDR=", "-e", "HEPLIFYSERVER_HEPTLSADDR=0.0.0.0:9061",
		"-e", "HEPLIFYSERVER_TLSCERTFILE=/certs/cert.pem", "-e", "HEPLIFYSERVER_TLSKEYFILE=/certs/key.pem",
		"-e", "HEPLIFYSERVER_DBSHEMA=homer7", "-e", "HEPLIFYSERVER_DBDRIVER=postgres", "-e", "HEPLIFYSERVER_DBADDR="+db+":5432",
		"-e", "HEPLIFYSERVER_DBUSER=homer", "-e", "HEPLIFYSERVER_DBPASS=homerpw", "-e", "HEPLIFYSERVER_DBDATATABLE=homer_data",
		"-e", "HEPLIFYSERVER_DBCONFTABLE=homer_config", "-e", "HEPLIFYSERVER_DBROTATE=true", "-e", "HEPLIFYSERVER_DBPARTSIP=1h",
		"-e", "HEPLIFYSERVER_DBDROPDAYS=4", "-e", "HEPLIFYSERVER_DISCARDMETHOD=OPTIONS,REGISTER,SUBSCRIBE,NOTIFY",
		"-e", "HEPLIFYSERVER_PROMADDR=0.0.0.0:9096", "-e", "HEPLIFYSERVER_LOGSTD=true", "-e", "HEPLIFYSERVER_LOGLVL=info",
		heplifyServerImage)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "40", hs).CombinedOutput()
			t.Logf("heplify-server logs:\n%s", out)
		}
		exec.Command("docker", "rm", "-f", hs).Run()
	})

	// sip-kpi in-process with a TLS listener.
	reg := prometheus.NewRegistry()
	col := sipkpi.New(sipkpi.Config{PBXAddrs: []netip.Addr{netip.MustParseAddr("127.0.0.10")},
		Peers: []sipkpi.Peer{{Name: "carrier1", Prefix: netip.MustParsePrefix("127.0.0.20/32")}}}, reg)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	kpiPort := freePort(t)
	srv := &sipkpi.Server{C: col, TLS: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}}
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	go srv.RunWithTLS(sctx, "", "", fmt.Sprintf("0.0.0.0:%d", kpiPort))
	kpiMetrics := httpServe(t, promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	// Wait for heplify-server to create tables.
	waitUntil(t, 90*time.Second, "homer tables", func() bool {
		var n int
		dp, err := pgxpool.New(ctx, "postgres://homer:homerpw@"+dbPort+"/homer_data?sslmode=disable")
		if err != nil {
			return false
		}
		defer dp.Close()
		_ = dp.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname IN ('hep_proto_1_call','hep_proto_1_registration','hep_proto_1_default')`).Scan(&n)
		return n == 3
	})

	// Live capture: heplify 2.1.2 (host network, CAP_NET_RAW from docker's
	// default set) captures on the loopback interface; the test then sends
	// the synthetic SIP trace as UDP datagrams between 127.0.0.x addresses
	// with SIP ports. (heplify's pcap replay does not pace or wait for its TLS
	// senders, so a live capture is the reliable way to exercise it.)
	sipPortA, sipPortB := freeUDPPort(t), freeUDPPort(t)
	cfg := map[string]any{
		"socket": []map[string]any{{"name": "lo", "active": true, "socket_type": "afpacket", "device": "lo",
			"capture_mode": []string{"SIP"}, "snap_len": 8192,
			// On loopback AF_PACKET sees each datagram on egress and ingress;
			// "inbound" keeps one copy. Production captures real NICs without it.
			"bpf_filter": fmt.Sprintf("inbound and udp and (port %d or port %d)", sipPortA, sipPortB)}},
		"transport": []map[string]any{
			{"name": "homer", "active": true, "protocol": "HEPv3", "host": "127.0.0.1", "transport": "tls", "port": hepTLSPort, "ca_file": "/certs/ca.pem"},
			{"name": "sip-kpi", "active": true, "protocol": "HEPv3", "host": "127.0.0.1", "transport": "tls", "port": kpiPort, "ca_file": "/certs/ca.pem"},
		},
		"protocol":            []map[string]any{{"name": "SIP", "min_port": min(sipPortA, sipPortB), "max_port": max(sipPortA, sipPortB), "protocol": []string{"udp"}}},
		"log_settings":        map[string]any{"active": true, "level": "info", "stdout": true},
		"system_settings":     map[string]any{"node_name": "pbx-test", "node_id": 2001},
		"sip_settings":        map[string]any{"discard_methods": []string{}},
		"prometheus_settings": map[string]any{"active": false},
	}
	b, _ := json.Marshal(cfg)
	os.WriteFile(filepath.Join(dir, "heplify.json"), b, 0o644)
	hp := "montest-heplify-" + suffix
	docker(t, "run", "-d", "--name", hp, "--network", "host", "-v", dir+":/certs:ro", heplifyImage, "-config", "/certs/heplify.json")
	t.Cleanup(func() {
		out, _ := exec.Command("docker", "logs", hp).CombinedOutput()
		if t.Failed() {
			t.Logf("heplify log:\n%s", out)
		}
		exec.Command("docker", "rm", "-f", hp).Run()
	})
	waitUntil(t, 30*time.Second, "heplify connected to both destinations", func() bool {
		out, _ := exec.Command("docker", "logs", hp).CombinedOutput()
		return strings.Count(string(out), "Connected to HEP server") >= 2
	})
	// Map trace roles to loopback addresses: PBX = 127.0.0.10:A, carrier = 127.0.0.20:B, phone = 127.0.0.30:B.
	pbx := netip.MustParseAddrPort(fmt.Sprintf("127.0.0.10:%d", sipPortA))
	carrier := netip.MustParseAddrPort(fmt.Sprintf("127.0.0.20:%d", sipPortB))
	phone := netip.MustParseAddrPort(fmt.Sprintf("127.0.0.30:%d", sipPortB))
	remap := map[netip.AddrPort]netip.AddrPort{siptrace.PBX: pbx, siptrace.Carrier: carrier, siptrace.Phone: phone}
	msgs, counts := siptrace.Build(time.Now().UTC(), 20)
	socks := map[netip.AddrPort]*net.UDPConn{}
	for _, a := range []netip.AddrPort{pbx, carrier, phone} {
		c, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(a))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		socks[a] = c
	}
	// Warm-up: keepalives until sip-kpi has received one through heplify.
	warm := 0
	waitUntil(t, 30*time.Second, "capture path warm", func() bool {
		socks[phone].WriteToUDPAddrPort([]byte("\r\n\r\n"), pbx)
		warm++
		time.Sleep(100 * time.Millisecond)
		return metricSum(t, kpiMetrics, "sipkpi_ignored_packets_total", `reason="keepalive"`) > 0
	})
	time.Sleep(500 * time.Millisecond)
	warmSeen := metricSum(t, kpiMetrics, "sipkpi_ignored_packets_total", `reason="keepalive"`)
	for _, m := range msgs {
		src, dst := remap[m.Src], remap[m.Dst]
		if _, err := socks[src].WriteToUDPAddrPort(m.Payload, dst); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	// Re-point the collector's notion of PBX and peers to the loopback roles.
	_ = remap

	// sip-kpi counts every message (including the ones HOMER does not store).
	total := len(msgs) - 20 // minus 20 keepalives
	defer func() { t.Logf("sip-kpi messages total: %v", metricSum(t, kpiMetrics, "sipkpi_messages_total", "")) }()
	waitUntil(t, 60*time.Second, "sip-kpi received all", func() bool {
		return metricSum(t, kpiMetrics, "sipkpi_messages_total", "") >= float64(total)
	})
	for _, m := range []string{"OPTIONS", "REGISTER", "SUBSCRIBE", "NOTIFY", "INVITE", "BYE", "REFER", "ACK"} {
		got := metricSum(t, kpiMetrics, "sipkpi_messages_total", `method="`+m+`"`)
		if int(got) != counts[m] {
			t.Errorf("sip-kpi %s: got %v want %d", m, got, counts[m])
		}
	}
	if k := metricSum(t, kpiMetrics, "sipkpi_ignored_packets_total", `reason="keepalive"`) - warmSeen; k != 20 {
		t.Errorf("keepalives ignored by sip-kpi: %v want 20", k)
	}
	if r := metricSum(t, kpiMetrics, "sipkpi_source_events_total", `category="resp_401"`); r != 20 {
		t.Errorf("401 per-source events %v", r)
	}

	// HOMER storage: per CSeq method.
	dp, err := pgxpool.New(ctx, "postgres://homer:homerpw@"+dbPort+"/homer_data?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer dp.Close()
	stored := map[string]int{}
	defer func() { t.Logf("HOMER stored (final): %v", stored) }()
	waitUntil(t, 60*time.Second, "homer stored calls", func() bool {
		stored = map[string]int{}
		for _, tb := range []string{"hep_proto_1_call", "hep_proto_1_registration", "hep_proto_1_default"} {
			rows, err := dp.Query(ctx, `SELECT COALESCE(data_header->>'method',''), COALESCE(data_header->>'cseq',''), count(*) FROM `+tb+` GROUP BY 1,2`)
			if err != nil {
				t.Logf("query %s: %v", tb, err)
				return false
			}
			for rows.Next() {
				var meth, cseq string
				var n int
				_ = rows.Scan(&meth, &cseq, &n)
				f := strings.Fields(cseq)
				key := meth
				if len(f) == 2 {
					key = f[1]
				}
				stored[key] += n
			}
			rows.Close()
		}
		return stored["INVITE"] == counts["INVITE"] && stored["BYE"] == counts["BYE"] && stored["REFER"] == counts["REFER"] && stored["ACK"] == counts["ACK"]
	})
	t.Logf("HOMER stored by CSeq method: %v (trace: %v)", stored, counts)
	for _, m := range []string{"OPTIONS", "REGISTER", "SUBSCRIBE", "NOTIFY"} {
		if stored[m] != 0 {
			t.Errorf("%s stored in HOMER (%d) despite DiscardMethod", m, stored[m])
		}
	}
	// No Authorization header content is stored (REGISTER is discarded).
	var leak int
	for _, tb := range []string{"hep_proto_1_call", "hep_proto_1_registration", "hep_proto_1_default"} {
		var n int
		_ = dp.QueryRow(ctx, `SELECT count(*) FROM `+tb+` WHERE raw LIKE '%FIXTURESECRET%'`).Scan(&n)
		leak += n
	}
	if leak != 0 {
		t.Errorf("credential stored in HOMER: %d rows", leak)
	}
	// heplify-server metrics: discarded methods are not counted (documented V7b).
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", promPort))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var discardedInMetrics, invitesInMetrics bool
	for _, l := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(l, "heplify_method_response") {
			if strings.Contains(l, `method="OPTIONS"`) || strings.Contains(l, `method="REGISTER"`) {
				discardedInMetrics = true
			}
			if strings.Contains(l, `method="INVITE"`) {
				invitesInMetrics = true
			}
		}
	}
	t.Logf("heplify-server heplify_method_response: INVITE counted=%v, discarded methods counted=%v", invitesInMetrics, discardedInMetrics)
	if !invitesInMetrics || discardedInMetrics {
		t.Errorf("unexpected heplify-server metrics behaviour (INVITE %v, discarded %v)", invitesInMetrics, discardedInMetrics)
	}
	// Stored bytes per message (this trace, ~600-byte messages, incl. indexes).
	var bytes, rows int64
	_ = dp.QueryRow(ctx, `SELECT COALESCE(sum(pg_total_relation_size(c.oid)),0) FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid
		JOIN pg_class p ON p.oid=i.inhparent WHERE p.relname='hep_proto_1_call'`).Scan(&bytes)
	_ = dp.QueryRow(ctx, `SELECT count(*) FROM hep_proto_1_call`).Scan(&rows)
	t.Logf("hep_proto_1_call: %d rows, %d bytes incl. indexes and empty partitions (too small a sample for sizing; see docs/disk-sizing.md)", rows, bytes)
}

func freeUDPPort(t *testing.T) int {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func httpServe(t *testing.T, h http.Handler) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: h}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return "http://" + l.Addr().String() + "/metrics"
}

func metricSum(t *testing.T, url, name, match string) float64 {
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var sum float64
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, name) || (match != "" && !strings.Contains(l, match)) {
			continue
		}
		rest := strings.TrimPrefix(l, name)
		if rest == "" || (rest[0] != '{' && rest[0] != ' ') {
			continue
		}
		f := strings.Fields(l)
		var v float64
		fmt.Sscanf(f[len(f)-1], "%g", &v)
		sum += v
	}
	return sum
}

func waitUntil(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
