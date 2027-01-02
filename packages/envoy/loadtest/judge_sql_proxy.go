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

const (
	cgroupSQLProxyContainer      = "cloud-sql-proxy"
	cgroupServerSQLProxyRole     = "dispatch-sql-proxy"
	cgroupDriverSQLProxyRole     = "runner-sql-proxy"
	measureVoidSQLProxyCPUFormat = "void.sql_proxy.%s.cpu_p95"
	sqlProxyNoLimit              = "no sample of it states a CPU limit (cpu.max)"
)

// sqlProxyReading is one Auth Proxy's use of its CPUs in each whole minute of the window, nil where no
// good samples span it. It holds the minutes themselves, since cgroup.jsonl stays in the Job.
type sqlProxyReading struct {
	Role       string          `json:"role"`
	Pod        string          `json:"pod"`
	LimitCores *float64        `json:"limit_cores"`
	Minutes    []*cgroupMinute `json:"minutes,omitempty"`
	Unmeasured string          `json:"unmeasured,omitempty"`
}

func (p sqlProxyReading) name() string { return cmp.Or(p.Pod, p.Role) }

func (p sqlProxyReading) cores() []float64 {
	var cores []float64
	for _, m := range p.Minutes {
		if m != nil {
			cores = append(cores, m.Cores)
		}
	}
	slices.Sort(cores)
	return cores
}

// On a run that is proxied, a proxy with no sample is given as unmeasured: left out, it would void nothing.
func readSQLProxies(step string, procs []dispatchProcess, ws, we time.Time, proxied bool) ([]sqlProxyReading, error) {
	return readSQLProxySamples(filepath.Join(step, "cgroup.jsonl"), procs, ws, we, proxied)
}

func readSQLProxySamples(path string, procs []dispatchProcess, ws, we time.Time, proxied bool) ([]sqlProxyReading, error) {
	pods := map[string]*roleSamples{}
	missing := filepath.Base(path) + " holds no sample of its " + cgroupSQLProxyContainer + " container in the window"
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		missing = "the step holds no " + filepath.Base(path)
	} else if pods, err = readCgroupSamplesBy(path, ws, we, we, func(s *cgroupSample) string {
		if s.Container != cgroupSQLProxyContainer || s.Pod == "" {
			return ""
		}
		return s.Role + " " + s.Pod
	}); err != nil {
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
		if minutes := cgroupMinutes(w.good, w.prev, ws, we); slices.ContainsFunc(minutes, func(m *cgroupMinute) bool { return m != nil }) {
			r.Minutes = minutes
		} else {
			r.Unmeasured = "its samples span no whole minute of the window without a gap"
			if i := slices.IndexFunc(w.in, func(s cgroupSample) bool { return !s.good() }); i >= 0 {
				r.Unmeasured += "; its first failed read: " + cmp.Or(w.in[i].Error, "no reason given")
			}
		}
		out = append(out, r)
	}
	if !proxied {
		return out, nil
	}
	for _, p := range procs {
		if p.Pod != "" && !slices.ContainsFunc(out, func(r sqlProxyReading) bool { return r.Pod == p.Pod }) {
			out = append(out, sqlProxyReading{Role: cgroupServerSQLProxyRole, Pod: p.Pod, Unmeasured: missing})
		}
	}
	if !slices.ContainsFunc(out, func(r sqlProxyReading) bool { return r.Role == cgroupDriverSQLProxyRole }) {
		out = append(out, sqlProxyReading{Role: cgroupDriverSQLProxyRole, Unmeasured: missing})
	}
	return out, nil
}

const unitCores = "cores"

func sqlProxyMeasures(proxies []sqlProxyReading) []measure {
	var out []measure
	for _, p := range proxies {
		base := "sql_proxy." + p.name() + "."
		if p.Unmeasured != "" {
			for _, line := range []string{"cores.mean", "cores.p95_1m", "cores.max_1m"} {
				out = append(out, unmeasuredDiagnostic(base+line, unitCores, p.Unmeasured))
			}
			out = append(out, unmeasuredDiagnostic(base+"throttled_s", unitSeconds, p.Unmeasured))
			continue
		}
		cores := p.cores()
		sum, throttled := 0.0, 0.0
		for _, m := range p.Minutes {
			if m != nil {
				sum += m.Cores
				throttled += m.ThrottledS
			}
		}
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
			out = append(out, unmeasuredDiagnostic(base+"cores.limit", unitCores, sqlProxyNoLimit))
		} else {
			out = append(out, diagnostic(base+"cores.limit", *p.LimitCores, unitCores))
		}
	}
	return out
}

func sqlProxyVoidMeasures(proxies []sqlProxyReading) []measure {
	var out []measure
	for _, p := range proxies {
		cpu := podCPUReading{Pod: p.name(), LimitCores: p.LimitCores, Unmeasured: p.Unmeasured}
		if cores := p.cores(); len(cores) > 0 {
			cpu.Minutes, cpu.CoresP95 = len(cores), new(nearestRank(cores, 0.95))
		}
		if cpu.Unmeasured == "" && cpu.LimitCores == nil {
			cpu.Unmeasured = sqlProxyNoLimit
		}
		out = append(out, podCPUVoidMeasure(measureVoidSQLProxyCPUFormat, cpu))
	}
	return out
}
