package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/soundcredit/netcheck/internal/server"
	"github.com/soundcredit/netcheck/internal/stats"
)

// runCLI starts a test on a server against one of its agents, follows it,
// and prints the results table. Exit code: 0 pass, 1 warn, 2 fail, 3 error.
func runCLI(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	srv := fs.String("server", env("NETCHECK_SERVER", "http://127.0.0.1:8080"), "server URL")
	ag := fs.String("agent", "", "agent name (default: first listed)")
	label := fs.String("label", "", "free-text label stored with the result")
	dur := fs.Int("duration", 0, "seconds per load stage (default: server setting)")
	idle := fs.Int("idle", -1, "idle baseline seconds (default: server setting, 0 disables)")
	rates := fs.String("rates", "", "comma-separated stage rates in Mbit/s, e.g. 5,20,100")
	dir := fs.String("direction", "", "both | up | down")
	dante := fs.String("dante", "", "true/false: run the 1 ms Dante-style timing stream")
	asJSON := fs.Bool("json", false, "print the final result as JSON")
	_ = fs.Parse(args)
	base := strings.TrimSuffix(*srv, "/")
	cl := &http.Client{Timeout: 15 * time.Second}

	var set server.Settings
	if err := getJSON(cl, base+"/api/settings", &set); err != nil {
		fmt.Fprintln(os.Stderr, "cannot reach server:", err)
		return 3
	}
	if *dur > 0 {
		set.StageDurationS = *dur
	}
	if *idle >= 0 {
		set.IdleDurationS = *idle
	}
	if *rates != "" {
		set.RatesMbps = nil
		for _, p := range strings.Split(*rates, ",") {
			v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err != nil {
				fmt.Fprintln(os.Stderr, "bad rate:", p)
				return 3
			}
			set.RatesMbps = append(set.RatesMbps, v)
		}
	}
	if *dir != "" {
		set.Direction = *dir
	}
	if *dante != "" {
		set.Dante, _ = strconv.ParseBool(*dante)
	}
	body, _ := json.Marshal(map[string]any{"agent": *ag, "label": *label, "settings": set})
	resp, err := cl.Post(base+"/api/tests", "application/json", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 202 {
		fmt.Fprintf(os.Stderr, "start failed (%d): %s\n", resp.StatusCode, b)
		return 3
	}
	var t server.TestResult
	_ = json.Unmarshal(b, &t)
	fmt.Fprintf(os.Stderr, "test %s started against agent %q (%d stages)\n", t.ID, t.Agent, len(t.Stages))
	done := map[int]bool{}
	for {
		time.Sleep(time.Second)
		var cur server.TestResult
		if err := getJSON(cl, base+"/api/tests/current", &cur); err != nil || cur.ID != t.ID {
			continue
		}
		for _, st := range cur.Stages {
			if st.Rating != "" && !done[st.Index] {
				done[st.Index] = true
				fmt.Fprintf(os.Stderr, "  stage %-14s %s\n", st.Name, strings.ToUpper(st.Rating))
			}
		}
		if cur.Status != "running" {
			t = cur
			break
		}
	}
	if *asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		_ = e.Encode(t)
	} else {
		printTable(&t)
	}
	switch {
	case t.Status == "error":
		return 3
	case t.Rating == "fail":
		return 2
	case t.Rating == "warn":
		return 1
	}
	return 0
}

func getJSON(cl *http.Client, url string, v any) error {
	r, err := cl.Get(url)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", r.StatusCode)
	}
	return json.NewDecoder(r.Body).Decode(v)
}

func printTable(t *server.TestResult) {
	fmt.Printf("\nTest %s  agent=%s  status=%s  overall=%s  kernel-timestamps=%v\n\n", t.ID, t.Agent, t.Status, strings.ToUpper(t.Rating), t.KernelTS)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "stage\tdown Mb/s\tup Mb/s\tloss d/u %\tRTT p50/p95 ms\t+lat ms\tjitter d/u ms\tPDV99 d/u ms\tdante late %\tdante sugg ms\trating\t")
	num := func(s *stats.StreamResult, fn func(*stats.StreamResult) float64, prec int) string {
		if s == nil {
			return "-"
		}
		return strconv.FormatFloat(fn(s), 'f', prec, 64)
	}
	for _, st := range t.Stages {
		rtt := "-"
		if st.RTT != nil && st.RTT.Received > 0 {
			rtt = fmt.Sprintf("%.3f/%.3f", st.RTT.P50Ms, st.RTT.P95Ms)
		}
		add := "-"
		if st.AddedLatencyMs != nil {
			add = fmt.Sprintf("%.3f", *st.AddedLatencyMs)
		}
		late, sugg := "-", "-"
		var lv, sv float64 = -1, -1
		for _, d := range []*stats.StreamResult{st.DanteDown, st.DanteUp} {
			if d != nil && d.LatePct != nil && *d.LatePct > lv {
				lv = *d.LatePct
			}
			if d != nil && d.SuggestedLatencyMs != nil && (*d.SuggestedLatencyMs > sv || *d.SuggestedLatencyMs < 0) {
				sv = *d.SuggestedLatencyMs
			}
		}
		if lv >= 0 {
			late = fmt.Sprintf("%.4f", lv)
		}
		if sv > 0 {
			sugg = fmt.Sprintf("%g", sv)
		} else if sv < 0 && lv >= 0 {
			sugg = ">10"
		}
		rx := func(s *stats.StreamResult) float64 { return s.RxMbps }
		loss := func(s *stats.StreamResult) float64 { return s.LossPct }
		jit := func(s *stats.StreamResult) float64 { return s.JitterMs }
		pdv := func(s *stats.StreamResult) float64 { return s.PDVP99Ms }
		r := strings.ToUpper(st.Rating)
		if st.Error != "" {
			r += " (" + st.Error + ")"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s/%s\t%s\t%s\t%s/%s\t%s/%s\t%s\t%s\t%s\t\n", st.Name,
			num(st.Down, rx, 2), num(st.Up, rx, 2), num(st.Down, loss, 3), num(st.Up, loss, 3), rtt, add,
			num(st.Down, jit, 3), num(st.Up, jit, 3), num(st.Down, pdv, 3), num(st.Up, pdv, 3), late, sugg, r)
	}
	w.Flush()
	fmt.Println()
}
