package server

import (
	"errors"
	"log"
	"net"
	"strconv"
	"sync"

	"github.com/soundcredit/netcheck/internal/proto"
	"github.com/soundcredit/netcheck/internal/stats"
	"github.com/soundcredit/netcheck/internal/udptest"
)

// udpServer owns the two UDP ports: "load" (best effort, also carries the RTT
// probes) and "timing" (marked DSCP EF, carries the Dante-style 1 ms stream).
type udpServer struct {
	load, timing *net.UDPConn
	mu           sync.Mutex
	sessions     map[uint32]*session
}

type session struct {
	id          uint32
	mu          sync.Mutex
	loadAddr    *net.UDPAddr
	timingAddr  *net.UDPAddr
	helloLoad   chan struct{}
	helloTiming chan struct{}
	onceL       sync.Once
	onceT       sync.Once
	upRx        *stats.StreamRx
	danteRx     *stats.StreamRx
}

func listenUDP(port int, dscp int) (*net.UDPConn, error) {
	c, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	_ = c.SetReadBuffer(8 << 20)
	_ = c.SetWriteBuffer(8 << 20)
	_ = udptest.EnableRxTimestamps(c)
	_ = udptest.SetDSCP(c, dscp)
	return c, nil
}

func newUDPServer(loadPort, timingPort int) (*udpServer, error) {
	l, err := listenUDP(loadPort, 0)
	if err != nil {
		return nil, err
	}
	t, err := listenUDP(timingPort, 46)
	if err != nil {
		l.Close()
		return nil, err
	}
	u := &udpServer{load: l, timing: t, sessions: map[uint32]*session{}}
	go u.readLoop(l, false)
	go u.readLoop(t, true)
	log.Printf("udp: load port %d, timing port %d (DSCP EF), kernel rx timestamps=%v", loadPort, timingPort, udptest.KernelTimestamps)
	return u, nil
}

func (u *udpServer) register(id uint32, startNs int64) *session {
	s := &session{id: id, helloLoad: make(chan struct{}), helloTiming: make(chan struct{}),
		upRx: stats.NewStreamRx(startNs, false), danteRx: stats.NewStreamRx(startNs, true)}
	u.mu.Lock()
	u.sessions[id] = s
	u.mu.Unlock()
	return s
}

func (u *udpServer) unregister(id uint32) {
	u.mu.Lock()
	delete(u.sessions, id)
	u.mu.Unlock()
}

func (u *udpServer) get(id uint32) *session {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.sessions[id]
}

func (u *udpServer) readLoop(c *net.UDPConn, timing bool) {
	b := make([]byte, 65536)
	oob := make([]byte, 128)
	for {
		n, from, rts, err := udptest.ReadTS(c, b, oob)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		h, err := proto.Parse(b[:n])
		if err != nil {
			continue
		}
		s := u.get(h.Session)
		if s == nil {
			continue
		}
		switch h.Type {
		case proto.TypeHello:
			s.mu.Lock()
			if timing {
				s.timingAddr = from
			} else {
				s.loadAddr = from
			}
			s.mu.Unlock()
			proto.SetType(b, proto.TypeHelloAck)
			_, _ = c.WriteToUDP(b[:n], from)
			if timing {
				s.onceT.Do(func() { close(s.helloTiming) })
			} else {
				s.onceL.Do(func() { close(s.helloLoad) })
			}
		case proto.TypeProbe:
			proto.SetType(b, proto.TypeProbeReply)
			_, _ = c.WriteToUDP(b[:n], from)
		case proto.TypeLoad:
			if timing && h.Stream == proto.StreamDanteUp {
				s.danteRx.Add(h.Seq, h.SendNs, rts, n+proto.IPUDPOverhead)
			} else if !timing && h.Stream == proto.StreamUp {
				s.upRx.Add(h.Seq, h.SendNs, rts, n+proto.IPUDPOverhead)
			}
		}
	}
}

func portStr(p int) string { return strconv.Itoa(p) }
