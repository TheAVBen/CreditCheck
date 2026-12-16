// Package stats holds the receive-side measurement logic: RFC 3550
// interarrival jitter, loss / reorder / duplicate accounting, packet delay
// variation, and RTT statistics for probes.
package stats

import (
	"math"
	"sort"
	"sync"
)

// PDV histogram resolution, used for Dante-style late-packet analysis.
const (
	HistBucketUs = 25
	HistBuckets  = 400 // 0 .. 10 ms, last bucket is overflow
)

// StreamResult is the final per-direction result of one stream in one stage.
type StreamResult struct {
	SentPackets  uint64  `json:"sent_packets"`
	SentMbps     float64 `json:"sent_mbps"` // what the sender actually managed to emit
	RxPackets    uint64  `json:"rx_packets"`
	RxMbps       float64 `json:"rx_mbps"` // achieved throughput at the receiver (IP layer)
	Lost         uint64  `json:"lost"`
	LossPct      float64 `json:"loss_pct"`
	Reordered    uint64  `json:"reordered"`
	Duplicates   uint64  `json:"duplicates"`
	JitterMs     float64 `json:"jitter_ms"`       // mean of the RFC 3550 running estimate J
	JitterPeakMs float64 `json:"jitter_peak_ms"`  // max of J during the stage
	JitterEndMs  float64 `json:"jitter_final_ms"` // J at the end (what iperf3 prints)
	PDVP50Ms     float64 `json:"pdv_p50_ms"`
	PDVP99Ms     float64 `json:"pdv_p99_ms"`
	PDVP999Ms    float64 `json:"pdv_p999_ms"`
	PDVMaxMs     float64 `json:"pdv_max_ms"`
	PacketSize   int     `json:"packet_size"`
	// Only filled for Dante-style timing streams.
	PDVHist            []uint32 `json:"pdv_hist,omitempty"`
	LatePct            *float64 `json:"late_pct,omitempty"`
	EstOWDMaxMs        *float64 `json:"est_owd_max_ms,omitempty"`
	SuggestedLatencyMs *float64 `json:"suggested_latency_ms,omitempty"`
}

// Interval is a one-second live snapshot of a stream.
type Interval struct {
	T        float64 `json:"t"`
	Mbps     float64 `json:"mbps"`
	Pkts     uint64  `json:"pkts"`
	LossPct  float64 `json:"loss_pct"`
	JitterMs float64 `json:"jitter_ms"`
	PDVMaxMs float64 `json:"pdv_max_ms"`
}

// StreamRx accumulates one received stream. Add is called from the socket
// reader goroutine; Snapshot/Result may be called concurrently.
type StreamRx struct {
	mu sync.Mutex

	keepHist bool
	start    int64 // ns, stage start (receiver clock) for interval timestamps

	rxPkts     uint64
	rxBytesIP  uint64
	maxSeq     uint64
	anySeq     bool
	seen       []uint64 // bitset
	dups       uint64
	reordered  uint64
	j          float64 // RFC 3550 J, ns
	prevTr     int64
	hasPrev    bool
	jSum       float64
	jN         uint64
	jPeak      float64
	transits   []int64
	minTransit int64
	pktSize    int

	// interval accumulators
	ivBytes     uint64
	ivPkts      uint64
	ivExpBase   uint64 // expected count at start of interval
	ivRxBase    uint64
	ivMaxTr     int64
	ivLastT     int64
}

func NewStreamRx(startNs int64, keepHist bool) *StreamRx {
	return &StreamRx{start: startNs, ivLastT: startNs, keepHist: keepHist, minTransit: math.MaxInt64, ivMaxTr: math.MinInt64}
}

