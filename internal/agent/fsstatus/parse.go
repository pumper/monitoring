// Package fsstatus parses the output of the allowlisted read-only FreeSWITCH
// commands (formats verified on FreeSWITCH 1.11.4, fixtures in
// tests/fixtures/commands).
package fsstatus

import (
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Status from "status".
type Status struct {
	SessionsSinceStartup *int64   `json:"sessions_since_startup"`
	Sessions             *int64   `json:"sessions"`
	SessionsPeak         *int64   `json:"sessions_peak"`
	SessionsPeak5m       *int64   `json:"sessions_peak_5min"`
	SPS                  *int64   `json:"sps"`
	SPSLimit             *int64   `json:"sps_limit"`
	SPSPeak              *int64   `json:"sps_peak"`
	SPSPeak5m            *int64   `json:"sps_peak_5min"`
	MaxSessions          *int64   `json:"max_sessions"`
	MinIdleCPU           *float64 `json:"min_idle_cpu"`
	CurIdleCPU           *float64 `json:"idle_cpu"`
}

var (
	reSince = regexp.MustCompile(`(\d+) session\(s\) since startup`)
	reSess  = regexp.MustCompile(`(\d+) session\(s\) - peak (\d+), last 5min (\d+)`)
	reSPS   = regexp.MustCompile(`(\d+) session\(s\) per Sec out of max (\d+), peak (\d+), last 5min (\d+)`)
	reMax   = regexp.MustCompile(`(\d+) session\(s\) max`)
	reIdle  = regexp.MustCompile(`min idle cpu ([\d.]+)/([\d.]+)`)
	reCount = regexp.MustCompile(`(?m)^(\d+) total\.`)
)

func i64(s string) *int64 {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func f64(s string) *float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &v
}

// ParseStatus parses "status".
func ParseStatus(s string) Status {
	var st Status
	if m := reSince.FindStringSubmatch(s); m != nil {
		st.SessionsSinceStartup = i64(m[1])
	}
	if m := reSess.FindStringSubmatch(s); m != nil {
		st.Sessions, st.SessionsPeak, st.SessionsPeak5m = i64(m[1]), i64(m[2]), i64(m[3])
	}
	if m := reSPS.FindStringSubmatch(s); m != nil {
		st.SPS, st.SPSLimit, st.SPSPeak, st.SPSPeak5m = i64(m[1]), i64(m[2]), i64(m[3]), i64(m[4])
	}
	if m := reMax.FindStringSubmatch(s); m != nil {
		st.MaxSessions = i64(m[1])
	}
	if m := reIdle.FindStringSubmatch(s); m != nil {
		st.MinIdleCPU, st.CurIdleCPU = f64(m[1]), f64(m[2])
	}
	return st
}

// ParseChannelsCount parses "show channels count".
func ParseChannelsCount(s string) *int64 {
	if m := reCount.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return i64(m[1])
	}
	return nil
}

// Entry of "sofia xmlstatus".
type Entry struct {
	Kind  string `json:"kind"` // profile, gateway, alias
	Name  string `json:"name"`
	State string `json:"state"`
}

type xmlEntry struct {
	XMLName xml.Name
	Name    string `xml:"name"`
	Type    string `xml:"type"`
	State   string `xml:"state"`
}

func decoder(s string) *xml.Decoder {
	// FreeSWITCH declares ISO-8859-1; convert to UTF-8 up front, then accept
	// the label as-is.
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteRune(rune(s[i]))
	}
	d := xml.NewDecoder(strings.NewReader(b.String()))
	d.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		switch strings.ToLower(label) {
		case "iso-8859-1", "latin1", "us-ascii", "utf-8":
			return in, nil
		}
		return nil, fmt.Errorf("fsstatus: unsupported charset %q", label)
	}
	return d
}

// ParseSofiaXMLStatus parses "sofia xmlstatus".
func ParseSofiaXMLStatus(s string) ([]Entry, error) {
	var root struct {
		Items []xmlEntry `xml:",any"`
	}
	if err := decoder(s).Decode(&root); err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(root.Items))
	for _, it := range root.Items {
		out = append(out, Entry{Kind: it.XMLName.Local, Name: it.Name, State: it.State})
	}
	return out, nil
}

// Gateway from "sofia xmlstatus gateway <name>". Credentials (password,
// username) are deliberately not decoded.
type Gateway struct {
	Name           string   `xml:"name" json:"name"`
	Profile        string   `xml:"profile" json:"profile"`
	State          string   `xml:"state" json:"state"`   // registration state: REGED, NOREG, FAILED, TRYING, ...
	Status         string   `xml:"status" json:"status"` // UP / DOWN (OPTIONS ping)
	PingTime       *float64 `xml:"pingtime" json:"ping_time_ms"`
	UptimeUsec     *int64   `xml:"uptime-usec" json:"uptime_usec"`
	CallsIn        *int64   `xml:"calls-in" json:"calls_in"`
	CallsOut       *int64   `xml:"calls-out" json:"calls_out"`
	FailedCallsIn  *int64   `xml:"failed-calls-in" json:"failed_calls_in"`
	FailedCallsOut *int64   `xml:"failed-calls-out" json:"failed_calls_out"`
	Freq           *int64   `xml:"freq" json:"register_freq"`
	PingFreq       *int64   `xml:"pingfreq" json:"ping_freq"`
}

// ParseGateway parses one gateway.
func ParseGateway(s string) (*Gateway, error) {
	var g Gateway
	if err := decoder(s).Decode(&g); err != nil {
		return nil, err
	}
	return &g, nil
}

// Profile counters from "sofia xmlstatus profile <name>".
type Profile struct {
	Name           string `json:"name"`
	CallsIn        *int64 `json:"calls_in"`
	CallsOut       *int64 `json:"calls_out"`
	FailedCallsIn  *int64 `json:"failed_calls_in"`
	FailedCallsOut *int64 `json:"failed_calls_out"`
	Registrations  *int64 `json:"registrations"`
	BindURL        string `json:"bind_url"`
}

// ParseProfile parses profile info.
func ParseProfile(s string) (*Profile, error) {
	var root struct {
		Info struct {
			Name           string `xml:"name"`
			BindURL        string `xml:"bind-url"`
			CallsIn        *int64 `xml:"calls-in"`
			CallsOut       *int64 `xml:"calls-out"`
			FailedCallsIn  *int64 `xml:"failed-calls-in"`
			FailedCallsOut *int64 `xml:"failed-calls-out"`
			Registrations  *int64 `xml:"registrations"`
		} `xml:"profile-info"`
	}
	if err := decoder(s).Decode(&root); err != nil {
		return nil, err
	}
	i := root.Info
	return &Profile{Name: i.Name, BindURL: i.BindURL, CallsIn: i.CallsIn, CallsOut: i.CallsOut,
		FailedCallsIn: i.FailedCallsIn, FailedCallsOut: i.FailedCallsOut, Registrations: i.Registrations}, nil
}
