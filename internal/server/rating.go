package server

import (
	"math"

	"github.com/soundcredit/netcheck/internal/stats"
)

var rank = map[string]int{"": 0, "pass": 1, "warn": 2, "fail": 3}

func worse(a, b string) string {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func rate(def MetricDef, v float64, th Threshold) string {
	if math.IsNaN(v) {
		return ""
	}
	if def.HigherBetter {
		switch {
		case v >= th.Pass:
			return "pass"
		case v >= th.Warn:
			return "warn"
		}
		return "fail"
	}
	// small epsilon so a 0 threshold passes an exact 0
	switch {
	case v <= th.Pass+1e-9:
		return "pass"
	case v <= th.Warn+1e-9:
		return "warn"
	}
	return "fail"
}

// RateTest (re)computes derived values and ratings for every stage, using
// the idle stage as the latency baseline. It is used for both agent and
// browser results so the rules are identical.
func RateTest(t *TestResult) {
	set := t.Settings
	var idleP50 *float64
	for i := range t.Stages {
		st := &t.Stages[i]
		if st.Kind == "idle" && st.RTT != nil && st.RTT.Received > 0 {
			v := st.RTT.P50Ms
			idleP50 = &v
		}
	}
	overall := ""
	for i := range t.Stages {
		st := &t.Stages[i]
		if st.RTT != nil && (st.DanteUp != nil || st.DanteDown != nil) {
			for _, d := range []*stats.StreamResult{st.DanteUp, st.DanteDown} {
				if d != nil && d.LatePct == nil {
					stats.AssessDante(d, st.RTT.MinMs, set.DanteBudgetMs)
				}
			}
		}
		st.AddedLatencyMs = nil
		if st.Kind == "load" && idleP50 != nil && st.RTT != nil && st.RTT.Received > 0 {
			v := math.Max(0, st.RTT.P95Ms-*idleP50)
			st.AddedLatencyMs = &v
		}

		vals := map[string]float64{}
		if st.Kind == "load" && st.TargetMbps > 0 {
			tp := math.Inf(1)
			for _, s := range []*stats.StreamResult{st.Up, st.Down} {
				if s != nil {
					tp = math.Min(tp, s.RxMbps/st.TargetMbps*100)
				}
			}
			if !math.IsInf(tp, 1) {
				vals["throughput_pct"] = tp
			}
		}
		loss := math.NaN()
		jit := math.NaN()
		for _, s := range []*stats.StreamResult{st.Up, st.Down} {
			if s == nil {
				continue
			}
			if s.SentPackets > 0 {
				loss = nanMax(loss, s.LossPct)
			}
			if s.RxPackets > 1 {
				jit = nanMax(jit, s.JitterMs)
			}
		}
		if t.Mode != "browser" && !math.IsNaN(loss) {
			vals["loss_pct"] = loss
		}
		if !math.IsNaN(jit) {
			vals["jitter_ms"] = jit
		}
		if st.RTT != nil && st.RTT.Received > 0 {
			vals["rtt_p95_ms"] = st.RTT.P95Ms
		}
		if st.AddedLatencyMs != nil {
			vals["added_latency_ms"] = *st.AddedLatencyMs
		}
		late := math.NaN()
		for _, d := range []*stats.StreamResult{st.DanteUp, st.DanteDown} {
			if d != nil && d.LatePct != nil {
				late = nanMax(late, *d.LatePct)
			}
		}
		if !math.IsNaN(late) {
			vals["dante_late_pct"] = late
		}

		st.Metrics = st.Metrics[:0]
		r := ""
		for _, def := range Metrics {
			v, ok := vals[def.Key]
			if !ok {
				continue
			}
			th, ok := set.Thresholds[def.Key]
			if !ok {
				continue
			}
			mr := MetricRating{Key: def.Key, Label: def.Label, Unit: def.Unit, Value: round(v, 4), Rating: rate(def, v, th)}
			st.Metrics = append(st.Metrics, mr)
			r = worse(r, mr.Rating)
		}
		if st.Error != "" {
			r = "fail"
		}
		st.Rating = r
		overall = worse(overall, r)
	}
	if t.Status == "error" {
		overall = "fail"
	}
	t.Rating = overall
}

func nanMax(a, b float64) float64 {
	if math.IsNaN(a) {
		return b
	}
	return math.Max(a, b)
}

func round(v float64, d int) float64 {
	p := math.Pow(10, float64(d))
	return math.Round(v*p) / p
}
