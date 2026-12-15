// Package agent implements client mode: it dials the server's control
// WebSocket, waits for stage instructions, and runs the UDP side of each
// stage from this machine.
package agent

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/soundcredit/netcheck/internal/udptest"
)

type Options struct {
	Server    string // http(s)://host:port of the netcheck server
	Name      string
	UDPHost   string // override the host used for UDP (defaults to the server URL's host)
	SelfToken string // set only for the built-in loopback agent
	Version   string
}

// Run keeps a control connection to the server open until ctx is cancelled.
func Run(ctx context.Context, o Options) error {
	u, err := url.Parse(o.Server)
	if err != nil || u.Host == "" {
		return fmt.Errorf("bad server URL %q (want e.g. http://10.0.0.5:8080)", o.Server)
	}
	if o.UDPHost == "" {
		o.UDPHost = u.Hostname()
	}
	if o.Name == "" {
		o.Name, _ = os.Hostname()
	}
	ws := *u
	ws.Scheme = map[string]string{"https": "wss"}[u.Scheme]
	if ws.Scheme == "" {
		ws.Scheme = "ws"
	}
	ws.Path = strings.TrimSuffix(u.Path, "/") + "/ws/agent"
	if o.SelfToken != "" {
		ws.RawQuery = url.Values{"self": {o.SelfToken}}.Encode()
	}
	backoff := time.Second
	for {
		start := time.Now()
		err := session(ctx, ws.String(), o)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) > 30*time.Second {
			backoff = time.Second
		}
		log.Printf("agent: connection to %s ended (%v), retrying in %s", u.Host, err, backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 15*time.Second {
			backoff *= 2
		}
	}
}

func session(ctx context.Context, wsURL string, o Options) error {
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	c, _, err := d.DialContext(ctx, wsURL, nil)
	if err != nil {
		return err
	}
	defer c.Close()
	var wmu sync.Mutex
	send := func(m udptest.CtrlMsg) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := c.WriteJSON(m); err != nil {
			log.Printf("agent: send: %v", err)
		}
	}
	host, _ := os.Hostname()
	send(udptest.CtrlMsg{Type: "hello", Name: o.Name, Version: o.Version, Host: host, KernelTS: udptest.KernelTimestamps})
	shown := wsURL
	if i := strings.IndexByte(shown, '?'); i >= 0 {
		shown = shown[:i]
	}
	log.Printf("agent %q: connected to %s (UDP target %s)", o.Name, shown, o.UDPHost)

	go func() { <-ctx.Done(); c.Close() }()
	c.SetPingHandler(func(s string) error {
		wmu.Lock()
		defer wmu.Unlock()
		_ = c.SetReadDeadline(time.Now().Add(45 * time.Second))
		return c.WriteControl(websocket.PongMessage, []byte(s), time.Now().Add(5*time.Second))
	})

	var mu sync.Mutex
	stops := map[uint32]chan struct{}{}
	defer func() {
		mu.Lock()
		for _, s := range stops {
			close(s)
		}
		mu.Unlock()
	}()
	for {
		_ = c.SetReadDeadline(time.Now().Add(45 * time.Second))
		var m udptest.CtrlMsg
		if err := c.ReadJSON(&m); err != nil {
			return err
		}
		switch m.Type {
		case "stage_start":
			if m.Spec == nil {
				continue
			}
			spec := *m.Spec
			stop := make(chan struct{})
			mu.Lock()
			stops[spec.Session] = stop
			mu.Unlock()
			log.Printf("agent: stage %d %q up=%.1f down=%.1f Mbit/s for %d ms", spec.Index, spec.Name, spec.UpBps/1e6, spec.DownBps/1e6, spec.DurationMs)
			go func() {
				res := udptest.RunAgentStage(spec, o.UDPHost, stop, func(iv udptest.AgentInterval) {
					send(udptest.CtrlMsg{Type: "interval", Interval: &iv})
				})
				mu.Lock()
				if _, ok := stops[spec.Session]; ok {
					delete(stops, spec.Session)
				}
				mu.Unlock()
				if res.Error != "" {
					log.Printf("agent: stage %d error: %s", spec.Index, res.Error)
				}
				send(udptest.CtrlMsg{Type: "stage_result", Result: &res})
			}()
		case "abort":
			mu.Lock()
			if s, ok := stops[m.Session]; ok {
				close(s)
				delete(stops, m.Session)
			}
			mu.Unlock()
		}
	}
}

// ResolveHost is a small helper for diagnostics.
func ResolveHost(h string) string {
	ips, err := net.LookupHost(h)
	if err != nil || len(ips) == 0 {
		return h
	}
	return ips[0]
}