// Add records one packet. recvNs is the receiver's arrival time, sendNs the
// sender's timestamp from the packet, ipLen the IP-layer packet size.
func (s *StreamRx) Add(seq uint64, sendNs, recvNs int64, ipLen int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// duplicate detection via bitset
	w := seq / 64
	if w > 1<<24 { // 1 G packets; protects against garbage seq numbers
		return
	}
	for uint64(len(s.seen)) <= w {
		s.seen = append(s.seen, make([]uint64, 1024)...)
	}
	bit := uint64(1) << (seq % 64)
	if s.seen[w]&bit != 0 {
		s.dups++
		return
	}
	s.seen[w] |= bit

	if s.anySeq && seq < s.maxSeq {
		s.reordered++
	}
	if !s.anySeq || seq > s.maxSeq {
		s.maxSeq = seq
		s.anySeq = true
	}
	s.rxPkts++
	s.rxBytesIP += uint64(ipLen)
	s.pktSize = ipLen
	s.ivBytes += uint64(ipLen)
	s.ivPkts++

	// RFC 3550 section 6.4.1 / A.8: D(i-1,i) = (Rj-Ri)-(Sj-Si) = transit_j - transit_i,
	// J += (|D| - J)/16. The clock offset between hosts cancels in the difference.
	tr := recvNs - sendNs
	if s.hasPrev {
		d := float64(tr - s.prevTr)
		if d < 0 {
			d = -d
		}
		s.j += (d - s.j) / 16
		s.jSum += s.j
		s.jN++
		if s.j > s.jPeak {
			s.jPeak = s.j
		}
	}
	s.prevTr = tr
	s.hasPrev = true
	s.transits = append(s.transits, tr)
	if tr < s.minTransit {
		s.minTransit = tr
	}
	if tr > s.ivMaxTr {
		s.ivMaxTr = tr
	}
}

func (s *StreamRx) expected() uint64 {
	if !s.anySeq {
		return 0
	}
	return s.maxSeq + 1
}

// Snapshot returns the interval since the previous Snapshot call.
func (s *StreamRx) Snapshot(nowNs int64) Interval {
	s.mu.Lock()
	defer s.mu.Unlock()
	dt := float64(nowNs-s.ivLastT) / 1e9
	iv := Interval{T: float64(nowNs-s.start) / 1e9, Pkts: s.ivPkts}
	if dt > 0 {
		iv.Mbps = float64(s.ivBytes) * 8 / dt / 1e6
	}
	exp := s.expected() - s.ivExpBase
	got := s.rxPkts - s.ivRxBase
	if exp > 0 && exp > got {
		iv.LossPct = float64(exp-got) / float64(exp) * 100
	}
	iv.JitterMs = s.j / 1e6
	if s.ivMaxTr != math.MinInt64 && s.minTransit != math.MaxInt64 {
		iv.PDVMaxMs = float64(s.ivMaxTr-s.minTransit) / 1e6
	}
	s.ivBytes, s.ivPkts = 0, 0
	s.ivExpBase, s.ivRxBase = s.expected(), s.rxPkts
	s.ivMaxTr = math.MinInt64
	s.ivLastT = nowNs
	return iv
}

// Result finalises the stream. sent is the number of packets the sender
// reports having sent (0 if unknown, in which case max seq + 1 is used),
// durationS the nominal stage duration and sentMbps the sender-side rate.
func (s *StreamRx) Result(sent uint64, durationS float64, sentMbps float64) StreamResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := StreamResult{SentPackets: sent, SentMbps: sentMbps, RxPackets: s.rxPkts, Reordered: s.reordered, Duplicates: s.dups, PacketSize: s.pktSize}
	if r.SentPackets == 0 {
		r.SentPackets = s.expected()
	}
	if r.SentPackets > s.rxPkts {
		r.Lost = r.SentPackets - s.rxPkts
	}
	if r.SentPackets > 0 {
		r.LossPct = float64(r.Lost) / float64(r.SentPackets) * 100
	}
	if durationS > 0 {
		r.RxMbps = float64(s.rxBytesIP) * 8 / durationS / 1e6
	}
	if s.jN > 0 {
		r.JitterMs = s.jSum / float64(s.jN) / 1e6
	}
	r.JitterPeakMs = s.jPeak / 1e6
	r.JitterEndMs = s.j / 1e6
	if n := len(s.transits); n > 0 {
		pdv := make([]int64, n)
		for i, t := range s.transits {
			pdv[i] = t - s.minTransit
		}
		sort.Slice(pdv, func(a, b int) bool { return pdv[a] < pdv[b] })
		r.PDVP50Ms = pct(pdv, 50)
		r.PDVP99Ms = pct(pdv, 99)
		r.PDVP999Ms = pct(pdv, 99.9)
		r.PDVMaxMs = float64(pdv[n-1]) / 1e6
		if s.keepHist {
			h := make([]uint32, HistBuckets)
			for _, v := range pdv {
				b := int(v / 1000 / HistBucketUs)
				if b >= HistBuckets {
					b = HistBuckets - 1
				}
				h[b]++
			}
			r.PDVHist = h
		}
	}
	return r
}

func pct(sorted []int64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return float64(sorted[idx]) / 1e6
}

// ---------------------------------------------------------------------------
// RTT probes

