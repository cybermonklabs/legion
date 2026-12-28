package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const cgroupSQLProxyContainer = "cloud-sql-proxy"

// sqlProxyReading is one Auth Proxy's use of its CPUs in each whole minute of the window, nil where no
// good samples span it. It holds the minutes themselves, since cgroup.jsonl stays in the Job.
type sqlProxyReading struct {
	Role       string          `json:"role"`
	Pod        string          `json:"pod"`
	LimitCores *float64        `json:"limit_cores"`
	Minutes    []*cgroupMinute `json:"minutes,omitempty"`
	Unmeasured string          `json:"unmeasured,omitempty"`
}

func readSQLProxies(step string, ws, we time.Time) ([]sqlProxyReading, error) {
	path := filepath.Join(step, "cgroup.jsonl")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	pods, err := readCgroupSamplesBy(path, ws, we, we, func(s *cgroupSample) string {
		if s.Container != cgroupSQLProxyContainer || s.Pod == "" {
			return ""
		}
		return s.Role + " " + s.Pod
	})
	if err != nil {
		return nil, err
	}
	var out []sqlProxyReading
	for _, key := range sortedKeys(pods) {
		rs := pods[key]
		if len(rs.in) == 0 {
			continue
		}
		r := sqlProxyReading{Role: rs.in[0].Role, Pod: rs.in[0].Pod}
		w := rs.window(ws, we)
		for i := len(w.good) - 1; i >= 0 && r.LimitCores == nil; i-- {
			r.LimitCores = cpuMaxCores(w.good[i].CPUMax)
		}
		if minutes := cgroupMinutes(w.good, w.cut, ws, we); slices.ContainsFunc(minutes, func(m *cgroupMinute) bool { return m != nil }) {
			r.Minutes = minutes
		} else {
			r.Unmeasured = "its samples span no whole minute of the window without a gap"
			if i := slices.IndexFunc(w.in, func(s cgroupSample) bool { return !s.good() }); i >= 0 {
				r.Unmeasured += "; its first failed read: " + cmp.Or(w.in[i].Error, "no reason given")
			}
		}
		out = append(out, r)
	}
	return out, nil
}

const unitCores = "cores"

func sqlProxyMeasures(proxies []sqlProxyReading) []measure {
	var out []measure
	for _, p := range proxies {
		base := "sql_proxy." + p.Pod + "."
		if p.Unmeasured != "" {
			for _, line := range []string{"cores.mean", "cores.p95_1m", "cores.max_1m"} {
				out = append(out, unmeasuredDiagnostic(base+line, unitCores, p.Unmeasured))
			}
			out = append(out, unmeasuredDiagnostic(base+"throttled_s", unitSeconds, p.Unmeasured))
			continue
		}
		var cores []float64
		sum, throttled := 0.0, 0.0
		for _, m := range p.Minutes {
			if m != nil {
				cores = append(cores, m.Cores)
				sum += m.Cores
				throttled += m.ThrottledS
			}
		}
		slices.Sort(cores)
		over := fmt.Sprintf("over %d whole minutes of the window's %d", len(cores), len(p.Minutes))
		for _, line := range []struct {
			name  string
			value float64
			unit  string
		}{{"cores.mean", sum / float64(len(cores)), unitCores}, {"cores.p95_1m", nearestRank(cores, 0.95), unitCores},
			{"cores.max_1m", cores[len(cores)-1], unitCores}, {"throttled_s", throttled, unitSeconds}} {
			m := diagnostic(base+line.name, line.value, line.unit)
			m.Reason = over
			out = append(out, m)
		}
		if p.LimitCores == nil {
			out = append(out, unmeasuredDiagnostic(base+"cores.limit", unitCores, "no sample of it states a CPU limit (cpu.max)"))
		} else {
			out = append(out, diagnostic(base+"cores.limit", *p.LimitCores, unitCores))
		}
	}
	return out
}
