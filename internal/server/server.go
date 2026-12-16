package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/soundcredit/netcheck/internal/udptest"
)

var Version = "dev"

type Config struct {
	HTTPPort    int
	LoadPort    int
	TimingPort  int
	DataDir     string
	MaxRateMbps float64
	Hostname    string
	SelfToken   string // shared secret identifying the built-in loopback agent
	Web         fs.FS
}

type Server struct {
	cfg           Config
	store         *Store
	settings      *settingsStore
	agents        *agentRegistry
	udp           *udpServer
	hub           *hub
	orch          *orchestrator
	browserActive atomic.Int32
}

func New(cfg Config) (*Server, error) {
	st, err := NewStore(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("data dir %s: %w", cfg.DataDir, err)
	}
	u, err := newUDPServer(cfg.LoadPort, cfg.TimingPort)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, store: st, settings: loadSettings(cfg.DataDir, cfg.MaxRateMbps), agents: newAgentRegistry(), udp: u, hub: newHub()}
	s.orch = &orchestrator{srv: s}
	s.agents.onChg = func() { s.hub.publish(map[string]any{"type": "agents", "agents": s.agents.List()}) }
	return s, nil
}

func (s *Server) ListenAndServe() error {
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(s.cfg.Web))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /api/status", s.apiStatus)
	mux.HandleFunc("GET /api/agents", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.agents.List()) })
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.settings.Get()) })
	mux.HandleFunc("GET /api/settings/defaults", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, DefaultSettings()) })
	mux.HandleFunc("PUT /api/settings", s.apiPutSettings)
	mux.HandleFunc("POST /api/tests", s.apiStartTest)
	mux.HandleFunc("GET /api/tests/current", s.apiCurrent)
	mux.HandleFunc("POST /api/tests/current/abort", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]bool{"aborted": s.orch.Abort()})
	})
	mux.HandleFunc("GET /api/results", s.apiResults)
	mux.HandleFunc("GET /api/results.csv", s.apiResultsCSV)
	mux.HandleFunc("POST /api/results", s.apiPostResult)
	mux.HandleFunc("GET /api/results/{id}", s.apiResult)
	mux.HandleFunc("GET /api/results/{id}/csv", s.apiResultCSV)
	mux.HandleFunc("DELETE /api/results/{id}", s.apiDeleteResult)
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		s.hub.serve(w, r, func() []any {
			evs := []any{map[string]any{"type": "agents", "agents": s.agents.List()}}
			if t, live := s.orch.snapshot(); t != nil {
				evs = append(evs, map[string]any{"type": "test", "test": t})
				evs = append(evs, live...)
			}
			return evs
		})
	})
	mux.HandleFunc("GET /ws/agent", func(w http.ResponseWriter, r *http.Request) { s.agents.handleAgentWS(w, r, s.cfg.SelfToken) })
	mux.HandleFunc("GET /ws/browser/probe", s.handleBrowserProbe)
	mux.HandleFunc("GET /ws/browser/down", s.handleBrowserDown)
	mux.HandleFunc("GET /ws/browser/up", s.handleBrowserUp)

	srv := &http.Server{Addr: ":" + strconv.Itoa(s.cfg.HTTPPort), Handler: logRequests(mux), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("http: listening on :%d", s.cfg.HTTPPort)
	return srv.ListenAndServe()
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			log.Printf("%s %s %s", r.RemoteAddr, r.Method, r.URL.Path)
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (s *Server) apiStatus(w http.ResponseWriter, r *http.Request) {
	cur, _ := s.orch.snapshot()
	writeJSON(w, 200, map[string]any{
		"version": Version, "hostname": s.cfg.Hostname, "agents": s.agents.List(), "current": cur,
		"settings": s.settings.Get(), "load_port": s.cfg.LoadPort, "timing_port": s.cfg.TimingPort,
		"kernel_timestamps": udptest.KernelTimestamps, "max_rate_mbps": s.cfg.MaxRateMbps, "metrics": Metrics,
	})
}

func (s *Server) apiPutSettings(w http.ResponseWriter, r *http.Request) {
	var set Settings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&set); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := set.Normalize(s.cfg.MaxRateMbps); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.settings.Set(set); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, set)
}

func (s *Server) apiStartTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent    string    `json:"agent"`
		Label    string    `json:"label"`
		Settings *Settings `json:"settings"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, 400, err)
		return
	}
	set := s.settings.Get()
	if req.Settings != nil {
		set = *req.Settings
	}
	if err := set.Normalize(s.cfg.MaxRateMbps); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Agent == "" {
		if l := s.agents.List(); len(l) > 0 {
			req.Agent = l[0].Name
		}
	}
	if len(req.Label) > 120 {
		req.Label = req.Label[:120]
	}
	t, err := s.orch.Start(req.Agent, req.Label, set)
	if err != nil {
		code := 400
		if errors.Is(err, ErrBusy) {
			code = 409
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, 202, t)
}

func (s *Server) apiCurrent(w http.ResponseWriter, r *http.Request) {
	t, _ := s.orch.snapshot()
	if t == nil {
		writeErr(w, 404, errors.New("no test has run since startup"))
		return
	}
	writeJSON(w, 200, t)
}

func (s *Server) apiResults(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.List()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if l == nil {
		l = []*TestResult{}
	}
	writeJSON(w, 200, l)
}

func (s *Server) apiResultsCSV(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.List()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="netcheck-results.csv"`)
	_ = WriteCSV(w, l)
}

func (s *Server) apiResult(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, errors.New("not found"))
		return
	}
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="netcheck-%s.json"`, t.ID))
	}
	writeJSON(w, 200, t)
}

func (s *Server) apiResultCSV(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, errors.New("not found"))
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="netcheck-%s.csv"`, t.ID))
	_ = WriteCSV(w, []*TestResult{t})
}

func (s *Server) apiDeleteResult(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Delete(r.PathValue("id")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeErr(w, 404, errors.New("not found"))
			return
		}
		writeErr(w, 500, err)
		return
	}
	w.WriteHeader(204)
}

// apiPostResult stores a browser-mode result after re-rating it server side.
func (s *Server) apiPostResult(w http.ResponseWriter, r *http.Request) {
	var t TestResult
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&t); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := t.Settings.Normalize(s.cfg.MaxRateMbps); err != nil {
		writeErr(w, 400, err)
		return
	}
	now := time.Now()
	t.ID = NewID(now)
	t.Mode = "browser"
	t.Version = Version
	t.Server = s.cfg.Hostname
	t.UserAgent = r.UserAgent()
	if t.StartedAt.IsZero() {
		t.StartedAt = now
	}
	t.FinishedAt = &now
	if t.Status == "" {
		t.Status = "done"
	}
	if t.Agent == "" {
		t.Agent = "browser"
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	t.AgentAddr = host
	RateTest(&t)
	if err := s.store.Save(&t); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 201, t)
}