type RTTResult struct {
	Sent     uint64  `json:"sent"`
	Received uint64  `json:"received"`
	LossPct  float64 `json:"loss_pct"`
	MinMs    float64 `json:"min_ms"`
	AvgMs    float64 `json:"avg_ms"`
	P50Ms    float64 `json:"p50_ms"`
	P95Ms    float64 `json:"p95_ms"`
	P99Ms    float64 `json:"p99_ms"`
	MaxMs    float64 `json:"max_ms"`
	JitterMs float64 `json:"jitter_ms"` // mean |RTT(i) - RTT(i-1)|
}

type RTTInterval struct {
	T     float64 `json:"t"`
	AvgMs float64 `json:"avg_ms"`
	MaxMs float64 `json:"max_ms"`
	MinMs float64 `json:"min_ms"`
	Count int     `json:"count"`
}

type RTTRx struct {
	mu      sync.Mutex
	start   int64
	sent    uint64
	samples []int64
	seen    map[uint64]bool
	iv      []int64
}

func NewRTTRx(startNs int64) *RTTRx { return &RTTRx{start: startNs, seen: map[uint64]bool{}} }

func (r *RTTRx) MarkSent() { r.mu.Lock(); r.sent++; r.mu.Unlock() }

func (r *RTTRx) Add(seq uint64, rttNs int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[seq] || rttNs < 0 {
		return
	}
	r.seen[seq] = true
	r.samples = append(r.samples, rttNs)
	r.iv = append(r.iv, rttNs)
}

func (r *RTTRx) Snapshot(nowNs int64) RTTInterval {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := RTTInterval{T: float64(nowNs-r.start) / 1e9, Count: len(r.iv)}
	if len(r.iv) > 0 {
		var sum int64
		mn, mx := r.iv[0], r.iv[0]
		for _, v := range r.iv {
			sum += v
			if v > mx {
				mx = v
			}
			if v < mn {
				mn = v
			}
		}
		out.AvgMs = float64(sum) / float64(len(r.iv)) / 1e6
		out.MaxMs = float64(mx) / 1e6
		out.MinMs = float64(mn) / 1e6
	}
	r.iv = r.iv[:0]
	return out
}

func (r *RTTRx) Result() RTTResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	res := RTTResult{Sent: r.sent, Received: uint64(len(r.samples))}
	if r.sent > 0 && r.sent >= res.Received {
		res.LossPct = float64(r.sent-res.Received) / float64(r.sent) * 100
	}
	n := len(r.samples)
	if n == 0 {
		return res
	}
	var sum, jsum float64
	for i, v := range r.samples {
		sum += float64(v)
		if i > 0 {
			jsum += math.Abs(float64(v - r.samples[i-1]))
		}
	}
	res.AvgMs = sum / float64(n) / 1e6
	if n > 1 {
		res.JitterMs = jsum / float64(n-1) / 1e6
	}
	s := append([]int64(nil), r.samples...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	res.MinMs = float64(s[0]) / 1e6
	res.MaxMs = float64(s[n-1]) / 1e6
	res.P50Ms = pct(s, 50)
	res.P95Ms = pct(s, 95)
	res.P99Ms = pct(s, 99)
	return res
}

// AssessDante fills the Dante-style fields of a timing-stream result.
// The one-way delay of each packet is estimated as rttMin/2 + its PDV; a
// packet is "late" if that exceeds the receiver latency budget. The
// suggested latency is the smallest standard Dante setting that would have
// held every packet.
func AssessDante(r *StreamResult, rttMinMs, budgetMs float64) {
	if len(r.PDVHist) == 0 || r.RxPackets == 0 {
		return
	}
	base := rttMinMs / 2
	var late uint64
	for i, c := range r.PDVHist {
		// upper edge of the bucket, conservative
		pdvMs := float64((i+1)*HistBucketUs) / 1000
		if i == HistBuckets-1 {
			pdvMs = math.Max(pdvMs, r.PDVMaxMs)
		}
		if base+pdvMs > budgetMs {
			late += uint64(c)
		}
	}
	// lost packets are late by definition for audio
	late += r.Lost
	lp := float64(late) / float64(r.RxPackets+r.Lost) * 100
	owd := base + r.PDVMaxMs
	r.LatePct = &lp
	r.EstOWDMaxMs = &owd
	sugg := -1.0
	for _, s := range []float64{0.25, 0.5, 1, 2, 5, 10} {
		if owd <= s {
			sugg = s
			break
		}
	}
	r.SuggestedLatencyMs = &sugg
	r.PDVHist = nil // not needed in stored results
}
