// Package siptrace writes a hand-built synthetic SIP trace as a pcap file
// (test fixture for the HEP flow test). Test-only; not a traffic generator:
// it only writes a file that heplify reads with -rf.
package siptrace

import (
	"encoding/binary"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"
)

// Message is one UDP SIP datagram.
type Message struct {
	At       time.Time
	Src, Dst netip.AddrPort
	Payload  []byte
}

// Addresses used by the trace.
var (
	PBX     = netip.MustParseAddrPort("192.0.2.10:5080")
	Carrier = netip.MustParseAddrPort("203.0.113.10:5060")
	Phone   = netip.MustParseAddrPort("198.51.100.50:5060")
)

func sip(first, callID, branch string, cseq int, meth string, extra ...string) []byte {
	h := []string{first,
		"Via: SIP/2.0/UDP 10.0.0.1:5060;branch=" + branch,
		"From: <sip:1000@example.invalid>;tag=f" + callID,
		"To: <sip:2000@example.invalid>",
		"Call-ID: " + callID,
		fmt.Sprintf("CSeq: %d %s", cseq, meth),
		"Max-Forwards: 70",
		"User-Agent: siptrace-fixture"}
	h = append(h, extra...)
	// Pad to a realistic size (~600 bytes) without a body.
	pad := "X-Pad: " + strings.Repeat("p", 300)
	h = append(h, pad)
	return []byte(strings.Join(h, "\r\n") + "\r\nContent-Length: 0\r\n\r\n")
}

// Counts of the trace by method (requests and responses carry the CSeq method).
type Counts map[string]int

// Build returns the trace: N calls (INVITE/100/180/200/ACK/BYE/200), one
// REFER/202, and per call: OPTIONS/200, REGISTER/401/REGISTER/200,
// SUBSCRIBE/200, NOTIFY/200, plus double-CRLF keepalives.
func Build(start time.Time, calls int) ([]Message, Counts) {
	var out []Message
	c := Counts{}
	t := start
	add := func(src, dst netip.AddrPort, meth string, b []byte) {
		t = t.Add(time.Millisecond)
		out = append(out, Message{At: t, Src: src, Dst: dst, Payload: b})
		if meth != "" {
			c[meth]++
		}
	}
	for i := 0; i < calls; i++ {
		id := fmt.Sprintf("trace-call-%d@fixture", i)
		b := fmt.Sprintf("z9hG4bKinv%d", i)
		add(Carrier, PBX, "INVITE", sip("INVITE sip:2000@192.0.2.10 SIP/2.0", id, b, 1, "INVITE"))
		add(PBX, Carrier, "INVITE", sip("SIP/2.0 100 Trying", id, b, 1, "INVITE"))
		add(PBX, Carrier, "INVITE", sip("SIP/2.0 180 Ringing", id, b, 1, "INVITE"))
		add(PBX, Carrier, "INVITE", sip("SIP/2.0 200 OK", id, b, 1, "INVITE"))
		add(Carrier, PBX, "ACK", sip("ACK sip:2000@192.0.2.10 SIP/2.0", id, b+"ack", 1, "ACK"))
		bb := fmt.Sprintf("z9hG4bKbye%d", i)
		add(Carrier, PBX, "BYE", sip("BYE sip:2000@192.0.2.10 SIP/2.0", id, bb, 2, "BYE"))
		add(PBX, Carrier, "BYE", sip("SIP/2.0 200 OK", id, bb, 2, "BYE"))
		ob := fmt.Sprintf("z9hG4bKopt%d", i)
		oid := fmt.Sprintf("trace-opt-%d@fixture", i)
		add(PBX, Carrier, "OPTIONS", sip("OPTIONS sip:203.0.113.10 SIP/2.0", oid, ob, 1, "OPTIONS"))
		add(Carrier, PBX, "OPTIONS", sip("SIP/2.0 200 OK", oid, ob, 1, "OPTIONS"))
		rid := fmt.Sprintf("trace-reg-%d@fixture", i)
		add(Phone, PBX, "REGISTER", sip("REGISTER sip:192.0.2.10 SIP/2.0", rid, fmt.Sprintf("z9hG4bKr1%d", i), 1, "REGISTER"))
		add(PBX, Phone, "REGISTER", sip("SIP/2.0 401 Unauthorized", rid, fmt.Sprintf("z9hG4bKr1%d", i), 1, "REGISTER",
			`WWW-Authenticate: Digest realm="x", nonce="n"`))
		add(Phone, PBX, "REGISTER", sip("REGISTER sip:192.0.2.10 SIP/2.0", rid, fmt.Sprintf("z9hG4bKr2%d", i), 2, "REGISTER",
			`Authorization: Digest username="1001", realm="x", nonce="n", response="FIXTURESECRET"`))
		add(PBX, Phone, "REGISTER", sip("SIP/2.0 200 OK", rid, fmt.Sprintf("z9hG4bKr2%d", i), 2, "REGISTER"))
		sid := fmt.Sprintf("trace-sub-%d@fixture", i)
		add(Phone, PBX, "SUBSCRIBE", sip("SUBSCRIBE sip:1002@192.0.2.10 SIP/2.0", sid, fmt.Sprintf("z9hG4bKs%d", i), 1, "SUBSCRIBE", "Event: dialog"))
		add(PBX, Phone, "SUBSCRIBE", sip("SIP/2.0 200 OK", sid, fmt.Sprintf("z9hG4bKs%d", i), 1, "SUBSCRIBE"))
		add(PBX, Phone, "NOTIFY", sip("NOTIFY sip:1001@198.51.100.50 SIP/2.0", sid, fmt.Sprintf("z9hG4bKn%d", i), 2, "NOTIFY", "Event: dialog"))
		add(Phone, PBX, "NOTIFY", sip("SIP/2.0 200 OK", sid, fmt.Sprintf("z9hG4bKn%d", i), 2, "NOTIFY"))
		add(Phone, PBX, "", []byte("\r\n\r\n"))
	}
	rid := "trace-refer@fixture"
	add(Carrier, PBX, "REFER", sip("REFER sip:2000@192.0.2.10 SIP/2.0", rid, "z9hG4bKref", 3, "REFER", "Refer-To: <sip:3000@example.invalid>"))
	add(PBX, Carrier, "REFER", sip("SIP/2.0 202 Accepted", rid, "z9hG4bKref", 3, "REFER"))
	return out, c
}

