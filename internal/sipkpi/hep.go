// Package sipkpi is the sip-kpi collector: it receives a copy of the HEP
// stream from heplify (no storage discard on this path), parses SIP headers
// only and produces transaction KPIs, Top-N source tables and OPTIONS RTT.
// It never stores bodies or credential headers.
package sipkpi

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"time"
)

// HEP3 chunk types (vendor 0) used here.
const (
	chunkIPFamily  = 1
	chunkProto     = 2
	chunkSrcIP4    = 3
	chunkDstIP4    = 4
	chunkSrcIP6    = 5
	chunkDstIP6    = 6
	chunkSrcPort   = 7
	chunkDstPort   = 8
	chunkTsSec     = 9
	chunkTsUsec    = 10
	chunkProtoType = 11
	chunkCaptureID = 12
	chunkPayload   = 15
	chunkNodeName  = 19
	chunkCorrID    = 17
)

// Packet is a decoded HEP3 packet.
type Packet struct {
	Src, Dst  netip.AddrPort
	Transport uint8 // 17 udp, 6 tcp
	Ts        time.Time
	ProtoType uint8 // 1 = SIP
	NodeName  string
	CaptureID uint32
	Payload   []byte
	CorrID    string // heplify correlation id: the SIP Call-ID for RTCP
}

var errNotHEP3 = errors.New("not a HEP3 packet")

// DecodeHEP3 parses one HEP3 frame. The payload slice aliases b.
func DecodeHEP3(b []byte) (*Packet, int, error) {
	if len(b) < 6 || string(b[:4]) != "HEP3" {
		return nil, 0, errNotHEP3
	}
	total := int(binary.BigEndian.Uint16(b[4:6]))
	if total < 6 || total > len(b) {
		return nil, 0, errors.New("HEP3 length out of range")
	}
	p := &Packet{}
	var sip4, dip4, sip6, dip6 []byte
	var sport, dport uint16
	var sec, usec uint32
	for off := 6; off+6 <= total; {
		vendor := binary.BigEndian.Uint16(b[off:])
		typ := binary.BigEndian.Uint16(b[off+2:])
		l := int(binary.BigEndian.Uint16(b[off+4:]))
		if l < 6 || off+l > total {
			return nil, 0, errors.New("HEP3 chunk length out of range")
		}
		v := b[off+6 : off+l]
		off += l
		if vendor != 0 {
			continue
		}
		switch typ {
		case chunkProto:
			if len(v) == 1 {
				p.Transport = v[0]
			}
		case chunkSrcIP4:
			sip4 = v
		case chunkDstIP4:
			dip4 = v
		case chunkSrcIP6:
			sip6 = v
		case chunkDstIP6:
			dip6 = v
		case chunkSrcPort:
			if len(v) == 2 {
				sport = binary.BigEndian.Uint16(v)
			}
		case chunkDstPort:
			if len(v) == 2 {
				dport = binary.BigEndian.Uint16(v)
			}
		case chunkTsSec:
			if len(v) == 4 {
				sec = binary.BigEndian.Uint32(v)
			}
		case chunkTsUsec:
			if len(v) == 4 {
				usec = binary.BigEndian.Uint32(v)
			}
		case chunkProtoType:
			if len(v) == 1 {
				p.ProtoType = v[0]
			}
		case chunkCaptureID:
			if len(v) == 4 {
				p.CaptureID = binary.BigEndian.Uint32(v)
			}
		case chunkNodeName:
			if len(v) <= 64 {
				p.NodeName = string(v)
			}
		case chunkCorrID:
			if len(v) <= 256 {
				p.CorrID = string(v)
			}
		case chunkPayload:
			p.Payload = v
		}
	}
	addr := func(v4, v6 []byte) netip.Addr {
		if len(v4) == 4 {
			return netip.AddrFrom4([4]byte(v4))
		}
		if len(v6) == 16 {
			return netip.AddrFrom16([16]byte(v6))
		}
		return netip.Addr{}
	}
	p.Src = netip.AddrPortFrom(addr(sip4, sip6), sport)
	p.Dst = netip.AddrPortFrom(addr(dip4, dip6), dport)
	p.Ts = time.Unix(int64(sec), int64(usec)*1000).UTC()
	return p, total, nil
}

// EncodeHEP3 builds a HEP3 frame (tests and the synthetic trace sender).
func EncodeHEP3(p *Packet) []byte {
	var body []byte
	chunk := func(t uint16, v []byte) {
		h := make([]byte, 6)
		binary.BigEndian.PutUint16(h[2:], t)
		binary.BigEndian.PutUint16(h[4:], uint16(6+len(v)))
		body = append(body, h...)
		body = append(body, v...)
	}
	u16 := func(x uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, x); return b }
	u32 := func(x uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, x); return b }
	if p.Src.Addr().Is4() {
		chunk(chunkIPFamily, []byte{2})
		s, d := p.Src.Addr().As4(), p.Dst.Addr().As4()
		chunk(chunkProto, []byte{p.Transport})
		chunk(chunkSrcIP4, s[:])
		chunk(chunkDstIP4, d[:])
	} else {
		chunk(chunkIPFamily, []byte{10})
		s, d := p.Src.Addr().As16(), p.Dst.Addr().As16()
		chunk(chunkProto, []byte{p.Transport})
		chunk(chunkSrcIP6, s[:])
		chunk(chunkDstIP6, d[:])
	}
	chunk(chunkSrcPort, u16(p.Src.Port()))
	chunk(chunkDstPort, u16(p.Dst.Port()))
	chunk(chunkTsSec, u32(uint32(p.Ts.Unix())))
	chunk(chunkTsUsec, u32(uint32(p.Ts.Nanosecond()/1000)))
	chunk(chunkProtoType, []byte{p.ProtoType})
	chunk(chunkCaptureID, u32(p.CaptureID))
	if p.NodeName != "" {
		chunk(chunkNodeName, []byte(p.NodeName))
	}
	if p.CorrID != "" {
		chunk(chunkCorrID, []byte(p.CorrID))
	}
	chunk(chunkPayload, p.Payload)
	out := append([]byte("HEP3"), u16(uint16(6+len(body)))...)
	return append(out, body...)
}
