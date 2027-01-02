package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const metricsPrefix = "dispatch_"

const (
	poolWaitingGauge        = "dispatch_db_pool_waiting"
	httpQueuedGauge         = "dispatch_http_queued"
	httpInFlightGauge       = "dispatch_http_in_flight"
	httpRefusedCounter      = "dispatch_http_refused_total"
	docWriterQueuedGauge    = "dispatch_doc_writer_queued"
	settlementsRunningGauge = "dispatch_settlements_running"
	settlementsWaitingGauge = "dispatch_settlements_waiting"
	logDroppedCounter       = "dispatch_log_dropped_total"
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

type metricsPage struct {
	series   map[string]float64
	declared []string
	process  string
}

func parseMetrics(r io.Reader, prefixes ...string) (map[string]float64, error) {
	page, err := parseMetricsPage(r, prefixes...)
	return page.series, err
}

func parseMetricsPage(r io.Reader, prefixes ...string) (metricsPage, error) {
	out := metricsPage{series: map[string]float64{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if declared, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, _, _ := strings.Cut(declared, " ")
			out.declared = append(out.declared, name)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, labels, value, err := parseMetricLine(line)
		if err != nil {
			return metricsPage{}, fmt.Errorf("line %d: %w", n, err)
		}
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
			out.series[metricKey(name, labels)] = value
		}
	}
	if err := sc.Err(); err != nil {
		return metricsPage{}, err
	}
	slices.Sort(out.declared)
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

func scrapeMetricsPrefix(base string, prefixes ...string) (map[string]float64, error) {
	page, err := scrapeMetricsPage(base, prefixes...)
	return page.series, err
}

func scrapeMetricsPage(base string, prefixes ...string) (metricsPage, error) {
	url := base + "/metrics"
	resp, err := getResponse(context.Background(), shortClient, url)
	if err != nil {
		return metricsPage{}, err
	}
	defer resp.Body.Close()
	page, err := parseMetricsPage(resp.Body, prefixes...)
	if err != nil {
		return metricsPage{}, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	if len(page.series) == 0 {
		return metricsPage{}, fmt.Errorf("GET %s: no %s* series", redactURL(url), strings.Join(prefixes, "* or "))
	}
	page.process = resp.Header.Get(docs.ProcessHeader)
	return page, nil
}

func scrapeMetrics(base string) (map[string]float64, error) {
	return scrapeMetricsPrefix(base, metricsPrefix)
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
	rank := math.Floor(p/100*(total-1)) + 1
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
	Note                  string                 `json:"note,omitempty"`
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

func severalPodsNote(ss []sample) string {
	pods, read := map[string]bool{}, map[string]bool{}
	for _, s := range ss {
		if !s.InWindow {
			continue
		}
		for name := range s.Pods {
			pods[name] = true
		}
		if s.MetricsProcess != "" {
			pods[s.MetricsProcess], read[s.MetricsProcess] = true, true
		}
	}
	if len(pods) < 2 {
		return ""
	}
	reached := "one of them, unnamed"
	if len(read) > 0 {
		reached = "one of " + strings.Join(sortedKeys(read), ", ")
	}
	return fmt.Sprintf("%d Dispatch pods ran (%s) and each read of /metrics reached %s, so a maximum is one pod's, and the acquire p99, the checkouts, the refusals and the dropped log lines, which are deltas of one process's counters, are left out",
		len(pods), strings.Join(sortedKeys(pods), ", "), reached)
}

func summarizeMetrics(ss []sample, answered int) metricsSummary {
	var out metricsSummary
	var ok []sample
	for _, s := range ss {
		if !s.InWindow {
			continue
		}
		if slices.Contains(s.FailedReads, readMetrics) || s.Metrics == nil {
			out.Skipped++
			continue
		}
		out.Scraped++
		ok = append(ok, s)
	}
	if len(ok) == 0 {
		return out
	}
	canonical := func(series map[string]float64) map[string]float64 {
		var normalized map[string]float64
		for key := range series {
			_, labels := splitMetricKey(key)
			pool, hasPool := labels["pool"]
			if hasPool && sizingPoolName(pool) != pool {
				normalized = maps.Clone(series)
				break
			}
		}
		if normalized == nil {
			return series
		}
		for key, value := range series {
			name, labels := splitMetricKey(key)
			pool, hasPool := labels["pool"]
			if !hasPool || sizingPoolName(pool) == pool {
				continue
			}
			delete(normalized, key)
			labels["pool"] = sizingPoolName(pool)
			normalized[metricKey(name, labels)] += value
		}
		return normalized
	}
	first, last := canonical(ok[0].Metrics), canonical(ok[len(ok)-1].Metrics)
	out.Note = severalPodsNote(ss)
	deltas := len(ok) >= 2 && out.Note == ""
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
			group := labels[label]
			if label == "pool" {
				group = sizingPoolName(group)
			}
			return group, true
		}
	}
	ptr := func(m map[string]float64, k string) *float64 {
		if v, ok := m[k]; ok {
			return &v
		}
		return nil
	}

	waiting := maxOf(by(poolWaitingGauge, "pool"))
	inUse := maxOf(by("dispatch_db_pool_in_use_conns", "pool"))
	checkouts := deltaOf(by("dispatch_db_pool_acquire_seconds_count", "pool"))
	buckets := map[string][]histBucket{}
	if deltas {
		for key, v := range last {
			name, labels := splitMetricKey(key)
			if name != "dispatch_db_pool_acquire_seconds_bucket" {
				continue
			}
			le, err := strconv.ParseFloat(labels["le"], 64)
			if err != nil {
				continue
			}
			pool := sizingPoolName(labels["pool"])
			buckets[pool] = append(buckets[pool], histBucket{le: le, count: v - first[key]})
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
	if c, has := checkouts["shared"]; has && answered > 0 {
		v := c / float64(answered)
		out.CheckoutsPerRequest = &v
	}
	nonEmpty := func(m map[string]float64) map[string]float64 {
		if len(m) == 0 {
			return nil
		}
		return m
	}
	out.HTTPQueuedMax = nonEmpty(maxOf(by(httpQueuedGauge, "class")))
	out.HTTPInFlightMax = nonEmpty(maxOf(by(httpInFlightGauge, "class")))
	out.HTTPRefused = nonEmpty(deltaOf(by(httpRefusedCounter, "reason")))
	single := func(metric string) func(string, map[string]string) (string, bool) {
		return func(name string, _ map[string]string) (string, bool) { return "", name == metric }
	}
	out.DocWriterQueuedMax = ptr(maxOf(single(docWriterQueuedGauge)), "")
	out.SettlementsRunningMax = ptr(maxOf(single(settlementsRunningGauge)), "")
	out.SettlementsWaitingMax = ptr(maxOf(single(settlementsWaitingGauge)), "")
	out.LogDropped = ptr(deltaOf(single(logDroppedCounter)), "")
	return out
}

const envoyMetricsPrefix = "envoy_dispatch_"

const judgeScrapeInterval = 5 * time.Second

type processScrape struct {
	At          time.Time
	CompletedAt time.Time
	Series      map[string]float64
	Declared    []string `json:",omitempty"`
}

// endedBy is the one rule for the edges of a window: a scrape that began before an edge and ended
// after it lies past the edge. A record that keeps no end may have ended after any edge, so it is
// known to have ended by none.
func (s processScrape) endedBy(at time.Time) bool {
	return !s.CompletedAt.IsZero() && !s.CompletedAt.Before(s.At) && !s.CompletedAt.After(at)
}

type finalMetrics struct {
	Series   map[string]float64
	Complete bool
}

type dispatchProcess struct {
	Address        string
	Pod            string
	StartTime      time.Time
	Ended          bool
	Scrapes        []processScrape
	Final          *finalMetrics
	NoFinalSetting bool
	Unstamped      int64
}

type windowSeries struct {
	Delta      map[string]float64
	Unstamped  int64
	Unmeasured bool
	Reason     string
	Outside    map[string]float64
	Edges      []windowEdge
	ScrapeEnds []scrapeEnd
	ByScrape   []processByScrape `json:",omitempty"`
	Served     *servedSeries     `json:",omitempty"`

	RUMDisabled float64 `json:"-"`
}

func (w windowSeries) exports(histogram string) bool {
	for key := range w.Delta {
		if name, _ := splitMetricKey(key); name == histogram+"_count" {
			return true
		}
	}
	return false
}

type processByScrape struct {
	Address string    `json:"address"`
	Pod     string    `json:"pod,omitempty"`
	Last    time.Time `json:"last_scrape"`
	AfterS  float64   `json:"after_window_s"`
}

type servedSeries struct {
	Names    []string `json:"names"`
	Declared bool     `json:"declared"`
}

func servedSeriesOf(procs []dispatchProcess) *servedSeries {
	names, declared := map[string]bool{}, false
	hold := func(series map[string]float64) {
		for key := range series {
			name, _, _ := strings.Cut(key, "{")
			for _, suffix := range []string{"_bucket", "_sum", "_count"} {
				name = strings.TrimSuffix(name, suffix)
			}
			names[name] = true
		}
	}
	for _, p := range procs {
		for _, s := range p.Scrapes {
			hold(s.Series)
			for _, name := range s.Declared {
				names[name], declared = true, true
			}
		}
		if p.Final != nil {
			hold(p.Final.Series)
		}
	}
	return &servedSeries{Names: sortedKeys(names), Declared: declared}
}

func (s *servedSeries) lacks(name string) bool { return s != nil && !slices.Contains(s.Names, name) }

type windowEdge struct {
	Address string
	From    time.Time
	To      time.Time
}

type scrapeEnd struct {
	Address string
	At      time.Time
}

func processCounter(series map[string]float64) float64 {
	total := 0.0
	for key, v := range series {
		name, _ := splitMetricKey(key)
		if strings.HasSuffix(name, "_count") {
			total += v
		}
	}
	return total
}

func groupByProcess(address string, scrapes []processScrape) []dispatchProcess {
	var procs []dispatchProcess
	cur := -1
	last := math.Inf(-1)
	for _, s := range scrapes {
		if s.Series != nil {
			c := processCounter(s.Series)
			if cur < 0 || c < last {
				procs = append(procs, dispatchProcess{Address: address})
				cur = len(procs) - 1
			}
			last = c
		}
		if cur < 0 {
			procs = append(procs, dispatchProcess{Address: address})
			cur = len(procs) - 1
		}
		procs[cur].Scrapes = append(procs[cur].Scrapes, s)
	}
	return procs
}

func reducedScrapeSeries(series map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for key, v := range series {
		if name, _ := splitMetricKey(key); strings.HasSuffix(name, "_count") || name == outbox.OldestUnsentMetric || name == outboxWindowsMetric || slices.Contains(poolGauges, name) {
			out[key] = v
		}
	}
	return out
}

// cutReading names a histogram whose sum only one of two readings of a process holds while both
// hold its count, or "": reducedScrapeSeries has cut the other one, and a difference between the
// two would count that histogram from the process's start.
func cutReading(a, b map[string]float64) string {
	for _, pair := range [][2]map[string]float64{{a, b}, {b, a}} {
		for key := range pair[0] {
			name, _ := splitMetricKey(key)
			metric, isSum := strings.CutSuffix(name, "_sum")
			if !isSum {
				continue
			}
			_, whole := pair[1][key]
			if _, counted := pair[1][metric+"_count"+strings.TrimPrefix(key, name)]; counted && !whole {
				return metric
			}
		}
	}
	return ""
}

// A build of the server need not log a final metrics line. No process ends in the drain that
// cluster.sh keeps after the window, so a process scraped once more after it has counted every
// request that the window sent, and its last scrape stands for the line.
const finalScrapeDrain = time.Minute

func sampleWindow(windowStart, windowEnd time.Time, procs []dispatchProcess, interval time.Duration) windowSeries {
	out := windowSeries{Delta: map[string]float64{}, Outside: map[string]float64{}, Served: servedSeriesOf(procs)}
	if !windowStart.Before(windowEnd) {
		out.Unmeasured, out.Reason = true, "the measured window has no positive duration"
		return out
	}
	for _, p := range procs {
		out.Unstamped += p.Unstamped
		var good []processScrape
		for _, s := range p.Scrapes {
			if s.Series != nil {
				good = append(good, s)
			}
		}
		if len(good) == 0 && p.Final == nil {
			out.Unmeasured, out.Reason = true, "a process at "+p.Address+" had no scrape"
			continue
		}

		startedInWindow := !p.StartTime.IsZero() && !p.StartTime.Before(windowStart)
		var first map[string]float64
		from := 0
		if startedInWindow {
			if len(good) == 0 || good[0].At.Sub(p.StartTime) > 2*interval {
				out.Unmeasured, out.Reason = true, "the process at "+p.Address+" started in the window but its first scrape was not within two intervals of its start"
			}
		} else if len(good) == 0 {
			out.Unmeasured, out.Reason = true, "a process at "+p.Address+" had no scrape"
			continue
		} else {
			from = -1
			for i, s := range good {
				if s.endedBy(windowStart) {
					from = i
				}
			}
			if from < 0 {
				out.Unmeasured, out.Reason = true, "the process at "+p.Address+" has no scrape known to have completed at or before the window's start"
				for i, s := range good {
					if !s.At.After(windowStart) {
						from = i
					}
				}
			}
			if from < 0 || windowStart.Sub(good[from].At) > 2*interval {
				out.Unmeasured, out.Reason = true, "the process at "+p.Address+" has no scrape within two intervals at or before the window's start"
				continue
			}
			first = good[from].Series
		}
		for i := from + 1; i < len(good); i++ {
			if good[i].At.Sub(good[i-1].At) > 2*interval {
				out.Unmeasured, out.Reason = true, "a scrape of the process at "+p.Address+" was lost for more than two intervals"
			}
		}

		var last map[string]float64
		if len(good) > 0 {
			last = good[len(good)-1].Series
		}
		complete := p.Final != nil && p.Final.Complete
		if (p.Ended || p.Final != nil) && !complete && len(good) > 0 && !good[len(good)-1].At.Before(windowEnd.Add(finalScrapeDrain)) {
			at := good[len(good)-1].At
			out.ByScrape = append(out.ByScrape, processByScrape{Address: p.Address, Pod: p.Pod, Last: at, AfterS: at.Sub(windowEnd).Seconds()})
			p.Ended, p.Final = false, nil
		}
		switch {
		case p.NoFinalSetting:
			if len(good) > 0 {
				out.ScrapeEnds = append(out.ScrapeEnds, scrapeEnd{Address: p.Address, At: good[len(good)-1].At})
			}
		case p.Final != nil:
			if !p.Final.Complete {
				out.Unmeasured, out.Reason = true, "the process at "+p.Address+" ended with no complete final metrics line"
			}
			merged := maps.Clone(last)
			if merged == nil {
				merged = map[string]float64{}
			}
			maps.Copy(merged, p.Final.Series)
			last = merged
		case p.Ended:
			out.Unmeasured, out.Reason = true, "the process at "+p.Address+" ended with no complete final metrics line"
		}

		if metric := cutReading(first, last); metric != "" {
			out.Unmeasured, out.Reason = true, "the process at "+p.Address+" has only the count of "+metric+" in the first or the last scrape of the window"
			continue
		}
		var startInside, endInside map[string]float64
		startKnown, endKnown := startedInWindow, false
		startEdge := windowEdge{Address: p.Address, From: windowStart}
		endEdge := windowEdge{Address: p.Address, From: windowEnd}
		if from >= 0 && !startedInWindow {
			startEdge.From = good[from].At
		}
		for _, s := range good {
			if !startKnown && !s.At.Before(windowStart) {
				startInside, startKnown, startEdge.To = s.Series, true, s.CompletedAt
			}
			if s.endedBy(windowEnd) {
				endInside, endKnown, endEdge.From = s.Series, true, s.At
			}
		}
		if (p.Final == nil || p.NoFinalSetting) && len(good) > 0 {
			endEdge.To = good[len(good)-1].CompletedAt
		}
		startOutside, endOutside := false, false
		for key, v := range last {
			delta := v - first[key]
			out.Delta[key] += delta
			name, _ := splitMetricKey(key)
			if delta < 0 && strings.HasSuffix(name, "_count") {
				out.Unmeasured, out.Reason = true, "a histogram counter of the process at "+p.Address+" decreased in the window"
			}
			if !strings.HasSuffix(name, "_count") || delta <= 0 {
				continue
			}
			early := 0.0
			if !startedInWindow {
				early = delta
				if startKnown {
					early = max(0, startInside[key]-first[key])
				}
			}
			late := delta
			if endKnown {
				late = max(0, v-endInside[key])
			}
			out.Outside[key] += min(delta, early+late)
			startOutside, endOutside = startOutside || early > 0, endOutside || late > 0
		}
		if startOutside {
			out.Edges = append(out.Edges, startEdge)
		}
		if endOutside {
			out.Edges = append(out.Edges, endEdge)
		}
	}
	return out
}

type seriesHist struct {
	Buckets    []histBucket
	Count      float64
	Sum        float64
	Outside    float64
	Edges      []windowEdge
	ScrapeEnds []scrapeEnd
}

func aggregateHistogram(delta map[string]float64, metric string, keep func(labels map[string]string) bool) seriesHist {
	byLE := map[float64]float64{}
	var h seriesHist
	for key, v := range delta {
		name, labels := splitMetricKey(key)
		switch name {
		case metric + "_bucket":
			if !keep(labels) {
				continue
			}
			le := math.Inf(1)
			if labels["le"] != "+Inf" {
				parsed, err := strconv.ParseFloat(labels["le"], 64)
				if err != nil {
					continue
				}
				le = parsed
			}
			byLE[le] += v
		case metric + "_count":
			if keep(labels) {
				h.Count += v
			}
		case metric + "_sum":
			if keep(labels) {
				h.Sum += v
			}
		}
	}
	for le, count := range byLE {
		h.Buckets = append(h.Buckets, histBucket{le: le, count: count})
	}
	sort.Slice(h.Buckets, func(i, j int) bool { return h.Buckets[i].le < h.Buckets[j].le })
	return h
}

func (w windowSeries) histogram(metric string, keep func(map[string]string) bool) seriesHist {
	h := aggregateHistogram(w.Delta, metric, keep)
	for key, outside := range w.Outside {
		name, labels := splitMetricKey(key)
		if name == metric+"_count" && keep(labels) {
			h.Outside += outside
		}
	}
	h.Outside = min(h.Count, h.Outside)
	h.Edges, h.ScrapeEnds = w.Edges, w.ScrapeEnds
	return h
}

func (h seriesHist) guaranteedCount() float64 {
	return max(0, h.Count-h.Outside)
}

func (h seriesHist) edgeReason() string {
	reason := ""
	if h.Outside > 0 {
		reason = fmt.Sprintf("at most %g of %g observed samples may be outside the measured window; at least %g are in the window", h.Outside, h.Count, h.guaranteedCount())
		for _, edge := range h.Edges {
			until := "an unknown collection end"
			if !edge.To.IsZero() {
				until = edge.To.UTC().Format(time.RFC3339Nano)
			}
			reason += fmt.Sprintf("; %s edge from %s to %s", edge.Address, edge.From.UTC().Format(time.RFC3339Nano), until)
		}
	}
	if h.Count > 0 {
		for _, end := range h.ScrapeEnds {
			reason = joinReasons(reason, fmt.Sprintf("the process at %s ran without %s, so its window ends at its last scrape, at %s",
				end.Address, finalMetricsSetting, end.At.UTC().Format(time.RFC3339Nano)))
		}
	}
	return reason
}

func (h seriesHist) atOrBelow(le float64) float64 {
	count := 0.0
	for _, b := range h.Buckets {
		if b.le <= le {
			count = b.count
		}
	}
	return count
}

func (h seriesHist) interpolatedPercentile(p float64) (float64, bool) {
	if h.Count <= 0 || len(h.Buckets) == 0 {
		return 0, false
	}
	rank := p * h.Count
	lowerBound, lowerCount := 0.0, 0.0
	for _, b := range h.Buckets {
		if b.count >= rank {
			if math.IsInf(b.le, 1) {
				return lowerBound, true
			}
			if b.count == lowerCount {
				return b.le, true
			}
			return lowerBound + (b.le-lowerBound)*(rank-lowerCount)/(b.count-lowerCount), true
		}
		lowerBound, lowerCount = b.le, b.count
	}
	return lowerBound, true
}

const (
	poolGaugePrefix  = "dispatch_db_pool_"
	poolInUseGauge   = "dispatch_db_pool_in_use_conns"
	poolOpenGauge    = "dispatch_db_pool_open_conns"
	poolMaxGauge     = "dispatch_db_pool_max_conns"
	poolBackendGauge = "dispatch_db_pool_backend_conns"
)

var poolGauges = []string{poolInUseGauge, poolOpenGauge, poolMaxGauge, poolBackendGauge}

var processPrefixes = []string{envoyMetricsPrefix, poolGaugePrefix}

func scrapeEnvoyMetrics(base string) (metricsPage, error) {
	return scrapeMetricsPage(base, processPrefixes...)
}

const (
	finalMetricsLinePrefix = "dispatch: final metrics "
	finalMetricsEndMessage = "dispatch: final metrics end"
	finalMetricsSetting    = "DISPATCH_FINAL_METRICS_LOG"
)

func readFinalMetricsLog(r io.Reader) (*finalMetrics, int64, error) {
	series := map[string]float64{}
	var unstamped int64
	read, endLines, endSeen, endComplete := 0, 0, false, false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		text := strings.TrimSpace(sc.Text())
		if !strings.Contains(text, finalMetricsLinePrefix) && !strings.Contains(text, events.UnstampedMessage) {
			continue
		}
		fields, err := parseLineFields(text)
		if err != nil {
			continue
		}
		var msg string
		values := map[string]string{}
		for _, f := range fields {
			values[f.Key] = f.Value
			if f.Key == "msg" {
				msg = f.Value
			}
		}
		switch msg {
		case finalMetricsEndMessage:
			endSeen = true
			endComplete = values["complete"] == "true"
			endLines, _ = strconv.Atoi(values["lines"])
		case events.UnstampedMessage:
			if n, err := strconv.ParseInt(values["total"], 10, 64); err == nil {
				unstamped = n
			}
		default:
			line, ok := strings.CutPrefix(msg, finalMetricsLinePrefix)
			if !ok {
				continue
			}
			read++
			name, labels, value, err := parseMetricLine(strings.TrimSpace(line))
			if err == nil && strings.HasPrefix(name, envoyMetricsPrefix) {
				series[metricKey(name, labels)] = value
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	complete := endSeen && endComplete && endLines == read
	return &finalMetrics{Series: series, Complete: complete}, unstamped, nil
}

type podEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type podEnvSpec struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Name string      `json:"name"`
			Env  []podEnvVar `json:"env"`
		} `json:"containers"`
	} `json:"spec"`
}

func podsWithoutFinalMetricsLog(step string) map[string]bool {
	var pods []podEnvSpec
	for _, name := range []string{podsWindowStartFile, podsWindowEndFile, podsWindowDeletedFile} {
		b, err := os.ReadFile(filepath.Join(step, name))
		if err != nil {
			continue
		}
		var f struct {
			Items  []podEnvSpec `json:"items"`
			Events []struct {
				Object podEnvSpec `json:"object"`
			} `json:"events"`
		}
		if json.Unmarshal(b, &f) != nil {
			continue
		}
		pods = append(pods, f.Items...)
		for _, e := range f.Events {
			pods = append(pods, e.Object)
		}
	}
	without := map[string]bool{}
	for _, p := range pods {
		for _, c := range p.Spec.Containers {
			if c.Name == cgroupDispatchContainer {
				without[p.Metadata.Name] = !slices.ContainsFunc(c.Env, func(e podEnvVar) bool { return e.Name == finalMetricsSetting && e.Value == "1" })
			}
		}
	}
	return without
}
