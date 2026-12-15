package server

import (
	"github.com/soundcredit/netcheck/internal/stats"
	"testing"
)

func TestRatings(t *testing.T) {
	result := TestResult{Mode: "agent", Settings: DefaultSettings(), Stages: []StageResult{
		{Kind: "idle", RTT: &stats.RTTResult{Received: 10, P50Ms: 1, P95Ms: 2}},
		{Kind: "load", TargetMbps: 100, RTT: &stats.RTTResult{Received: 10, P95Ms: 7},
			Down: &stats.StreamResult{RxMbps: 100, SentPackets: 100, RxPackets: 100},
			Up:   &stats.StreamResult{RxMbps: 95, SentPackets: 100, RxPackets: 98, LossPct: 2}},
	}}
	RateTest(&result)
	load := &result.Stages[1]
	if result.Rating != "fail" || load.AddedLatencyMs == nil || *load.AddedLatencyMs != 6 {
		t.Fatalf("UDP result %+v", load)
	}
	result.Mode = "browser"
	RateTest(&result)
	if result.Rating != "warn" {
		t.Fatal(result.Rating)
	}
	for _, m := range load.Metrics {
		if m.Key == "loss_pct" {
			t.Fatal("TCP loss was rated")
		}
	}
	load.Up.RxMbps = 97
	load.RTT.P95Ms = 6
	RateTest(&result)
	if result.Rating != "pass" {
		t.Fatal(result.Rating)
	}
}
