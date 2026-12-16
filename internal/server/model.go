package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/soundcredit/netcheck/internal/stats"
)

// Threshold: for "lower is better" metrics a value <= Pass passes and
// <= Warn warns; for "higher is better" (throughput) the comparison flips.
type Threshold struct {
	Pass float64 `json:"pass"`
	Warn float64 `json:"warn"`
}

type Settings struct {
	StageDurationS  int                  `json:"stage_duration_s"`
	IdleDurationS   int                  `json:"idle_duration_s"`
	IdleRateMbps    float64              `json:"idle_rate_mbps"`
	RatesMbps       []float64            `json:"rates_mbps"`
	Direction       string               `json:"direction"` // both | up | down
	PacketSize      int                  `json:"packet_size"`
	ProbeIntervalMs int                  `json:"probe_interval_ms"`
	Dante           bool                 `json:"dante"`
	DanteIntervalUs int                  `json:"dante_interval_us"`
	DantePacketSize int                  `json:"dante_packet_size"`
	DanteBudgetMs   float64              `json:"dante_budget_ms"`
	Thresholds      map[string]Threshold `json:"thresholds"`
}

// MetricDef describes a rated metric.
type MetricDef struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Unit         string `json:"unit"`
	HigherBetter bool   `json:"higher_better"`
}

var Metrics = []MetricDef{
	{"throughput_pct", "Throughput achieved", "% of target", true},
	{"loss_pct", "Packet loss", "%", false},
	{"rtt_p95_ms", "Latency (RTT p95)", "ms", false},
	{"added_latency_ms", "Latency added under load", "ms", false},
	{"jitter_ms", "Jitter (RFC 3550)", "ms", false},
	{"dante_late_pct", "Dante-style late packets", "%", false},
}

func DefaultSettings() Settings {
	return Settings{
		StageDurationS:  20,
		IdleDurationS:   10,
		IdleRateMbps:    0.0256,
		RatesMbps:       []float64{5, 20, 100},
		Direction:       "both",
		PacketSize:      1400,
		ProbeIntervalMs: 20,
		Dante:           false,
		DanteIntervalUs: 1000,
		DantePacketSize: 300,
		DanteBudgetMs:   1.0,
		Thresholds: map[string]Threshold{
			"throughput_pct":   {Pass: 97, Warn: 90},
			"loss_pct":         {Pass: 0.1, Warn: 1},
			"rtt_p95_ms":       {Pass: 10, Warn: 30},
			"added_latency_ms": {Pass: 5, Warn: 20},
			"jitter_ms":        {Pass: 1, Warn: 5},
			"dante_late_pct":   {Pass: 0.001, Warn: 0.05},
		},
	}
}

