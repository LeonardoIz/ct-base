package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// metric is one family. Names and units follow OpenTelemetry; the Prometheus name is derived
// from them as OTLP receivers do, so that a metric is called the same whichever way it arrives.
type metric struct {
	name, unit, help string
	counter          bool
	samples          []sample
}

type sample struct {
	labels [][2]string
	value  float64
}

var units = map[string]string{"s": "seconds", "By": "bytes"}

func (m *metric) promName() string {
	n := strings.ReplaceAll(m.name, ".", "_")
	if u := units[m.unit]; u != "" {
		n += "_" + u
	}
	return n
}

// service is an entry of `ct ctl status --json`.
type service struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	State       string `json:"state"`
	Healthy     bool   `json:"healthy"`
	Pid         int    `json:"pid"`
	ExitCode    int    `json:"exit_code"`
	Runs        int    `json:"runs"`
	Failures    int    `json:"failures"`
	StartedAt   int64  `json:"started_at"`
	FinishedAt  int64  `json:"finished_at"`
	SucceededAt int64  `json:"succeeded_at"`
}

// states are ct's, see docs/configuration.md.
var states = []string{"waiting", "starting", "ready", "running", "done", "scheduled", "down",
	"restarting", "unready", "failed", "exited", "stopped"}

func collect() ([]metric, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ct", "ctl", "status", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("ct ctl status: %w", err)
	}
	var ss []service
	if err := json.Unmarshal(out, &ss); err != nil {
		return nil, fmt.Errorf("ct ctl status: %w", err)
	}
	return build(ss, readProcs("/proc")), nil
}

func build(ss []service, procs map[int]process) []metric {
	healthy := metric{name: "ct.service.healthy", help: "Whether ct considers the service healthy."}
	state := metric{name: "ct.service.state", help: "1 for the state the service is in, 0 for the others."}
	starts := metric{name: "ct.service.starts", counter: true, help: "Times the service was started."}
	failures := metric{name: "ct.service.failures", counter: true, help: "Times the service ended with an error or failed its liveness probe."}
	code := metric{name: "ct.service.last_exit_code", help: "Exit code of the last run that ended."}
	started := metric{name: "ct.service.last_start_timestamp", unit: "s", help: "When the service last started, in Unix time."}
	finished := metric{name: "ct.service.last_finish_timestamp", unit: "s", help: "When the service last ended, in Unix time."}
	succeeded := metric{name: "ct.service.last_success_timestamp", unit: "s", help: "When the service last ended with code 0, in Unix time."}
	cpu := metric{name: "ct.service.cpu", unit: "s", counter: true, help: "CPU time used by the processes of the service."}
	memory := metric{name: "ct.service.memory", unit: "By", help: "Resident memory of the processes of the service, counting shared pages in each."}
	processes := metric{name: "ct.service.processes", help: "Processes of the service."}

	children := map[int][]int{}
	for pid, p := range procs {
		children[p.parent] = append(children[p.parent], pid)
	}
	for _, s := range ss {
		label := [2]string{"service", s.Name}
		add := func(m *metric, v float64, more ...[2]string) {
			m.samples = append(m.samples, sample{append([][2]string{label}, more...), v})
		}
		since := func(m *metric, t int64) {
			if t > 0 {
				add(m, float64(t))
			}
		}
		add(&healthy, b2f(s.Healthy), [2]string{"type", s.Type})
		for _, st := range states {
			add(&state, b2f(s.State == st), [2]string{"state", st})
		}
		add(&starts, float64(s.Runs))
		add(&failures, float64(s.Failures))
		if s.FinishedAt > 0 {
			add(&code, float64(s.ExitCode))
		}
		since(&started, s.StartedAt)
		since(&finished, s.FinishedAt)
		since(&succeeded, s.SucceededAt)

		var total process
		n := 0
		todo := []int{s.Pid}
		for len(todo) > 0 {
			pid := todo[0]
			todo = todo[1:]
			p, ok := procs[pid]
			if pid == 0 || !ok {
				continue
			}
			n++
			total.cpu += p.cpu
			total.rss += p.rss
			todo = append(todo, children[pid]...)
		}
		if n > 0 {
			add(&cpu, total.cpu)
			add(&memory, total.rss)
			add(&processes, float64(n))
		}
	}
	var out []metric
	for _, m := range []metric{healthy, state, starts, failures, code, started, finished, succeeded, cpu, memory, processes} {
		if len(m.samples) > 0 {
			out = append(out, m)
		}
	}
	return out
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

type process struct {
	parent int
	cpu    float64 // seconds, with the children it has waited for, so it does not go down when they end
	rss    float64 // bytes
}

const clockTicks = 100 // USER_HZ, the same on every Linux architecture Go supports

func readProcs(dir string) map[int]process {
	out := map[int]process{}
	files, _ := filepath.Glob(filepath.Join(dir, "[0-9]*", "stat"))
	for _, f := range files {
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(f)))
		b, err := os.ReadFile(f)
		if err != nil {
			continue // it has just exited
		}
		if p, ok := parseStat(string(b)); ok {
			out[pid] = p
		}
	}
	return out
}

// parseStat parses /proc/<pid>/stat, see proc_pid_stat(5). The second field, the name in
// parentheses, may contain spaces and parentheses.
func parseStat(s string) (process, bool) {
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:]) // f[0] is field 3
	if len(f) < 22 {
		return process{}, false
	}
	n := func(field int) float64 { v, _ := strconv.ParseFloat(f[field-3], 64); return v }
	return process{
		parent: int(n(4)),
		cpu:    (n(14) + n(15) + n(16) + n(17)) / clockTicks,
		rss:    n(24) * float64(os.Getpagesize()),
	}, true
}

// otlp encodes ms as an ExportMetricsServiceRequest in OTLP's JSON encoding.
func otlp(ms []metric, name string, now time.Time) []byte {
	type obj = map[string]any
	attrs := func(kv ...[2]string) []obj {
		out := []obj{}
		for _, l := range kv {
			out = append(out, obj{"key": l[0], "value": obj{"stringValue": l[1]}})
		}
		return out
	}
	ts := strconv.FormatInt(now.UnixNano(), 10) // 64-bit integers are strings in this encoding
	var list []obj
	for _, m := range ms {
		var points []obj
		for _, s := range m.samples {
			points = append(points, obj{"attributes": attrs(s.labels...), "timeUnixNano": ts, "asDouble": s.value})
		}
		o := obj{"name": m.name, "unit": m.unit, "description": m.help}
		if m.counter {
			o["sum"] = obj{"dataPoints": points, "aggregationTemporality": 2, "isMonotonic": true} // 2: cumulative
		} else {
			o["gauge"] = obj{"dataPoints": points}
		}
		list = append(list, o)
	}
	host, _ := os.Hostname()
	b, _ := json.Marshal(obj{"resourceMetrics": []obj{{
		"resource":     obj{"attributes": attrs([2]string{"service.name", name}, [2]string{"service.instance.id", host})},
		"scopeMetrics": []obj{{"scope": obj{"name": "ct-metrics"}, "metrics": list}},
	}}})
	return b
}
