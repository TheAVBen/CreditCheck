package server

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"

	"github.com/soundcredit/netcheck/internal/stats"
)

// Browser mode. A browser cannot send raw UDP, so these endpoints run the
// same paced load over WebSocket (TCP). Each binary message carries
//
//	u32 sequence | f64 sender clock in ms | padding
//
// The receiver applies the same RFC 3550 jitter estimator as the UDP path.
// Loss is always zero on TCP: real loss shows up as retransmission delay,
// i.e. as latency and jitter spikes and reduced throughput.

func qf(r *http.Request, k string, def float64) float64 {
	v, err := strconv.ParseFloat(r.URL.Query().Get(k), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return v
}

func (s *Server) browserGuard(w http.ResponseWriter) bool {
	if s.orch.busy() {
		http.Error(w, "an agent test is running", http.StatusConflict)
		return false
	}
	return true
}

func (s *Server) handleBrowserProbe(w http.ResponseWriter, r *http.Request) {
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	for {
		mt, b, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if err := ws.WriteMessage(mt, b); err != nil {
			return
		}
	}
}

// handleBrowserDown paces binary messages to the browser at the target rate.
func (s *Server) handleBrowserDown(w http.ResponseWriter, r *http.Request) {
	if !s.browserGuard(w) {
		return
	}
	mbps := math.Min(qf(r, "mbps", 5), s.cfg.MaxRateMbps)
	dur := time.Duration(math.Min(qf(r, "dur", 20), 600) * float64(time.Second))
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	s.browserActive.Add(1)
	defer s.browserActive.Add(-1)

	bps := mbps * 1e6
	size := int(math.Max(256, math.Min(65536, bps/8/500))) // ~500 messages/s
	iv := time.Duration(float64(size*8) / bps * 1e9)
	buf := make([]byte, size)
	t0 := time.Now()
	end := t0.Add(dur)
	next := t0
	var seq uint32
	var sent uint64
	go func() { // drain control frames / detect close
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()
	for {
		now := time.Now()
		if !now.Before(end) {
			break
		}
		if now.Before(next) {
			time.Sleep(next.Sub(now))
			continue
		}
		if now.Sub(next) > 5*time.Millisecond {
			next = now.Add(-5 * time.Millisecond)
		}
		for !next.After(now) {
			binary.BigEndian.PutUint32(buf[0:], seq)
			binary.BigEndian.PutUint64(buf[4:], math.Float64bits(float64(time.Since(t0).Nanoseconds())/1e6))
			_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := ws.WriteMessage(websocket.BinaryMessage, buf); err != nil {
				return
			}
			seq++
			sent++
			next = next.Add(iv)
		}
	}
	el := time.Since(t0).Seconds()
	_ = ws.WriteJSON(map[string]any{"type": "done", "sent": sent, "sent_mbps": float64(sent) * float64(size) * 8 / el / 1e6, "msg_size": size})
	time.Sleep(500 * time.Millisecond)
}

// handleBrowserUp receives the browser's paced upload and reports stats.
func (s *Server) handleBrowserUp(w http.ResponseWriter, r *http.Request) {
	if !s.browserGuard(w) {
		return
	}
	dur := math.Min(qf(r, "dur", 20), 600)
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(1 << 20)
	s.browserActive.Add(1)
	defer s.browserActive.Add(-1)

	t0 := time.Now()
	rx := stats.NewStreamRx(t0.UnixNano(), false)
	done := make(chan struct{})
	defer close(done)
	wch := make(chan any, 16)
	go func() {
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				wch <- map[string]any{"type": "iv", "up": rx.Snapshot(time.Now().UnixNano())}
			}
		}
	}()
	go func() {
		for {
			select {
			case <-done:
				return
			case m := <-wch:
				_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
				_ = ws.WriteJSON(m)
			}
		}
	}()
	_ = ws.SetReadDeadline(time.Now().Add(time.Duration(dur+30) * time.Second))
	for {
		mt, b, err := ws.ReadMessage()
		if err != nil {
			return
		}
		now := time.Now().UnixNano()
		if mt == websocket.BinaryMessage && len(b) >= 12 {
			seq := binary.BigEndian.Uint32(b[0:])
			sendMs := math.Float64frombits(binary.BigEndian.Uint64(b[4:]))
			rx.Add(uint64(seq), int64(sendMs*1e6), now, len(b))
			continue
		}
		var m struct {
			Type     string  `json:"type"`
			Sent     uint64  `json:"sent"`
			SentMbps float64 `json:"sent_mbps"`
			Elapsed  float64 `json:"elapsed_s"`
		}
		if json.Unmarshal(b, &m) == nil && m.Type == "done" {
			el := m.Elapsed
			if el <= 0 {
				el = dur
			}
			res := rx.Result(m.Sent, el, m.SentMbps)
			wch <- map[string]any{"type": "result", "up": res}
			time.Sleep(300 * time.Millisecond)
			return
		}
	}
}