// Normalize fills gaps and clamps values to safe ranges.
func (s *Settings) Normalize(maxRate float64) error {
	d := DefaultSettings()
	if s.StageDurationS <= 0 {
		s.StageDurationS = d.StageDurationS
	}
	if s.StageDurationS > 600 {
		return fmt.Errorf("stage duration must be <= 600 s")
	}
	if s.IdleDurationS < 0 || s.IdleDurationS > 600 {
		return fmt.Errorf("idle duration must be 0..600 s")
	}
	if s.IdleRateMbps <= 0 {
		s.IdleRateMbps = d.IdleRateMbps
	}
	if len(s.RatesMbps) == 0 {
		s.RatesMbps = d.RatesMbps
	}
	if len(s.RatesMbps) > 10 {
		return fmt.Errorf("at most 10 load stages")
	}
	for _, r := range s.RatesMbps {
		if r <= 0 || r > maxRate {
			return fmt.Errorf("rate %.1f Mbit/s out of range (0, %.0f]", r, maxRate)
		}
	}
	switch s.Direction {
	case "both", "up", "down":
	case "":
		s.Direction = "both"
	default:
		return fmt.Errorf("direction must be both, up or down")
	}
	if s.PacketSize == 0 {
		s.PacketSize = d.PacketSize
	}
	if s.PacketSize < 64 || s.PacketSize > 9000 {
		return fmt.Errorf("packet size must be 64..9000 bytes")
	}
	if s.ProbeIntervalMs <= 0 {
		s.ProbeIntervalMs = d.ProbeIntervalMs
	}
	if s.ProbeIntervalMs < 5 {
		s.ProbeIntervalMs = 5
	}
	if s.DanteIntervalUs <= 0 {
		s.DanteIntervalUs = d.DanteIntervalUs
	}
	if s.DanteIntervalUs < 125 {
		s.DanteIntervalUs = 125
	}
	if s.DantePacketSize < 64 || s.DantePacketSize > 1500 {
		s.DantePacketSize = d.DantePacketSize
	}
	if s.DanteBudgetMs <= 0 {
		s.DanteBudgetMs = d.DanteBudgetMs
	}
	if s.Thresholds == nil {
		s.Thresholds = map[string]Threshold{}
	}
	for k, v := range d.Thresholds {
		if _, ok := s.Thresholds[k]; !ok {
			s.Thresholds[k] = v
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Results

type MetricRating struct {
	Key    string  `json:"key"`
	Label  string  `json:"label"`
	Unit   string  `json:"unit"`
	Value  float64 `json:"value"`
	Rating string  `json:"rating"` // pass | warn | fail
}

type StageResult struct {
	Index          int                 `json:"index"`
	Name           string              `json:"name"`
	Kind           string              `json:"kind"` // idle | load
	TargetMbps     float64             `json:"target_mbps"`
	DurationS      float64             `json:"duration_s"`
	Up             *stats.StreamResult `json:"up,omitempty"`
	Down           *stats.StreamResult `json:"down,omitempty"`
	DanteUp        *stats.StreamResult `json:"dante_up,omitempty"`
	DanteDown      *stats.StreamResult `json:"dante_down,omitempty"`
	RTT            *stats.RTTResult    `json:"rtt,omitempty"`
	AddedLatencyMs *float64            `json:"added_latency_ms,omitempty"`
	Metrics        []MetricRating      `json:"metrics"`
	Rating         string              `json:"rating"`
	Error          string              `json:"error,omitempty"`
}

type TestResult struct {
	ID         string        `json:"id"`
	Mode       string        `json:"mode"` // agent | browser
	Agent      string        `json:"agent"`
	AgentAddr  string        `json:"agent_addr,omitempty"`
	Server     string        `json:"server,omitempty"`
	UserAgent  string        `json:"user_agent,omitempty"`
	Label      string        `json:"label,omitempty"`
	Version    string        `json:"version"`
	StartedAt  time.Time     `json:"started_at"`
	FinishedAt *time.Time    `json:"finished_at,omitempty"`
	Status     string        `json:"status"` // running | done | aborted | error
	Error      string        `json:"error,omitempty"`
	KernelTS   bool          `json:"kernel_timestamps"`
	Settings   Settings      `json:"settings"`
	Stages     []StageResult `json:"stages"`
	Rating     string        `json:"rating"`
	// Series holds the one-second live samples, so history can be re-graphed.
	Series []json.RawMessage `json:"series,omitempty"`
}

// ---------------------------------------------------------------------------
// Settings persistence

type settingsStore struct {
	mu   sync.Mutex
	path string
	s    Settings
}

func loadSettings(dir string, maxRate float64) *settingsStore {
	st := &settingsStore{path: filepath.Join(dir, "settings.json"), s: DefaultSettings()}
	if b, err := os.ReadFile(st.path); err == nil {
		var s Settings
		if json.Unmarshal(b, &s) == nil && s.Normalize(maxRate) == nil {
			st.s = s
		}
	}
	return st
}

func (st *settingsStore) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	return cloneSettings(st.s)
}

func (st *settingsStore) Set(s Settings) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	b, _ := json.MarshalIndent(s, "", "  ")
	if err := writeFileAtomic(st.path, b); err != nil {
		return err
	}
	st.s = cloneSettings(s)
	return nil
}

func cloneSettings(s Settings) Settings {
	b, _ := json.Marshal(s)
	var c Settings
	_ = json.Unmarshal(b, &c)
	return c
}

func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
