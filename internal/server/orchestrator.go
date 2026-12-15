package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/soundcredit/netcheck/internal/proto"
	"github.com/soundcredit/netcheck/internal/stats"
	"github.com/soundcredit/netcheck/internal/udptest"
)

var ErrBusy = errors.New("a test is already running")

type orchestrator struct {
	srv *Server

	mu      sync.Mutex
	current *TestResult
	live    []any // interval events of the current test, for late joiners
	stop    chan struct{}
}

func (o *orchestrator) busy() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.current != nil && o.current.Status == "running"
}

func (o *orchestrator) snapshot() (*TestResult, []any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.current == nil {
		return nil, nil
	}
	c := *o.current
	c.Stages = append([]StageResult(nil), o.current.Stages...)
	return &c, append([]any(nil), o.live...)
}

func (o *orchestrator) emitLive(ev map[string]any) {
	o.mu.Lock()
	o.live = append(o.live, ev)
	o.mu.Unlock()
	o.srv.hub.publish(ev)
}

func (o *orchestrator) publishTest() {
	t, _ := o.snapshot()
	if t != nil {
		o.srv.hub.publish(map[string]any{"type": "test", "test": t})
	}
}

func (o *orchestrator) Abort() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.current == nil || o.current.Status != "running" || o.stop == nil {
		return false
	}
	select {
	case <-o.stop:
	default:
		close(o.stop)
	}
	return true
}

// Start launches a test against the named agent and returns immediately.
func (o *orchestrator) Start(agentName, label string, set Settings) (*TestResult, error) {
	a := o.srv.agents.Get(agentName)
	if a == nil {
		return nil, fmt.Errorf("agent %q is not connected", agentName)
	}
	o.mu.Lock()
	if o.current != nil && o.current.Status == "running" {
		o.mu.Unlock()
		return nil, ErrBusy
	}
	if o.srv.browserActive.Load() > 0 {
		o.mu.Unlock()
		return nil, errors.New("a browser test is running")
	}
	now := time.Now()
	t := &TestResult{ID: NewID(now), Mode: "agent", Agent: a.info.Name, AgentAddr: a.info.Addr, Label: label,
		Server: o.srv.cfg.Hostname, Version: Version, StartedAt: now, Status: "running", Settings: set,
		KernelTS: a.info.KernelTS && udptest.KernelTimestamps}
	t.Stages = plannedStages(set)
	o.current = t
	o.live = nil
	o.stop = make(chan struct{})
	stop := o.stop
	o.mu.Unlock()

	o.publishTest()
	go o.run(t, a, stop)
	c, _ := o.snapshot()
	return c, nil
}

func plannedStages(set Settings) []StageResult {
	var st []StageResult
	if set.IdleDurationS > 0 {
		st = append(st, StageResult{Name: "Idle baseline", Kind: "idle", TargetMbps: set.IdleRateMbps, DurationS: float64(set.IdleDurationS)})
	}
	for _, r := range set.RatesMbps {
		st = append(st, StageResult{Name: fmt.Sprintf("%g Mbit/s", r), Kind: "load", TargetMbps: r, DurationS: float64(set.StageDurationS)})
	}
	for i := range st {
		st[i].Index = i
	}
	return st
}

func (o *orchestrator) run(t *TestResult, a *agentConn, stop chan struct{}) {
	set := t.Settings
	status := "done"
	for i := range t.Stages {
		select {
		case <-stop:
			status = "aborted"
		default:
		}
		if status != "done" {
			break
		}
		o.mu.Lock()
		planned := t.Stages[i]
		o.mu.Unlock()
		o.srv.hub.publish(map[string]any{"type": "stage", "index": i, "name": planned.Name, "kind": planned.Kind,
			"target_mbps": planned.TargetMbps, "duration_s": planned.DurationS})
		res := o.runStage(t.ID, i, planned, set, a, stop)
		o.mu.Lock()
		t.Stages[i] = res
		RateTest(t)
		o.mu.Unlock()
		o.publishTest()
		if res.Error != "" {
			select {
			case <-a.closed:
				status = "error"
				t.Error = "agent disconnected"
			default:
			}
		}
	}
	select {
	case <-stop:
		status = "aborted"
	default:
	}
	o.mu.Lock()
	fin := time.Now()
	t.FinishedAt = &fin
	t.Status = status
	// drop stages that never ran
	var ran []StageResult
	for _, s := range t.Stages {
		if s.Rating != "" || s.Error != "" {
			ran = append(ran, s)
		}
	}
	t.Stages = ran
	RateTest(t)
	for _, ev := range o.live {
		if b, err := json.Marshal(ev); err == nil {
			t.Series = append(t.Series, b)
		}
	}
	o.mu.Unlock()
	if err := o.srv.store.Save(t); err != nil {
		log.Printf("save result: %v", err)
	}
	o.publishTest()
	log.Printf("test %s finished: %s, rating %s", t.ID, status, t.Rating)
}

