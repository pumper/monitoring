package normalize

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/esl"
	"github.com/pumper/monitoring/internal/event"
)

// TestLiveFixtureIdentity replays the sanitized events captured from the
// live FreeSWITCH 1.11.4 dev stack and checks the identity rules on real data,
// including the B-leg whose call_uuid flips back to its own uuid at hangup.
func TestLiveFixtureIdentity(t *testing.T) {
	f, err := os.Open("../../tests/fixtures/esl/live_calls.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := New(Config{NodeID: "dev"})
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	callOf := map[string]string{}
	roles := map[string]string{}
	parents := map[string]string{}
	hc := 0
	for sc.Scan() {
		var h map[string]string
		if err := json.Unmarshal(sc.Bytes(), &h); err != nil {
			t.Fatal(err)
		}
		out, ok := n.Normalize(&esl.Event{Headers: h}, time.Now())
		if !ok {
			continue
		}
		if err := out.Validate(time.Now().Add(time.Hour * 24 * 365 * 5)); err != nil {
			t.Fatalf("%s %s: %v", out.EventType, out.LegID, err)
		}
		if out.Kind != event.KindLifecycle {
			continue
		}
		if c, ok := callOf[out.LegID]; ok && c != out.CallID {
			t.Fatalf("leg %s changed call_id %s -> %s on %s", out.LegID, c, out.CallID, out.EventType)
		}
		callOf[out.LegID] = out.CallID
		if r, ok := roles[out.LegID]; ok && r != out.LegRole {
			t.Fatalf("leg %s role %s -> %s on %s", out.LegID, r, out.LegRole, out.EventType)
		}
		roles[out.LegID] = out.LegRole
		if out.ParentLegID != "" {
			parents[out.LegID] = out.ParentLegID
		}
		if out.EventType == "CHANNEL_HANGUP_COMPLETE" {
			hc++
			var d map[string]any
			_ = json.Unmarshal(out.Data, &d)
			if d["hangup_cause"] == nil || d["sip_call_id"] == nil {
				t.Fatalf("missing fields %v", d)
			}
			if d["bypass_media"] == true && d["rtp_in_packet_count"] != nil {
				t.Fatal("bypassed leg with RTP stats")
			}
		}
	}
	if hc != 10 {
		t.Fatalf("HANGUP_COMPLETE %d", hc)
	}
	// B-legs share the call_id of their parent.
	for leg, p := range parents {
		if callOf[leg] != callOf[p] {
			t.Fatalf("B-leg %s call %s parent call %s", leg, callOf[leg], callOf[p])
		}
		if roles[leg] != event.RoleB {
			t.Fatalf("leg with parent has role %s", roles[leg])
		}
	}
	if len(parents) < 4 {
		t.Fatalf("only %d parent links", len(parents))
	}
}
