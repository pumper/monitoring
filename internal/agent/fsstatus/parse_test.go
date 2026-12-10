package fsstatus

import (
	"os"
	"testing"
)

func read(t *testing.T, f string) string {
	b, err := os.ReadFile("../../../tests/fixtures/commands/" + f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseStatusFixture(t *testing.T) {
	s := ParseStatus(read(t, "status.txt"))
	if s.MaxSessions == nil || *s.MaxSessions != 10000 || s.SPSLimit == nil || *s.SPSLimit != 600 ||
		s.Sessions == nil || s.SessionsSinceStartup == nil || s.CurIdleCPU == nil {
		t.Fatalf("%+v", s)
	}
	if c := ParseChannelsCount(read(t, "show_channels_count.txt")); c == nil || *c != 0 {
		t.Fatal("channels count")
	}
}

func TestParseSofiaFixtures(t *testing.T) {
	es, err := ParseSofiaXMLStatus(read(t, "sofia_xmlstatus.xml"))
	if err != nil {
		t.Fatal(err)
	}
	var gws, profiles int
	for _, e := range es {
		switch e.Kind {
		case "gateway":
			gws++
		case "profile":
			profiles++
		}
	}
	if gws != 3 || profiles != 3 {
		t.Fatalf("gateways %d profiles %d: %+v", gws, profiles, es)
	}
	g, err := ParseGateway(read(t, "sofia_xmlstatus_gateway.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "Trunk-Carrier1" || g.State != "REGED" || g.Status != "UP" || g.CallsIn == nil || *g.CallsIn != 849 ||
		g.FailedCallsOut == nil || *g.FailedCallsOut != 117 || g.PingTime == nil {
		t.Fatalf("%+v", g)
	}
	p, err := ParseProfile(read(t, "sofia_xmlstatus_profile.xml"))
	if err != nil || p.Name != "internal" || p.CallsIn == nil || *p.CallsIn < 1 {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestParseGarbage(t *testing.T) {
	if _, err := ParseGateway("-ERR no such gateway"); err == nil {
		t.Fatal("expected error")
	}
	s := ParseStatus("garbage")
	if s.Sessions != nil {
		t.Fatal("invented value")
	}
}
