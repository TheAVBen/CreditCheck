package server

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/soundcredit/netcheck/internal/udptest"
)

type CtrlMsg = udptest.CtrlMsg

type AgentInfo struct {
	Name        string    `json:"name"`
	Addr        string    `json:"addr"`
	Host        string    `json:"host"`
	Version     string    `json:"version"`
	KernelTS    bool      `json:"kernel_ts"`
	ConnectedAt time.Time `json:"connected_at"`
	Self        bool      `json:"self"`
}

type agentConn struct {
	info    AgentInfo
	ws      *websocket.Conn
	wmu     sync.Mutex
	mu      sync.Mutex
	results map[uint32]chan udptest.AgentStageResult
	ivs     map[uint32]func(udptest.AgentInterval)
	closed  chan struct{}
}

func (a *agentConn) send(m CtrlMsg) error {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	_ = a.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return a.ws.WriteJSON(m)
}

type agentRegistry struct {
	mu     sync.Mutex
	agents map[string]*agentConn
	onChg  func()
}

func newAgentRegistry() *agentRegistry { return &agentRegistry{agents: map[string]*agentConn{}} }

func (r *agentRegistry) List() []AgentInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]AgentInfo, 0, len(r.agents))
	for _, a := range r.agents {
		out = append(out, a.info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Self != out[j].Self {
			return out[i].Self
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (r *agentRegistry) Get(name string) *agentConn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agents[name]
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  64 << 10,
	WriteBufferSize: 64 << 10,
	CheckOrigin:     func(r *http.Request) bool { return true }, // LAN tool, no cookies/auth to protect
}

// handleAgentWS is the control channel an agent dials into.
func (r *agentRegistry) handleAgentWS(w http.ResponseWriter, req *http.Request, selfToken string) {
	ws, err := upgrader.Upgrade(w, req, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello CtrlMsg
	if err := ws.ReadJSON(&hello); err != nil || hello.Type != "hello" || hello.Name == "" {
		return
	}
	host, _, _ := net.SplitHostPort(req.RemoteAddr)
	a := &agentConn{
		info: AgentInfo{Name: hello.Name, Addr: host, Host: hello.Host, Version: hello.Version, KernelTS: hello.KernelTS,
			ConnectedAt: time.Now(), Self: selfToken != "" && req.URL.Query().Get("self") == selfToken},
		ws: ws, results: map[uint32]chan udptest.AgentStageResult{}, ivs: map[uint32]func(udptest.AgentInterval){}, closed: make(chan struct{}),
	}
	r.mu.Lock()
	if old := r.agents[a.info.Name]; old != nil {
		old.ws.Close()
	}
	r.agents[a.info.Name] = a
	r.mu.Unlock()
	log.Printf("agent connected: %s from %s", a.info.Name, host)
	if r.onChg != nil {
		r.onChg()
	}
	defer func() {
		close(a.closed)
		r.mu.Lock()
		if r.agents[a.info.Name] == a {
			delete(r.agents, a.info.Name)
		}
		r.mu.Unlock()
		log.Printf("agent disconnected: %s", a.info.Name)
		if r.onChg != nil {
			r.onChg()
		}
	}()

	// keepalive
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(30 * time.Second)) })
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-a.closed:
				return
			case <-t.C:
				a.wmu.Lock()
				_ = ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				a.wmu.Unlock()
			}
		}
	}()
	for {
		_ = ws.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, b, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var m CtrlMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		switch m.Type {
		case "interval":
			if m.Interval != nil {
				a.mu.Lock()
				fn := a.ivs[m.Interval.Session]
				a.mu.Unlock()
				if fn != nil {
					fn(*m.Interval)
				}
			}
		case "stage_result":
			if m.Result != nil {
				a.mu.Lock()
				ch := a.results[m.Result.Session]
				a.mu.Unlock()
				if ch != nil {
					select {
					case ch <- *m.Result:
					default:
					}
				}
			}
		}
	}
}
