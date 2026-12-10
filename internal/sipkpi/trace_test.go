package sipkpi

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// Synthetic SIP trace helpers (test only).

var (
	pbxAddr     = netip.MustParseAddrPort("192.0.2.10:5080")
	carrierAddr = netip.MustParseAddrPort("203.0.113.10:5060")
	phoneAddr   = netip.MustParseAddrPort("198.51.100.50:5060")
	scanner     = netip.MustParseAddrPort("100.64.0.66:5070")
)

func sipMsg(first, callID, branch string, cseq int, meth string, toTag bool, extra ...string) []byte {
	to := "<sip:1000@x>"
	if toTag {
		to += ";tag=tt"
	}
	h := []string{first,
		"Via: SIP/2.0/UDP 1.2.3.4:5060;branch=" + branch + ";rport",
		"Via: SIP/2.0/UDP 9.9.9.9:5060;branch=z9hG4bKother",
		"From: <sip:a@x>;tag=ff",
		"To: " + to,
		"Call-ID: " + callID,
		fmt.Sprintf("CSeq: %d %s", cseq, meth),
		"Max-Forwards: 70"}
	h = append(h, extra...)
	return []byte(strings.Join(h, "\r\n") + "\r\nContent-Length: 0\r\n\r\n")
}

func req(meth, callID, branch string, cseq int, toTag bool, extra ...string) []byte {
	return sipMsg(meth+" sip:1000@x SIP/2.0", callID, branch, cseq, meth, toTag, extra...)
}

func resp(code int, meth, callID, branch string, cseq int, toTag bool, extra ...string) []byte {
	return sipMsg(fmt.Sprintf("SIP/2.0 %d X", code), callID, branch, cseq, meth, toTag, extra...)
}

func pkt(src, dst netip.AddrPort, at time.Time, payload []byte) *Packet {
	return &Packet{Src: src, Dst: dst, Transport: 17, Ts: at, ProtoType: 1, Payload: payload}
}
