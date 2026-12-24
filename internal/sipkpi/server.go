package sipkpi

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Server receives HEP on UDP and TCP and feeds the collector through a
// bounded queue (drops counted, never blocks the socket).
type Server struct {
	C        *Collector
	TLS      *tls.Config    // used by the TLS listener
	Allow    []netip.Prefix // HEP sender allowlist (empty = any; the firewall is the primary control)
	Log      *slog.Logger
	QueueLen int
	q        chan *Packet
	wg       sync.WaitGroup
}

func (s *Server) allowed(a netip.Addr) bool {
	if len(s.Allow) == 0 {
		return true
	}
	a = a.Unmap()
	for _, p := range s.Allow {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (s *Server) enqueue(listener string, p *Packet) {
	select {
	case s.q <- p:
		s.C.m.HEPPackets.WithLabelValues(listener, "ok").Inc()
	default:
		s.C.m.dropped.WithLabelValues("queue_full").Inc()
	}
}

// Run serves until ctx is done (UDP and plain TCP; see RunWithTLS).
func (s *Server) Run(ctx context.Context, udpAddr, tcpAddr string) error {
	return s.RunWithTLS(ctx, udpAddr, tcpAddr, "")
}

// RunWithTLS also serves HEP over TLS on tlsAddr (s.TLS must be set).
func (s *Server) RunWithTLS(ctx context.Context, udpAddr, tcpAddr, tlsAddr string) error {
	if s.QueueLen == 0 {
		s.QueueLen = 65536
	}
	s.q = make(chan *Packet, s.QueueLen)
	for i := 0; i < 2; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for p := range s.q {
				s.C.Ingest(p)
			}
		}()
	}
	var lwg sync.WaitGroup
	errc := make(chan error, 2)
	if udpAddr != "" {
		pc, err := net.ListenPacket("udp", udpAddr)
		if err != nil {
			return err
		}
		if uc, ok := pc.(*net.UDPConn); ok {
			_ = uc.SetReadBuffer(8 << 20)
		}
		context.AfterFunc(ctx, func() { pc.Close() })
		lwg.Add(1)
		go func() {
			defer lwg.Done()
			buf := make([]byte, 65535)
			for {
				n, from, err := pc.ReadFrom(buf)
				if err != nil {
					if ctx.Err() == nil {
						errc <- err
					}
					return
				}
				ua, _ := from.(*net.UDPAddr)
				if ua == nil || !s.allowed(ua.AddrPort().Addr()) {
					s.C.m.HEPPackets.WithLabelValues("udp", "denied").Inc()
					continue
				}
				b := append([]byte(nil), buf[:n]...)
				p, _, err := DecodeHEP3(b)
				if err != nil {
					s.C.m.HEPPackets.WithLabelValues("udp", "invalid").Inc()
					continue
				}
				s.enqueue("udp", p)
			}
		}()
	}
	type listener struct {
		name string
		ln   net.Listener
	}
	var lns []listener
	if tcpAddr != "" {
		ln, err := net.Listen("tcp", tcpAddr)
		if err != nil {
			return err
		}
		lns = append(lns, listener{"tcp", ln})
	}
	if tlsAddr != "" {
		if s.TLS == nil {
			return errors.New("sip-kpi: TLS listener without certificate")
		}
		ln, err := tls.Listen("tcp", tlsAddr, s.TLS)
		if err != nil {
			return err
		}
		lns = append(lns, listener{"tls", ln})
	}
	for _, l := range lns {
		ln, name := l.ln, l.name
		context.AfterFunc(ctx, func() { ln.Close() })
		lwg.Add(1)
		go func() {
			defer lwg.Done()
			var cwg sync.WaitGroup
			defer cwg.Wait()
			for {
				c, err := ln.Accept()
				if err != nil {
					if ctx.Err() == nil {
						errc <- err
					}
					return
				}
				ta, _ := c.RemoteAddr().(*net.TCPAddr)
				if ta == nil || !s.allowed(ta.AddrPort().Addr()) {
					s.C.m.HEPPackets.WithLabelValues(name, "denied").Inc()
					c.Close()
					continue
				}
				cwg.Add(1)
				go func() {
					defer cwg.Done()
					stop := context.AfterFunc(ctx, func() { c.Close() })
					defer stop()
					s.serveTCP(c, name)
				}()
			}
		}()
	}
	<-ctx.Done()
	lwg.Wait()
	close(s.q)
	s.wg.Wait()
	select {
	case err := <-errc:
		return err
	default:
		return nil
	}
}

// serveTCP reads a stream of HEP3 frames.
func (s *Server) serveTCP(c net.Conn, name string) {
	defer c.Close()
	br := bufio.NewReaderSize(c, 64<<10)
	hdr := make([]byte, 6)
	for {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Minute))
		if _, err := io.ReadFull(br, hdr); err != nil {
			return
		}
		if string(hdr[:4]) != "HEP3" {
			s.C.m.HEPPackets.WithLabelValues(name, "invalid").Inc()
			return
		}
		n := int(binary.BigEndian.Uint16(hdr[4:]))
		if n < 6 {
			return
		}
		b := make([]byte, n)
		copy(b, hdr)
		if _, err := io.ReadFull(br, b[6:]); err != nil {
			return
		}
		p, _, err := DecodeHEP3(b)
		if err != nil {
			s.C.m.HEPPackets.WithLabelValues(name, "invalid").Inc()
			continue
		}
		s.enqueue(name, p)
	}
}

// TopNWriter periodically flushes Top-N tables into PostgreSQL (short
// retention). Only source IPs, categories and counts are stored.
type TopNWriter struct {
	C    *Collector
	Pool *pgxpool.Pool
	Node string
	Log  *slog.Logger
}

// Run flushes every collector window.
func (w *TopNWriter) Run(ctx context.Context) {
	t := time.NewTicker(w.C.cfg.Window)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := w.Write(ctx, now.UTC()); err != nil && !errors.Is(err, context.Canceled) {
				w.C.m.dropped.WithLabelValues("topn_write_failed").Inc()
				w.Log.Warn("top-n write", "err", err.Error())
			}
		}
	}
}

// Write flushes once.
func (w *TopNWriter) Write(ctx context.Context, now time.Time) error {
	es := w.C.Flush(now)
	start := now.Truncate(w.C.cfg.Window).Add(-w.C.cfg.Window)
	if err := WriteKPIWindow(ctx, w.Pool, w.Node, start, w.C.cfg.Window, w.C.FlushKPI()); err != nil {
		return err
	}
	if err := WriteRTT(ctx, w.Pool, w.Node, start, w.C.FlushRTT(now)); err != nil {
		return err
	}
	if len(es) == 0 || w.Pool == nil {
		return nil
	}
	win := int(w.C.cfg.Window / time.Second)
	b := &pgx.Batch{}
	for _, e := range es {
		b.Queue(`INSERT INTO sip_sources (window_start, window_len, node_id, source_ip, category, count) VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (window_start, window_len, node_id, category, source_ip) DO UPDATE SET count = sip_sources.count + EXCLUDED.count`,
			start, win, w.Node, e.Source.String(), e.Category, e.Count)
	}
	return w.Pool.SendBatch(ctx, b).Close()
}
