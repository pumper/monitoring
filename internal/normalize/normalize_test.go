package normalize

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/esl"
	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

func evOf(h map[string]string) *esl.Event { return &esl.Event{Headers: h} }

func TestEventIDDeterministic(t *testing.T) {
	a := EventID("core", "u1", "CHANNEL_CREATE", "5", "100")
	if a != EventID("core", "u1", "CHANNEL_CREATE", "5", "100") {
		t.Fatal("not deterministic")
	}
	// Event-Sequence restarts after FreeSWITCH restart; core uuid differs.
	if a == EventID("core2", "u1", "CHANNEL_CREATE", "5", "100") {
		t.Fatal("core uuid ignored")
	}
	if EventID("a", "bc", "", "", "") == EventID("ab", "c", "", "", "") {
		t.Fatal("ambiguous concatenation")
	}
}

func TestIdentityRules(t *testing.T) {
	n := New(Config{NodeID: "n1"})
	g := synth.NewGen(1)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	evs := g.Events(&synth.Call{Start: start, DCreate: 30 * time.Millisecond, SRD: time.Second, RingTime: 3 * time.Second,
		Hold: 10 * time.Second, Outcome: synth.Answered, InGateway: "gwA", OutGateway: "gwB", Destination: "0912000"})
	var aLeg, bLeg string
	for _, e := range evs {
		out, ok := n.Normalize(evOf(e.Headers), e.At)
		if !ok {
			t.Fatalf("dropped %s", e.Headers["Event-Name"])
		}
		if err := out.Validate(start.Add(time.Hour)); err != nil {
			t.Fatalf("%s invalid: %v", out.EventType, err)
		}
		if out.LegID == out.ParentLegID {
			t.Fatal("self reference")
		}
		switch out.LegRole {
		case event.RoleA:
			aLeg = out.LegID
			if out.ParentLegID != "" {
				t.Fatal("A-leg with parent")
			}
		case event.RoleB:
			bLeg = out.LegID
			if out.ParentLegID != aLeg {
				t.Fatalf("B parent %q want %q", out.ParentLegID, aLeg)
			}
		default:
			t.Fatalf("unexpected role %q", out.LegRole)
		}
		if out.CallID != aLeg {
			t.Fatalf("call_id %q want shared %q", out.CallID, aLeg)
		}
		if !out.OccurredAt.Equal(e.At.Truncate(time.Microsecond)) {
			t.Fatalf("occurred_at %v want %v", out.OccurredAt, e.At)
		}
	}
	if aLeg == "" || bLeg == "" || aLeg == bLeg {
		t.Fatal("legs not distinguished")
	}
}

func TestUnknownRoleAndUnvalidatedParent(t *testing.T) {
	n := New(Config{NodeID: "n1"})
	// Outbound leg without originator: role unknown (originate from API, not guessed).
	out, _ := n.Normalize(evOf(map[string]string{"Event-Name": "CHANNEL_CREATE", "Unique-ID": "x1",
		"Call-Direction": "outbound", "Event-Date-Timestamp": "1700000000000000"}), time.Now())
	if out.LegRole != event.RoleUnknown {
		t.Fatalf("role %q", out.LegRole)
	}
	// B-leg naming an unknown originator: role b_leg, but parent NOT set.
	out, _ = n.Normalize(evOf(map[string]string{"Event-Name": "CHANNEL_CREATE", "Unique-ID": "x2",
		"variable_originator": "never-seen", "Call-Direction": "outbound", "Event-Date-Timestamp": "1700000000000000"}), time.Now())
	if out.LegRole != event.RoleB || out.ParentLegID != "" {
		t.Fatalf("role %q parent %q", out.LegRole, out.ParentLegID)
	}
	// Self-named originator (A-leg may name itself): not a B-leg.
	out, _ = n.Normalize(evOf(map[string]string{"Event-Name": "CHANNEL_CREATE", "Unique-ID": "x3",
		"variable_originator": "x3", "Call-Direction": "inbound", "Event-Date-Timestamp": "1700000000000000"}), time.Now())
	if out.LegRole != event.RoleA || out.ParentLegID != "" {
		t.Fatalf("self originator: role %q parent %q", out.LegRole, out.ParentLegID)
	}
}

func TestCallIDStickyAcrossCallUUIDRewrite(t *testing.T) {
	n := New(Config{NodeID: "n1"})
	h := map[string]string{"Event-Name": "CHANNEL_CREATE", "Unique-ID": "a", "Call-Direction": "inbound",
		"variable_call_uuid": "a", "Event-Date-Timestamp": "1700000000000000"}
	n.Normalize(evOf(h), time.Now())
	h2 := map[string]string{"Event-Name": "CHANNEL_HANGUP_COMPLETE", "Unique-ID": "a", "Call-Direction": "inbound",
		"variable_call_uuid": "zzz", "Event-Date-Timestamp": "1700000001000000"}
	out, _ := n.Normalize(evOf(h2), time.Now())
	if out.CallID != "a" {
		t.Fatalf("call_id changed to %q", out.CallID)
	}
}

