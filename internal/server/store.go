package server

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/soundcredit/netcheck/internal/stats"
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type Store struct {
	mu  sync.Mutex
	dir string
}

func NewStore(dataDir string) (*Store, error) {
	dir := filepath.Join(dataDir, "results")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func NewID(t time.Time) string {
	return t.UTC().Format("20060102-150405") + "-" + strconv.FormatInt(t.UnixNano()%46656, 36)
}

func (s *Store) Save(t *TestResult) error {
	if !idRe.MatchString(t.ID) {
		return fmt.Errorf("bad id")
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeFileAtomic(filepath.Join(s.dir, t.ID+".json"), b)
}

func (s *Store) Get(id string) (*TestResult, error) {
	if !idRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return nil, err
	}
	var t TestResult
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) Delete(id string) error {
	if !idRe.MatchString(id) {
		return os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.Remove(filepath.Join(s.dir, id+".json"))
}

// List returns all results, newest first.
func (s *Store) List() ([]*TestResult, error) {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []*TestResult
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		t, err := s.Get(strings.TrimSuffix(e.Name(), ".json"))
		if err == nil {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

var csvHeader = []string{
	"test_id", "started_at", "mode", "agent", "label", "test_rating",
	"stage", "kind", "target_mbps", "duration_s", "stage_rating",
	"down_rx_mbps", "up_rx_mbps", "down_sent_mbps", "up_sent_mbps",
	"down_loss_pct", "up_loss_pct", "down_reordered", "up_reordered",
	"rtt_min_ms", "rtt_p50_ms", "rtt_p95_ms", "rtt_max_ms", "rtt_jitter_ms", "rtt_loss_pct", "added_latency_ms",
	"down_jitter_ms", "up_jitter_ms", "down_pdv_p99_ms", "up_pdv_p99_ms", "down_pdv_max_ms", "up_pdv_max_ms",
	"dante_down_jitter_ms", "dante_up_jitter_ms", "dante_down_pdv_max_ms", "dante_up_pdv_max_ms",
	"dante_down_late_pct", "dante_up_late_pct", "dante_est_owd_max_ms", "dante_suggested_latency_ms",
	"error",
}

func f(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }

func sf(s *stats.StreamResult, fn func(*stats.StreamResult) float64) string {
	if s == nil {
		return ""
	}
	return f(fn(s))
}

func pf(p *float64) string {
	if p == nil {
		return ""
	}
	return f(*p)
}

func WriteCSV(w io.Writer, tests []*TestResult) error {
	cw := csv.NewWriter(w)
	_ = cw.Write(csvHeader)
	for _, t := range tests {
		for _, st := range t.Stages {
			rtt := func(fn func(*stats.RTTResult) float64) string {
				if st.RTT == nil || st.RTT.Received == 0 {
					return ""
				}
				return f(fn(st.RTT))
			}
			late := func(s *stats.StreamResult) string {
				if s == nil {
					return ""
				}
				return pf(s.LatePct)
			}
			var owd, sugg *float64
			for _, d := range []*stats.StreamResult{st.DanteUp, st.DanteDown} {
				if d != nil && d.EstOWDMaxMs != nil && (owd == nil || *d.EstOWDMaxMs > *owd) {
					owd, sugg = d.EstOWDMaxMs, d.SuggestedLatencyMs
				}
			}
			row := []string{
				t.ID, t.StartedAt.Format(time.RFC3339), t.Mode, t.Agent, t.Label, t.Rating,
				st.Name, st.Kind, f(st.TargetMbps), f(st.DurationS), st.Rating,
				sf(st.Down, func(s *stats.StreamResult) float64 { return s.RxMbps }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return s.RxMbps }),
				sf(st.Down, func(s *stats.StreamResult) float64 { return s.SentMbps }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return s.SentMbps }),
				sf(st.Down, func(s *stats.StreamResult) float64 { return s.LossPct }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return s.LossPct }),
				sf(st.Down, func(s *stats.StreamResult) float64 { return float64(s.Reordered) }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return float64(s.Reordered) }),
				rtt(func(r *stats.RTTResult) float64 { return r.MinMs }),
				rtt(func(r *stats.RTTResult) float64 { return r.P50Ms }),
				rtt(func(r *stats.RTTResult) float64 { return r.P95Ms }),
				rtt(func(r *stats.RTTResult) float64 { return r.MaxMs }),
				rtt(func(r *stats.RTTResult) float64 { return r.JitterMs }),
				rtt(func(r *stats.RTTResult) float64 { return r.LossPct }),
				pf(st.AddedLatencyMs),
				sf(st.Down, func(s *stats.StreamResult) float64 { return s.JitterMs }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return s.JitterMs }),
				sf(st.Down, func(s *stats.StreamResult) float64 { return s.PDVP99Ms }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return s.PDVP99Ms }),
				sf(st.Down, func(s *stats.StreamResult) float64 { return s.PDVMaxMs }),
				sf(st.Up, func(s *stats.StreamResult) float64 { return s.PDVMaxMs }),
				sf(st.DanteDown, func(s *stats.StreamResult) float64 { return s.JitterMs }),
				sf(st.DanteUp, func(s *stats.StreamResult) float64 { return s.JitterMs }),
				sf(st.DanteDown, func(s *stats.StreamResult) float64 { return s.PDVMaxMs }),
				sf(st.DanteUp, func(s *stats.StreamResult) float64 { return s.PDVMaxMs }),
				late(st.DanteDown), late(st.DanteUp), pf(owd), pf(sugg),
				st.Error,
			}
			_ = cw.Write(row)
		}
	}
	cw.Flush()
	return cw.Error()
}
