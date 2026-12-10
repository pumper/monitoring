package sipkpi

import (
	"bytes"
	"strconv"
	"strings"
)

// Msg is the header-only view of a SIP message. Credential headers
// (Authorization, Proxy-Authorization, WWW-Authenticate, Proxy-Authenticate)
// are never copied out of the packet buffer.
type Msg struct {
	IsRequest bool
	Method    string // request method, or CSeq method for responses
	Code      int
	CallID    string
	CSeqNum   uint32
	CSeqMeth  string
	Branch    string // top Via branch
	ToTag     bool
	FromTag   string
	Event     string // Event header (NOTIFY/SUBSCRIBE) - first token only
}

// keepalive reports a CRLF keepalive (RFC 5626) or empty payload.
func keepalive(b []byte) bool { return len(bytes.Trim(b, "\r\n \t\x00")) == 0 }

// ParseSIP parses the start line and the few headers needed. It never panics
// and never allocates proportionally to attacker-controlled header counts
// beyond the copied fields (each capped at 256 bytes).
func ParseSIP(b []byte) (*Msg, bool) {
	if len(b) < 12 || keepalive(b) {
		return nil, false
	}
	hdrEnd := bytes.Index(b, []byte("\r\n\r\n"))
	if hdrEnd < 0 {
		hdrEnd = len(b)
	}
	lines := bytes.Split(b[:hdrEnd], []byte("\n"))
	first := strings.TrimRight(string(lines[0]), "\r")
	m := &Msg{}
	if strings.HasPrefix(first, "SIP/2.0 ") {
		if len(first) < 11 {
			return nil, false
		}
		c, err := strconv.Atoi(first[8:11])
		if err != nil || c < 100 || c > 699 {
			return nil, false
		}
		m.Code = c
	} else {
		sp := strings.IndexByte(first, ' ')
		if sp <= 0 || sp > 20 || !strings.HasSuffix(first, "SIP/2.0") {
			return nil, false
		}
		m.IsRequest = true
		m.Method = strings.ToUpper(first[:sp])
		for _, r := range m.Method {
			if r < 'A' || r > 'Z' {
				return nil, false
			}
		}
	}
	gotVia := false
	for _, ln := range lines[1:] {
		ln = bytes.TrimRight(ln, "\r")
		colon := bytes.IndexByte(ln, ':')
		if colon <= 0 {
			continue
		}
		name := strings.ToLower(string(bytes.TrimSpace(ln[:colon])))
		val := bytes.TrimSpace(ln[colon+1:])
		switch name {
		case "authorization", "proxy-authorization", "www-authenticate", "proxy-authenticate":
			continue // never read
		case "call-id", "i":
			m.CallID = clip(string(val))
		case "cseq":
			f := strings.Fields(string(val))
			if len(f) == 2 {
				n, _ := strconv.ParseUint(f[0], 10, 32)
				m.CSeqNum = uint32(n)
				m.CSeqMeth = clip(strings.ToUpper(f[1]))
			}
		case "via", "v":
			if !gotVia {
				gotVia = true
				first := val
				if i := bytes.IndexByte(val, ','); i >= 0 {
					first = val[:i]
				}
				m.Branch = clip(param(string(first), "branch"))
			}
		case "to", "t":
			m.ToTag = param(string(val), "tag") != ""
		case "from", "f":
			m.FromTag = clip(param(string(val), "tag"))
		case "event", "o":
			e := string(val)
			if i := strings.IndexAny(e, ";, "); i >= 0 {
				e = e[:i]
			}
			m.Event = clip(strings.ToLower(e))
		}
	}
	if m.CallID == "" || m.CSeqMeth == "" {
		return nil, false
	}
	if !m.IsRequest {
		m.Method = m.CSeqMeth
	}
	return m, true
}

func clip(s string) string {
	if len(s) > 256 {
		return s[:256]
	}
	return s
}

func param(v, name string) string {
	for _, p := range strings.Split(v, ";")[1:] {
		k, val, _ := strings.Cut(strings.TrimSpace(p), "=")
		if strings.EqualFold(k, name) {
			return strings.Trim(val, "\" >")
		}
	}
	return ""
}

// KnownMethods bounds the method label.
var KnownMethods = map[string]bool{"INVITE": true, "ACK": true, "BYE": true, "CANCEL": true, "OPTIONS": true, "REGISTER": true,
	"PRACK": true, "SUBSCRIBE": true, "NOTIFY": true, "PUBLISH": true, "INFO": true, "REFER": true, "MESSAGE": true, "UPDATE": true}

// MethodLabel returns a bounded label value.
func MethodLabel(m string) string {
	if KnownMethods[m] {
		return m
	}
	return "OTHER"
}
