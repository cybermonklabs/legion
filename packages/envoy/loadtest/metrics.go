package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

var metricsPrefixes = []string{"dispatch_", poolAcquireMetric, advisoryLockPrefix}

const (
	poolAcquireMetric  = "envoy_dispatch_db_pool_acquire_seconds"
	advisoryLockPrefix = "envoy_dispatch_advisory_lock_"
)

func metricKey(name string, labels map[string]string) string {
	if len(labels) == 0 {
		return name
	}
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('{')
	for i, k := range slices.Sorted(maps.Keys(labels)) {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k + `="` + labelEscaper.Replace(labels[k]) + `"`)
	}
	b.WriteByte('}')
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func parseMetrics(r io.Reader, prefixes ...string) (map[string]float64, error) {
	out := map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, labels, value, err := parseMetricLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
			out[metricKey(name, labels)] = value
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func parseMetricLine(line string) (name string, labels map[string]string, value float64, err error) {
	end := strings.IndexAny(line, "{ \t")
	if end <= 0 {
		return "", nil, 0, fmt.Errorf("%q is not a sample", line)
	}
	name, rest := line[:end], line[end:]
	if rest[0] == '{' {
		if labels, rest, err = parseLabels(rest[1:]); err != nil {
			return "", nil, 0, fmt.Errorf("%q: %w", line, err)
		}
	}
	fields := strings.Fields(rest)
	if len(fields) < 1 || len(fields) > 2 {
		return "", nil, 0, fmt.Errorf("%q has no value or more than a value and a timestamp", line)
	}
	if value, err = strconv.ParseFloat(fields[0], 64); err != nil {
		return "", nil, 0, fmt.Errorf("%q: value: %w", line, err)
	}
	return name, labels, value, nil
}

func parseLabels(s string) (map[string]string, string, error) {
	labels := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t")
		if strings.HasPrefix(s, "}") {
			return labels, s[1:], nil
		}
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return nil, "", fmt.Errorf("a label has no name=")
		}
		key := strings.TrimSpace(s[:eq])
		s = strings.TrimLeft(s[eq+1:], " \t")
		if !strings.HasPrefix(s, `"`) {
			return nil, "", fmt.Errorf("label %s has no quoted value", key)
		}
		var v strings.Builder
		i, closed := 1, false
		for ; i < len(s); i++ {
			c := s[i]
			if c == '"' {
				closed = true
				break
			}
			if c == '\\' && i+1 < len(s) {
				i++
				switch s[i] {
				case 'n':
					v.WriteByte('\n')
				default:
					v.WriteByte(s[i])
				}
				continue
			}
			v.WriteByte(c)
		}
		if !closed {
			return nil, "", fmt.Errorf("label %s has an unclosed value", key)
		}
		labels[key] = v.String()
		s = strings.TrimLeft(s[i+1:], " \t")
		switch {
		case strings.HasPrefix(s, ","):
			s = s[1:]
		case strings.HasPrefix(s, "}"):
		default:
			return nil, "", fmt.Errorf("label %s is followed by neither , nor }", key)
		}
	}
}

func splitMetricKey(key string) (string, map[string]string) {
	name, rest, ok := strings.Cut(key, "{")
	if !ok {
		return key, nil
	}
	labels, _, err := parseLabels(rest)
	if err != nil {
		return name, nil
	}
	return name, labels
}

func scrapeMetrics(base string) (map[string]float64, error) {
	url := base + "/metrics"
	body, err := getOK(context.Background(), shortClient, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	m, err := parseMetrics(body, metricsPrefixes...)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("GET %s: no series of %s*", redactURL(url), strings.Join(metricsPrefixes, "* or "))
	}
	return m, nil
}

type histBucket struct {
	le    float64
	count float64
}

func histogramPct(buckets []histBucket, p float64) (float64, bool) {
	bs := slices.Clone(buckets)
	sort.Slice(bs, func(i, j int) bool { return bs[i].le < bs[j].le })
	if len(bs) == 0 {
		return 0, false
	}
	total := bs[len(bs)-1].count
	if total <= 0 {
		return 0, false
	}
	rank := max(math.Ceil(p/100*total), 1)
	for _, b := range bs {
		if b.count >= rank {
			return b.le, true
		}
	}
	return math.Inf(1), true
}

type metricsSummary struct {
	Scraped               int                    `json:"scraped"`
	Skipped               int                    `json:"skipped"`
	Pools                 map[string]poolMetrics `json:"pools,omitempty"`
	CheckoutsPerRequest   *float64               `json:"checkouts_per_request"`
	HTTPQueuedMax         map[string]float64     `json:"http_queued_max,omitempty"`
	HTTPInFlightMax       map[string]float64     `json:"http_in_flight_max,omitempty"`
	HTTPRefused           map[string]float64     `json:"http_refused,omitempty"`
	DocWriterQueuedMax    *float64               `json:"doc_writer_queued_max"`
	SettlementsRunningMax *float64               `json:"settlements_running_max"`
	SettlementsWaitingMax *float64               `json:"settlements_waiting_max"`
	LogDropped            *float64               `json:"log_dropped"`
}