func TestWhitelistAndCap(t *testing.T) {
	n := New(Config{NodeID: "n1"})
	h := map[string]string{"Event-Name": "CHANNEL_HANGUP_COMPLETE", "Unique-ID": "a", "Call-Direction": "inbound",
		"Event-Date-Timestamp": "1700000000000000", "variable_sip_auth_password": "secret", "variable_sip_h_Authorization": "Digest x",
		"variable_hangup_cause": "NORMAL_CLEARING", "variable_sip_term_status": "200", "variable_rtp_audio_in_mos": "4.20",
		"variable_answer_uepoch": "0", "variable_billmsec": "1500", "variable_some_random_var": strings.Repeat("x", 100000)}
	out, ok := n.Normalize(evOf(h), time.Now())
	if !ok {
		t.Fatal("dropped")
	}
	s := string(out.Data)
	for _, bad := range []string{"secret", "Digest", "some_random", "xxxx"} {
		if strings.Contains(s, bad) {
			t.Fatalf("non-whitelisted data leaked: %s", bad)
		}
	}
	var m map[string]any
	_ = json.Unmarshal(out.Data, &m)
	if m["sip_term_status"].(float64) != 200 || m["rtp_in_mos"].(float64) != 4.2 || m["billmsec"].(float64) != 1500 {
		t.Fatalf("%v", m)
	}
	if _, ok := m["answer_us"]; ok {
		t.Fatal("zero timestamp must be null, not 0")
	}
	if len(out.Data) > event.MaxDataBytes {
		t.Fatal("cap")
	}
	// Long whitelisted strings are clipped.
	h["Caller-Destination-Number"] = strings.Repeat("9", 5000)
	out, _ = n.Normalize(evOf(h), time.Now())
	if len(out.Data) > 4000 {
		t.Fatalf("data %d bytes", len(out.Data))
	}
}

func TestTestTrafficTagging(t *testing.T) {
	n := New(Config{NodeID: "n1", TestTrafficVars: []string{"relay_call", "load_test"}})
	base := func(k, v string) map[string]string {
		return map[string]string{"Event-Name": "CHANNEL_CREATE", "Unique-ID": k + v, "Call-Direction": "inbound",
			"Event-Date-Timestamp": "1700000000000000", "variable_" + k: v}
	}
	for _, c := range []struct {
		k, v string
		want bool
	}{{"relay_call", "true", true}, {"load_test", "yes", true}, {"relay_call", "false", false}, {"other", "true", false}} {
		out, _ := n.Normalize(evOf(base(c.k, c.v)), time.Now())
		if out.TestTraffic != c.want {
			t.Errorf("%s=%s: %v", c.k, c.v, out.TestTraffic)
		}
	}
	d := New(Config{NodeID: "n"})
	if d.cfg.TestTrafficVars[0] != "relay_call" {
		t.Fatal("default must be relay_call")
	}
}

func TestIgnoresUnknownEvents(t *testing.T) {
	n := New(Config{NodeID: "n1"})
	if _, ok := n.Normalize(evOf(map[string]string{"Event-Name": "CUSTOM", "Event-Subclass": "sofia::register"}), time.Now()); ok {
		t.Fatal("sofia::register must be ignored")
	}
	if _, ok := n.Normalize(evOf(map[string]string{"Event-Name": "RE_SCHEDULE"}), time.Now()); ok {
		t.Fatal("unknown event must be ignored")
	}
	out, ok := n.Normalize(evOf(map[string]string{"Event-Name": "CUSTOM", "Event-Subclass": "sofia::gateway_state",
		"Gateway": "gw1", "State": "REGED", "Ping-Status": "UP", "Event-Date-Timestamp": "1700000000000000"}), time.Now())
	if !ok || out.EventType != "gateway_state" || !strings.Contains(string(out.Data), `"state":"REGED"`) {
		t.Fatalf("%v %s", ok, out.Data)
	}
}

func TestLegCacheBounded(t *testing.T) {
	n := New(Config{NodeID: "n1", MaxLegs: 100})
	for i := 0; i < 1000; i++ {
		n.Normalize(evOf(map[string]string{"Event-Name": "CHANNEL_CREATE", "Unique-ID": string(rune('a'+i%26)) + strings.Repeat("x", i%50) + string(rune(i)),
			"Event-Date-Timestamp": "1700000000000000"}), time.Now())
	}
	if n.Legs() > 100 {
		t.Fatalf("leg cache %d", n.Legs())
	}
}