func (o *orchestrator) runStage(testID string, idx int, st StageResult, set Settings, a *agentConn, stop chan struct{}) StageResult {
	dur := time.Duration(st.DurationS * float64(time.Second))
	bps := st.TargetMbps * 1e6
	spec := udptest.StageSpec{
		TestID: testID, Index: idx, Name: st.Name, Session: rand.Uint32() | 1,
		LoadPort: o.srv.cfg.LoadPort, TimingPort: o.srv.cfg.TimingPort, DurationMs: int(dur / time.Millisecond),
		PacketSize: set.PacketSize, ProbeIntervalMs: set.ProbeIntervalMs,
		Dante: set.Dante, DanteIntervalUs: set.DanteIntervalUs, DantePacketSize: set.DantePacketSize,
	}
	if st.Kind == "idle" {
		spec.PacketSize = 64
		spec.Dante = false
	}
	if set.Direction != "down" {
		spec.UpBps = bps
	}
	if set.Direction != "up" {
		spec.DownBps = bps
	}

	startNs := time.Now().UnixNano()
	sess := o.srv.udp.register(spec.Session, startNs)
	defer o.srv.udp.unregister(spec.Session)

	resCh := make(chan udptest.AgentStageResult, 1)
	a.mu.Lock()
	a.results[spec.Session] = resCh
	a.ivs[spec.Session] = func(iv udptest.AgentInterval) {
		o.emitLive(map[string]any{"type": "iv", "stage": idx, "src": "agent", "t": iv.RTT.T, "down": iv.Down, "dante_down": iv.DanteDown, "rtt": iv.RTT})
	}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.results, spec.Session)
		delete(a.ivs, spec.Session)
		a.mu.Unlock()
	}()

	if err := a.send(CtrlMsg{Type: "stage_start", Spec: &spec}); err != nil {
		st.Error = "could not reach agent: " + err.Error()
		return st
	}
	stageDone := make(chan struct{})
	defer close(stageDone)
	go func() {
		select {
		case <-stop:
			_ = a.send(CtrlMsg{Type: "abort", Session: spec.Session})
		case <-stageDone:
		}
	}()

	// Wait for the agent's UDP hello(s) so we know where to send the return streams.
	hs := time.After(8 * time.Second)
	waitFor := func(ch chan struct{}) bool {
		select {
		case <-ch:
			return true
		case <-hs:
		case <-stop:
		case <-a.closed:
		}
		return false
	}
	if !waitFor(sess.helloLoad) || (spec.Dante && !waitFor(sess.helloTiming)) {
		// the agent will report its own error (e.g. firewall); give it a moment
		select {
		case r := <-resCh:
			if r.Error != "" {
				st.Error = r.Error
				return st
			}
		case <-time.After(6 * time.Second):
		}
		st.Error = fmt.Sprintf("UDP handshake with agent failed (is UDP %d/%d reachable from the agent?)", spec.LoadPort, spec.TimingPort)
		return st
	}

	sess.mu.Lock()
	loadAddr, timingAddr := sess.loadAddr, sess.timingAddr
	sess.mu.Unlock()

	start := time.Now()
	var wg sync.WaitGroup
	down := &udptest.Sender{Conn: o.srv.udp.load, To: loadAddr, Session: spec.Session, Stream: proto.StreamDown, IPSize: spec.PacketSize, RateBps: spec.DownBps}
	if spec.DownBps > 0 {
		wg.Add(1)
		go func() { defer wg.Done(); down.Run(dur, stop) }()
	}
	var dd *udptest.Sender
	if spec.Dante {
		dd = &udptest.Sender{Conn: o.srv.udp.timing, To: timingAddr, Session: spec.Session, Stream: proto.StreamDanteDown,
			IPSize: spec.DantePacketSize, Interval: time.Duration(spec.DanteIntervalUs) * time.Microsecond}
		wg.Add(1)
		go func() { defer wg.Done(); dd.Run(dur, stop) }()
	}
	ivDone := make(chan struct{})
	go func() {
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ivDone:
				return
			case <-tk.C:
				now := time.Now().UnixNano()
				ev := map[string]any{"type": "iv", "stage": idx, "src": "server"}
				if spec.UpBps > 0 {
					u := sess.upRx.Snapshot(now)
					ev["up"], ev["t"] = u, u.T
				}
				if spec.Dante {
					d := sess.danteRx.Snapshot(now)
					ev["dante_up"], ev["t"] = d, d.T
				}
				if _, ok := ev["t"]; ok {
					o.emitLive(ev)
				}
			}
		}
	}()
	wg.Wait()
	// wait for the agent's report (it includes the grace period)
	var ar udptest.AgentStageResult
	got := false
	select {
	case ar = <-resCh:
		got = true
	case <-time.After(dur + 15*time.Second - time.Since(start) + udptest.GraceMs*time.Millisecond):
	case <-a.closed:
	}
	close(ivDone)
	actual := time.Since(start) - udptest.GraceMs*time.Millisecond
	if actual > dur || actual <= 0 {
		actual = dur
	}
	if !got {
		st.Error = "no result from agent"
		return st
	}
	if ar.Error != "" {
		st.Error = ar.Error
	}
	st.DurationS = actual.Seconds()
	if spec.UpBps > 0 {
		r := sess.upRx.Result(ar.UpSent, actual.Seconds(), ar.UpSentMbps)
		st.Up = &r
	}
	if spec.DownBps > 0 && ar.Down != nil {
		r := *ar.Down
		r.SentPackets = down.Sent()
		r.SentMbps = down.SentMbps(actual)
		fixLoss(&r)
		st.Down = &r
	}
	if spec.Dante {
		r := sess.danteRx.Result(ar.DanteUpSent, actual.Seconds(), ar.DanteUpSentMbps)
		st.DanteUp = &r
		if ar.DanteDown != nil {
			r2 := *ar.DanteDown
			r2.SentPackets = dd.Sent()
			r2.SentMbps = dd.SentMbps(actual)
			fixLoss(&r2)
			st.DanteDown = &r2
		}
	}
	rtt := ar.RTT
	st.RTT = &rtt
	return st
}

// fixLoss recomputes loss from the authoritative sender count.
func fixLoss(r *stats.StreamResult) {
	r.Lost = 0
	if r.SentPackets > r.RxPackets {
		r.Lost = r.SentPackets - r.RxPackets
	}
	r.LossPct = 0
	if r.SentPackets > 0 {
		r.LossPct = float64(r.Lost) / float64(r.SentPackets) * 100
	}
}
