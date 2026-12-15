package udptest

import (
	"net"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/soundcredit/netcheck/internal/proto"
)

// Sender emits a rate-paced UDP stream. Each packet's timestamp is written
// immediately before the send call. Pacing is done against an absolute
// schedule (packet i is due at start + i*interval), so the long-run rate is
// exact; short-term the stream can only burst by the amount the OS sleep
// overshoots, and a stalled sender never catches up by more than MaxCatchUp
// (it records the shortfall instead of dumping a burst onto the network).
// MaxCatchUp is the larger of 5 ms and two packet intervals.
type Sender struct {
	Conn     *net.UDPConn
	To       *net.UDPAddr // nil for a connected socket
	Session  uint32
	Stream   uint16
	IPSize   int     // IP-layer packet size in bytes
	RateBps  float64 // IP-layer bit rate; ignored if Interval is set
	Interval time.Duration
	Precise  bool // spin the last stretch before each deadline (1 ms timing streams)

	sent    atomic.Uint64
	errs    atomic.Uint64
	elapsed time.Duration
}

const MaxCatchUp = 5 * time.Millisecond

func (s *Sender) Sent() uint64       { return s.sent.Load() }
func (s *Sender) SendErrors() uint64 { return s.errs.Load() }

// SentMbps is the rate the sender actually achieved over the stage.
func (s *Sender) SentMbps(dur time.Duration) float64 {
	if dur <= 0 {
		return 0
	}
	return float64(s.sent.Load()) * float64(s.IPSize) * 8 / dur.Seconds() / 1e6
}

func (s *Sender) PacketInterval() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	if s.RateBps <= 0 {
		return 0
	}
	return time.Duration(float64(s.IPSize*8) / s.RateBps * 1e9)
}

// Run sends until dur has elapsed or stop is closed.
func (s *Sender) Run(dur time.Duration, stop <-chan struct{}) {
	iv := s.PacketInterval()
	if iv <= 0 || dur <= 0 {
		return
	}
	if s.Precise {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
	}
	buf := make([]byte, proto.PayloadForIPSize(s.IPSize))
	h := proto.Header{Type: proto.TypeLoad, Stream: s.Stream, Session: s.Session}
	h.Marshal(buf)

	catchUp := MaxCatchUp
	if 2*iv > catchUp {
		catchUp = 2 * iv
	}
	start := time.Now()
	end := start.Add(dur)
	// Number of packets due by time t is floor((t-start)/iv)+1; track the
	// schedule as a running deadline to avoid float drift.
	next := start
	var seq uint64
	for {
		select {
		case <-stop:
			return
		default:
		}
		now := time.Now()
		if !now.Before(end) {
			break
		}
		if now.Before(next) {
			wait(next.Sub(now), s.Precise)
			continue
		}
		if now.Sub(next) > catchUp {
			next = now.Add(-catchUp)
		}
		for !next.After(now) && next.Before(end) {
			proto.PutSeq(buf, seq)
			proto.PutSendNs(buf, time.Now().UnixNano())
			var err error
			if s.To != nil {
				_, err = s.Conn.WriteToUDP(buf, s.To)
			} else {
				_, err = s.Conn.Write(buf)
			}
			if err != nil {
				s.errs.Add(1)
			} else {
				s.sent.Add(1)
			}
			seq++
			next = next.Add(iv)
		}
	}
}

func wait(d time.Duration, precise bool) {
	if !precise {
		time.Sleep(d)
		return
	}
	const spin = 300 * time.Microsecond
	if d > spin {
		time.Sleep(d - spin)
		return
	}
	// Inside the last stretch: yield briefly and let the caller re-check the clock.
	runtime.Gosched()
}
