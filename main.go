// netcheck — self-hosted network load, latency and jitter tester.
//
//	netcheck server   web UI + test server (default)
//	netcheck agent    client mode: run the far end of UDP tests on another machine
//	netcheck run      start a test from the command line and print the results
//	netcheck healthcheck
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/soundcredit/netcheck/internal/agent"
	"github.com/soundcredit/netcheck/internal/server"
	"github.com/soundcredit/netcheck/web"
)

var version = "dev"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	server.Version = version
	cmd := "server"
	args := os.Args[1:]
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	if c := os.Getenv("NETCHECK_MODE"); c != "" && len(os.Args) == 1 {
		cmd = c
	}
	var err error
	switch cmd {
	case "server":
		err = runServer(args)
	case "agent", "client":
		err = runAgent(args)
	case "run", "test":
		os.Exit(runCLI(args))
	case "healthcheck":
		err = healthcheck()
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (server | agent | run | healthcheck | version)\n", cmd)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func signalCtx() context.Context {
	ctx, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	return ctx
}

func runServer(args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	httpPort := fs.Int("http-port", envInt("NETCHECK_HTTP_PORT", 8080), "web UI / API port (env NETCHECK_HTTP_PORT)")
	loadPort := fs.Int("load-port", envInt("NETCHECK_LOAD_PORT", 9201), "UDP port for load + RTT probes (env NETCHECK_LOAD_PORT)")
	timingPort := fs.Int("timing-port", envInt("NETCHECK_TIMING_PORT", 9202), "UDP port for the Dante-style timing stream (env NETCHECK_TIMING_PORT)")
	data := fs.String("data", env("NETCHECK_DATA", "/data"), "directory for settings and results (env NETCHECK_DATA)")
	maxRate := fs.Float64("max-rate", float64(envInt("NETCHECK_MAX_RATE_MBPS", 1000)), "highest stage rate allowed, Mbit/s (env NETCHECK_MAX_RATE_MBPS)")
	self := fs.Bool("self-agent", envBool("NETCHECK_SELF_AGENT", true), "run a built-in loopback agent (env NETCHECK_SELF_AGENT)")
	_ = fs.Parse(args)

	host, _ := os.Hostname()
	host = env("NETCHECK_SERVER_NAME", host)
	tok := make([]byte, 12)
	_, _ = rand.Read(tok)
	cfg := server.Config{HTTPPort: *httpPort, LoadPort: *loadPort, TimingPort: *timingPort, DataDir: *data,
		MaxRateMbps: *maxRate, Hostname: host, SelfToken: hex.EncodeToString(tok), Web: web.FS}
	s, err := server.New(cfg)
	if err != nil {
		return err
	}
	if *self {
		go func() {
			time.Sleep(300 * time.Millisecond)
			_ = agent.Run(context.Background(), agent.Options{Server: fmt.Sprintf("http://127.0.0.1:%d", *httpPort),
				Name: "self-loopback", UDPHost: "127.0.0.1", SelfToken: cfg.SelfToken, Version: version})
		}()
	}
	log.Printf("netcheck %s server starting (data %s)", version, *data)
	return s.ListenAndServe()
}

func runAgent(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	srv := fs.String("server", env("NETCHECK_SERVER", ""), "server URL, e.g. http://10.0.0.5:8080 (env NETCHECK_SERVER)")
	name := fs.String("name", env("NETCHECK_AGENT_NAME", ""), "name shown in the UI (env NETCHECK_AGENT_NAME, default hostname)")
	udpHost := fs.String("udp-host", env("NETCHECK_UDP_HOST", ""), "server address for UDP if different from the URL host (env NETCHECK_UDP_HOST)")
	_ = fs.Parse(args)
	if *srv == "" {
		return fmt.Errorf("agent mode needs --server http://<server-ip>:8080")
	}
	return agent.Run(signalCtx(), agent.Options{Server: *srv, Name: *name, UDPHost: *udpHost, Version: version})
}

func healthcheck() error {
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", envInt("NETCHECK_HTTP_PORT", 8080)))
	if err != nil {
		return err
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("status %d", r.StatusCode)
	}
	return nil
}