// WritePcap writes messages as Ethernet/IPv4/UDP frames (pcap, LINKTYPE_ETHERNET).
func WritePcap(w io.Writer, msgs []Message) error {
	hdr := make([]byte, 24)
	binary.LittleEndian.PutUint32(hdr[0:], 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(hdr[4:], 2)
	binary.LittleEndian.PutUint16(hdr[6:], 4)
	binary.LittleEndian.PutUint32(hdr[16:], 65535)
	binary.LittleEndian.PutUint32(hdr[20:], 1)
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	for _, m := range msgs {
		frame := ethIPv4UDP(m)
		rec := make([]byte, 16)
		binary.LittleEndian.PutUint32(rec[0:], uint32(m.At.Unix()))
		binary.LittleEndian.PutUint32(rec[4:], uint32(m.At.Nanosecond()/1000))
		binary.LittleEndian.PutUint32(rec[8:], uint32(len(frame)))
		binary.LittleEndian.PutUint32(rec[12:], uint32(len(frame)))
		if _, err := w.Write(append(rec, frame...)); err != nil {
			return err
		}
	}
	return nil
}

func ethIPv4UDP(m Message) []byte {
	eth := []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0, 0x66, 0x77, 0x88, 0x99, 0xaa, 0x08, 0x00}
	udpLen := 8 + len(m.Payload)
	ip := make([]byte, 20)
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(20+udpLen))
	ip[8] = 64
	ip[9] = 17
	s, d := m.Src.Addr().As4(), m.Dst.Addr().As4()
	copy(ip[12:], s[:])
	copy(ip[16:], d[:])
	var sum uint32
	for i := 0; i < 20; i += 2 {
		sum += uint32(binary.BigEndian.Uint16(ip[i:]))
	}
	for sum > 0xffff {
		sum = (sum >> 16) + (sum & 0xffff)
	}
	binary.BigEndian.PutUint16(ip[10:], ^uint16(sum))
	udp := make([]byte, 8)
	binary.BigEndian.PutUint16(udp[0:], m.Src.Port())
	binary.BigEndian.PutUint16(udp[2:], m.Dst.Port())
	binary.BigEndian.PutUint16(udp[4:], uint16(udpLen))
	out := append(eth, ip...)
	out = append(out, udp...)
	return append(out, m.Payload...)
}
