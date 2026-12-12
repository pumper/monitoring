package heplify

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func render(t *testing.T, env string) string {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("envsubst"); err != nil {
		t.Skip("envsubst not available")
	}
	f := filepath.Join(t.TempDir(), "heplify.env")
	if err := os.WriteFile(f, []byte("NODE_ID=n1\nMONITORING_HEP_HOST=m.example\n"+env), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "render-heplify-config.sh", f, "heplify.json.tmpl").CombinedOutput()
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	return string(out)
}

func TestRenderBPFCapturesRTCPOnly(t *testing.T) {
	out := render(t, "SIP_PORTS=\"5060 5080\"\nRTP_MIN_PORT=16384\nRTP_MAX_PORT=32768\n")
	for _, want := range []string{"portrange 16384-32768", "udp[9] >= 200", "udp[9] <= 204", "(udp[8] & 0xc0) = 0x80", "port 5060 or port 5080"} {
		if !strings.Contains(out, want) {
			t.Errorf("BPF lacks %q:\n%s", want, out)
		}
	}
	// RTP media itself must not match: no bare RTP port range clause.
	if strings.Contains(out, "or portrange") || strings.Contains(out, "(portrange") {
		t.Errorf("BPF captures the whole RTP range:\n%s", out)
	}
}

func TestRenderBPFRTCPCanBeDisabledAndPeersApply(t *testing.T) {
	out := render(t, "SIP_PORTS=\"5060\"\nCAPTURE_RTCP=false\n")
	if strings.Contains(out, "portrange") {
		t.Errorf("CAPTURE_RTCP=false still captures RTCP:\n%s", out)
	}
	out = render(t, "SIP_PORTS=\"5060\"\nTRUNK_PEERS=\"10.0.0.1\"\n")
	if !strings.Contains(out, "udp[9] <= 204) and (host 10.0.0.1)") {
		t.Errorf("RTCP not restricted to trunk peers:\n%s", out)
	}
}