type poolMetrics struct {
	WaitingMax        *float64 `json:"waiting_max"`
	InUseMax          *float64 `json:"in_use_max"`
	AcquireP99Ms      *float64 `json:"acquire_p99_ms"`
	AcquireP99AboveMs *float64 `json:"acquire_p99_above_ms,omitempty"`
	Checkouts         *float64 `json:"checkouts"`
}

func inWindowScrapes(ss []sample) (ok []sample, skipped int) {
	for _, s := range ss {
		if !s.InWindow {
			continue
		}
		if slices.Contains(s.FailedReads, readMetrics) || s.Metrics == nil {
			skipped++
			continue
		}
		ok = append(ok, s)
	}
	return ok, skipped
}

func summarizeMetrics(ss []sample, answered int) metricsSummary {
	var out metricsSummary
	ok, skipped := inWindowScrapes(ss)
	out.Scraped, out.Skipped = len(ok), skipped
	if len(ok) == 0 {
		return out
	}
	first, last := ok[0].Metrics, ok[len(ok)-1].Metrics
	deltas := len(ok) >= 2
	maxOf := func(keep func(name string, labels map[string]string) (string, bool)) map[string]float64 {
		m := map[string]float64{}
		for _, s := range ok {
			for key, v := range s.Metrics {
				name, labels := splitMetricKey(key)
				if group, keepIt := keep(name, labels); keepIt {
					if old, seen := m[group]; !seen || v > old {
						m[group] = v
					}
				}
			}
		}
		return m
	}
	deltaOf := func(keep func(name string, labels map[string]string) (string, bool)) map[string]float64 {
		m := map[string]float64{}
		if !deltas {
			return m
		}
		for key, v := range last {
			name, labels := splitMetricKey(key)
			if group, keepIt := keep(name, labels); keepIt {
				m[group] += v - first[key]
			}
		}
		return m
	}
	by := func(metric, label string) func(string, map[string]string) (string, bool) {
		return func(name string, labels map[string]string) (string, bool) {
			if name != metric {
				return "", false
			}
			return labels[label], true
		}
	}
	ptr := func(m map[string]float64, k string) *float64 {
		if v, ok := m[k]; ok {
			return &v
		}
		return nil
	}

	waiting := maxOf(by("dispatch_db_pool_waiting", "pool"))
	inUse := maxOf(by("dispatch_db_pool_in_use_conns", "pool"))
	checkouts := deltaOf(by(poolAcquireMetric+"_count", "pool"))
	buckets := map[string][]histBucket{}
	if deltas {
		for key, v := range last {
			name, labels := splitMetricKey(key)
			if name != poolAcquireMetric+"_bucket" {
				continue
			}
			le, err := strconv.ParseFloat(labels["le"], 64)
			if err != nil {
				continue
			}
			buckets[labels["pool"]] = append(buckets[labels["pool"]], histBucket{le: le, count: v - first[key]})
		}
	}
	pools := map[string]bool{}
	for _, m := range []map[string]float64{waiting, inUse, checkouts} {
		for p := range m {
			pools[p] = true
		}
	}
	for p := range buckets {
		pools[p] = true
	}
	if len(pools) > 0 {
		out.Pools = map[string]poolMetrics{}
	}
	for p := range pools {
		pm := poolMetrics{WaitingMax: ptr(waiting, p), InUseMax: ptr(inUse, p), Checkouts: ptr(checkouts, p)}
		if le, found := histogramPct(buckets[p], 99); found {
			if math.IsInf(le, 1) {
				finiteMax := 0.0
				for _, b := range buckets[p] {
					if !math.IsInf(b.le, 1) {
						finiteMax = max(finiteMax, b.le)
					}
				}
				above := finiteMax * 1000
				pm.AcquireP99AboveMs = &above
			} else {
				ms := le * 1000
				pm.AcquireP99Ms = &ms
			}
		}
		out.Pools[p] = pm
	}
	if c, has := checkouts["requests"]; has && answered > 0 {
		v := (c + checkouts["request-role"]) / float64(answered)
		out.CheckoutsPerRequest = &v
	}
	nonEmpty := func(m map[string]float64) map[string]float64 {
		if len(m) == 0 {
			return nil
		}
		return m
	}
	out.HTTPQueuedMax = nonEmpty(maxOf(by("dispatch_http_queued", "class")))
	out.HTTPInFlightMax = nonEmpty(maxOf(by("dispatch_http_in_flight", "class")))
	out.HTTPRefused = nonEmpty(deltaOf(by("dispatch_http_refused_total", "reason")))
	single := func(metric string) func(string, map[string]string) (string, bool) {
		return func(name string, _ map[string]string) (string, bool) { return "", name == metric }
	}
	out.DocWriterQueuedMax = ptr(maxOf(single("dispatch_doc_writer_queued")), "")
	out.SettlementsRunningMax = ptr(maxOf(single("dispatch_settlements_running")), "")
	out.SettlementsWaitingMax = ptr(maxOf(single("dispatch_settlements_waiting")), "")
	out.LogDropped = ptr(deltaOf(single("dispatch_log_dropped_total")), "")
	return out
}
