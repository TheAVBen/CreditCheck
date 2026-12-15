package udptest

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/soundcredit/netcheck/internal/proto"
	"github.com/soundcredit/netcheck/internal/stats"
)

const sockBuf = 8 << 20

// agentSock is one connected UDP socket from the agent to a server port.
type agentSock struct {
	conn  *net.UDPConn
	acked chan struct{}
	once  sync.Once
}

func dialAgentSock(host string, port int, dscp int) (*agentSock, error) {
	raddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	c, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return nil, err
	}
	_ = c.SetReadBuffer(sockBuf)
	_ = c.SetWriteBuffer(sockBuf)
	_ = EnableRxTimestamps(c)
	_ = SetDSCP(c, dscp)
	return &agentSock{conn: c, acked: make(chan struct{})}, nil
}

// handshake sends HELLO until the server acknowledges, so the server learns
// the agent's (possibly NATed) source address for the return stream.
func (a *agentSock) handshake(session uint32, stream uint16, timeout time.Duration) error {
	buf := make([]byte, 64)
	h := proto.Header{Type: proto.TypeHello, Stream: stream, Session: session}
	deadline := time.After(timeout)
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		h.SendNs = time.Now().UnixNano()
		h.Marshal(buf)
		_, _ = a.conn.Write(buf)
		select {
		case <-a.acked:
			return nil
		case <-deadline:
			return fmt.Errorf("no UDP reply from server port %s within %s (firewall, or server UDP port not published?)", a.conn.RemoteAddr(), timeout)
		case <-t.C:
		}
	}
}

// RunAgentStage executes one stage from the agent side. host is the server's
// address for UDP. report is called once a second with live numbers.
func RunAgentStage(spec StageSpec, host string, stop <-chan struct{}, report func(AgentInterval)) AgentStageResult {
	res := AgentStageResult{Session: spec.Session, KernelTS: KernelTimestamps}
	dur := time.Duration(spec.DurationMs) * time.Millisecond

	load, err := dialAgentSock(host, spec.LoadPort, 0)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer load.conn.Close()
	var timing *agentSock
	if spec.Dante {
		timing, err = dialAgentSock(host, spec.TimingPort, 46)
		if err != nil {
			res.Error = err.Error()
			return res
		}
		defer timing.conn.Close()
	}

	// Accumulators exist before the handshake so early packets are counted.
	startNs := time.Now().UnixNano()
	downRx := stats.NewStreamRx(startNs, false)
	danteRx := stats.NewStreamRx(startNs, true)
	rtt := stats.NewRTTRx(startNs)

	reader := func(s *agentSock, isTiming bool) {
		b := make([]byte, 65536)
		oob := make([]byte, 128)
		for {
			n, _, rts, err := ReadTS(s.conn, b, oob)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					continue
				}
				// Closed socket ends the reader; ICMP port-unreachable on a
				// connected socket shows up as a read error too, keep going.
				if errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			h, err := proto.Parse(b[:n])
			if err != nil || h.Session != spec.Session {
				continue
			}
			switch h.Type {
			case proto.TypeHelloAck:
				s.once.Do(func() { close(s.acked) })
			case proto.TypeProbeReply:
				rtt.Add(h.Seq, rts-h.SendNs)
			case proto.TypeLoad:
				if isTiming && h.Stream == proto.StreamDanteDown {
					danteRx.Add(h.Seq, h.SendNs, rts, n+proto.IPUDPOverhead)
				} else if !isTiming && h.Stream == proto.StreamDown {
					downRx.Add(h.Seq, h.SendNs, rts, n+proto.IPUDPOverhead)
				}
			}
		}
	}
	go reader(load, false)
	if timing != nil {
		go reader(timing, true)
	}

	if err := load.handshake(spec.Session, proto.StreamUp, 5*time.Second); err != nil {
		res.Error = err.Error()
		return res
	}
	if timing != nil {
		if err := timing.handshake(spec.Session, proto.StreamDanteUp, 5*time.Second); err != nil {
			res.Error = "timing port: " + err.Error()
			return res
		}
	}

	start := time.Now()

	var wg sync.WaitGroup
	up := &Sender{Conn: load.conn, Session: spec.Session, Stream: proto.StreamUp, IPSize: spec.PacketSize, RateBps: spec.UpBps}
	if spec.UpBps > 0 {
		wg.Add(1)
		go func() { defer wg.Done(); up.Run(dur, stop) }()
	}
	var dup *Sender
	if timing != nil {
		dup = &Sender{Conn: timing.conn, Session: spec.Session, Stream: proto.StreamDanteUp, IPSize: spec.DantePacketSize,
			Interval: time.Duration(spec.DanteIntervalUs) * time.Microsecond, Precise: true}
		wg.Add(1)
		go func() { defer wg.Done(); dup.Run(dur, stop) }()
	}
	// RTT probes on the load socket so they share the loaded path and queues.
	wg.Add(1)
	go func() {
		defer wg.Done()
		pi := time.Duration(spec.ProbeIntervalMs) * time.Millisecond
		if pi <= 0 {
			pi = 20 * time.Millisecond
		}
		buf := make([]byte, 64)
		h := proto.Header{Type: proto.TypeProbe, Stream: proto.StreamProbe, Session: spec.Session}
		t := time.NewTicker(pi)
		defer t.Stop()
		end := time.After(dur)
		for seq := uint64(0); ; seq++ {
			h.Seq = seq
			h.SendNs = time.Now().UnixNano()
			h.Marshal(buf)
			if _, err := load.conn.Write(buf); err == nil {
				rtt.MarkSent()
			}
			select {
			case <-t.C:
			case <-end:
				return
			case <-stop:
				return
			}
		}
	}()

	// live reporting
	repDone := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-repDone:
				return
			case <-t.C:
				now := time.Now().UnixNano()
				iv := AgentInterval{Session: spec.Session, RTT: rtt.Snapshot(now)}
				if spec.DownBps > 0 {
					d := downRx.Snapshot(now)
					iv.Down = &d
				}
				if timing != nil {
					d := danteRx.Snapshot(now)
					iv.DanteDown = &d
				}
				if report != nil {
					report(iv)
				}
			}
		}
	}()

	wg.Wait()
	select {
	case <-stop:
	case <-time.After(GraceMs * time.Millisecond):
	}
	close(repDone)

	actual := time.Since(start) - GraceMs*time.Millisecond
	if actual > dur || actual <= 0 {
		actual = dur
	}
	res.UpSent = up.Sent()
	res.UpSentMbps = up.SentMbps(actual)
	if spec.DownBps > 0 {
		r := downRx.Result(0, actual.Seconds(), 0)
		res.Down = &r
	}
	if dup != nil {
		res.DanteUpSent = dup.Sent()
		res.DanteUpSentMbps = dup.SentMbps(actual)
		r := danteRx.Result(0, actual.Seconds(), 0)
		res.DanteDown = &r
	}
	res.RTT = rtt.Result()
	return res
}
