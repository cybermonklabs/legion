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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// The Prometheus endpoint that DISPATCH_METRICS_ADDR names (GET /metrics). The 5 s sampler
// scrapes it and keeps every dispatch_* series in its sample (sample.Metrics). A scrape it
// does not answer is a failed read. summarizeMetrics reduces the in-window samples to the
// Pools and admission table.

const metricsPrefix = "dispatch_"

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

func parseMetrics(r io.Reader, prefix string) (map[string]float64, error) {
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
		if strings.HasPrefix(name, prefix) {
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

// scrapeMetricsPrefix GETs base/metrics and keeps its <prefix>* series; an error when the GET
// fails, answers other than 200, does not parse, or holds no such series.
func scrapeMetricsPrefix(base, prefix string) (map[string]float64, error) {
	url := base + "/metrics"
	body, err := getOK(context.Background(), shortClient, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	m, err := parseMetrics(body, prefix)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("GET %s: no %s* series", redactURL(url), prefix)
	}
	return m, nil
}

// scrapeMetrics keeps the load test's own dispatch_* series (a Dispatch build without the endpoint
// holds none).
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

// metricsSummary is Dispatch's /metrics over the window. Maxima are over the in-window samples
// whose scrape worked; deltas are from the first of them to the last, and need two. A value whose
// series no scrape held is absent (null).
type metricsSummary struct {
	// Scraped counts the in-window samples whose scrape worked, Skipped those whose scrape failed
	// (a Dispatch build without the endpoint, or no -metrics under -allow-foreign).
	Scraped int `json:"scraped"`
	Skipped int `json:"skipped"`
	// Pools holds each database pool, by its pool label.
	Pools map[string]poolMetrics `json:"pools,omitempty"`
	// CheckoutsPerRequest is the requests pool's checkouts (the delta of
	// dispatch_db_pool_acquire_seconds_count) per in-window request or write that got an HTTP
	// status.
	CheckoutsPerRequest *float64 `json:"checkouts_per_request"`
	// HTTPQueuedMax and HTTPInFlightMax are dispatch_http_queued and dispatch_http_in_flight, by
	// class (read, write).
	HTTPQueuedMax   map[string]float64 `json:"http_queued_max,omitempty"`
	HTTPInFlightMax map[string]float64 `json:"http_in_flight_max,omitempty"`
	// HTTPRefused is the delta of dispatch_http_refused_total, by reason (queue_full,
	// wait_exceeded), both classes summed.
	HTTPRefused           map[string]float64 `json:"http_refused,omitempty"`
	DocWriterQueuedMax    *float64           `json:"doc_writer_queued_max"`
	SettlementsRunningMax *float64           `json:"settlements_running_max"`
	SettlementsWaitingMax *float64           `json:"settlements_waiting_max"`
	// LogDropped is the delta of dispatch_log_dropped_total, every level summed.
	LogDropped *float64 `json:"log_dropped"`
}

type poolMetrics struct {
	WaitingMax *float64 `json:"waiting_max"` // dispatch_db_pool_waiting
	InUseMax   *float64 `json:"in_use_max"`  // dispatch_db_pool_in_use_conns
	// AcquireP99Ms is the upper bound, in ms, of the dispatch_db_pool_acquire_seconds bucket that
	// holds the 99th percentile of the window's acquires (the bucket deltas); null with no acquire,
	// or when that bucket is +Inf: AcquireP99AboveMs is then the last finite bound, in ms.
	AcquireP99Ms      *float64 `json:"acquire_p99_ms"`
	AcquireP99AboveMs *float64 `json:"acquire_p99_above_ms,omitempty"`
	// Checkouts is the delta of dispatch_db_pool_acquire_seconds_count.
	Checkouts *float64 `json:"checkouts"`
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
	// deltaOf sums, by group, last minus first of each kept series; a series the first sample
	// lacks counts from 0 (a pool opened during the window).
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
		v := c / float64(answered)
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

// --- the judge's per-process sampler (Part D of dispatch://INFRA-7159's plan) --------------------
//
// The judge reads the four series envoy_dispatch_* (not the load test's own dispatch_*) from each
// Dispatch process's API port over the measured window. cluster.sh adds a headless Service whose
// addresses are the processes; the sampler resolves it on each scrape and scrapes every address,
// each process identified by its address and its first scrape. A counter that goes down is a new
// process (the registry is fresh). The load stops at the window's end; every process stays up for a
// drain of 60 s and two scrape intervals, and the last scrape is taken after the drain, so each
// frame written in the window is in the live histogram, stamped or at +Inf, and the unstamped
// count is read after the drain too. The judge sums, per bucket, each process's scrape after the
// drain minus its first scrape at the window's start (warm-up and setup out).

// envoyMetricsPrefix is the series prefix the judge's sampler keeps, the server's own
// (internal/metrics), as against the load test's dispatch_* instruments.
const envoyMetricsPrefix = "envoy_dispatch_"

// judgeScrapeInterval is how often the sampler scrapes each process. A gap of more than two
// intervals between a process's scrapes is a lost scrape, which marks the measures it feeds
// unmeasured.
const judgeScrapeInterval = 5 * time.Second

// processScrape is one scrape of one Dispatch process's /metrics: its moment and its
// envoy_dispatch_* series by metricKey, nil Series for a scrape that failed (unanswered, or did
// not parse).
type processScrape struct {
	At     time.Time
	Series map[string]float64
}

// finalMetrics is a process's final metrics log, read from its pod's log once it ended: the four
// series its shutdown wrote (DISPATCH_FINAL_METRICS_LOG=1) and whether the end line said complete.
// A process that ended but whose log carries no complete end line (a kill) has none, which marks
// the measures it feeds unmeasured.
type finalMetrics struct {
	Series   map[string]float64
	Complete bool
}

// dispatchProcess is one Dispatch process over the window as the sampler saw it: its address, the
// scrapes of it in time order (over the window and the drain), its container's start time from the
// Kubernetes API (zero when the process was already up at the window's start), whether it ended
// inside the window (a rollout, a drain, a kill), its final metrics log when it ended whole, and
// the unstamped total it last reported. A process that ended with no complete final log (a kill)
// is not whole, and the measures it feeds are unmeasured.
type dispatchProcess struct {
	Address   string
	StartTime time.Time
	Ended     bool
	Scrapes   []processScrape
	Final     *finalMetrics
	Unstamped int64
}

// windowSeries is the window's summed per-process deltas of every envoy_dispatch_* series, the
// summed unstamped total, and whether a process the measures need is not whole (Unmeasured, with
// Reason): a lost scrape, a process whose start or end is not whole. A series the delta map does
// not hold had no observation in the window.
type windowSeries struct {
	Delta      map[string]float64
	Unstamped  int64
	Unmeasured bool
	Reason     string
}

// processCounter is a process's monotone request counter: the sum of every envoy_dispatch_* _count
// series of a scrape. A scrape whose counter is below the previous scrape's at the same address
// comes from a fresh process (groupByProcess).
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

// groupByProcess splits one address's scrapes, oldest first, into processes: a scrape whose
// monotone counter is below the previous good scrape's starts a new process, since a process's
// registry is fresh. A failed scrape (nil Series) stays with the open process so its gap is seen.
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

// reducedScrapeSeries is a scrape's series cut to what the judge reads from every scrape: the
// outbox-oldest-unsent gauge outboxOldestUnsentMax scans, the room series sampledPeaksOf scans and
// the *_count series groupByProcess sums, the bulky buckets and sums dropped. sampleWindow reads
// the full series only at each process's first and last good scrape, which the scraper keeps whole.
func reducedScrapeSeries(series map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for key, v := range series {
		if name, _ := splitMetricKey(key); strings.HasSuffix(name, "_count") || name == outbox.OldestUnsentMetric || roomPeakSeries[name] {
			out[key] = v
		}
	}
	return out
}

// The room series the report gives at their sampled peak, the server's own names: four gauges of
// one process, sockets by kind, and the room-sync sends, a counter by channel.
const (
	roomsMetric             = "envoy_dispatch_rooms"
	socketsMetric           = "envoy_dispatch_sockets"
	documentEditorsMetric   = "envoy_dispatch_document_editors"
	roomResidentBytesMetric = "envoy_dispatch_room_resident_bytes"
	roomSyncSendsMetric     = "envoy_dispatch_room_sync_sends_total"
)

var roomPeakSeries = map[string]bool{
	roomsMetric: true, socketsMetric: true, documentEditorsMetric: true, roomResidentBytesMetric: true, roomSyncSendsMetric: true,
}

// sampledPeaks are the room series at their sampled peak: the greatest value one process reported
// in one scrape of the window and the drain, judgeScrapeInterval apart, so a peak that rose and
// fell between two scrapes is not seen. A value no scrape held is absent.
type sampledPeaks struct {
	Rooms *float64 `json:"rooms,omitempty"`
	// Sockets is envoy_dispatch_sockets by its kind label.
	Sockets           map[string]float64 `json:"sockets,omitempty"`
	DocumentEditors   *float64           `json:"document_editors,omitempty"`
	RoomResidentBytes *float64           `json:"room_resident_bytes,omitempty"`
	// RoomSyncSendsPerSecond is the highest rate of the room-sync sends, every channel summed,
	// between two good scrapes of one process with none between them.
	RoomSyncSendsPerSecond *float64 `json:"room_sync_sends_per_second,omitempty"`
}

// sampledPeaksOf is the sampled peaks of procs' scrapes, nil where no scrape held a room series.
func sampledPeaksOf(procs []dispatchProcess) *sampledPeaks {
	var peaks sampledPeaks
	seen := false
	peak := func(at **float64, v float64) {
		if *at == nil || v > **at {
			*at = &v
		}
		seen = true
	}
	for _, p := range procs {
		var lastSends float64
		var lastAt time.Time
		hadSends := false
		for _, s := range p.Scrapes {
			if s.Series == nil {
				continue
			}
			var sends float64
			hasSends := false
			for key, v := range s.Series {
				name, labels := splitMetricKey(key)
				switch name {
				case roomsMetric:
					peak(&peaks.Rooms, v)
				case documentEditorsMetric:
					peak(&peaks.DocumentEditors, v)
				case roomResidentBytesMetric:
					peak(&peaks.RoomResidentBytes, v)
				case socketsMetric:
					if peaks.Sockets == nil {
						peaks.Sockets = map[string]float64{}
					}
					if old, ok := peaks.Sockets[labels["kind"]]; !ok || v > old {
						peaks.Sockets[labels["kind"]] = v
					}
					seen = true
				case roomSyncSendsMetric:
					sends += v
					hasSends = true
				}
			}
			if hasSends && hadSends && s.At.After(lastAt) && sends >= lastSends {
				peak(&peaks.RoomSyncSendsPerSecond, (sends-lastSends)/s.At.Sub(lastAt).Seconds())
			}
			lastSends, lastAt, hadSends = sends, s.At, hasSends
		}
	}
	if !seen {
		return nil
	}
	return &peaks
}

// sampledPeakMeasures are the report's ungated measures of peaks, each named a sampled peak.
func sampledPeakMeasures(peaks *sampledPeaks) []measure {
	if peaks == nil {
		return nil
	}
	const gauge = "sampled peak: the greatest value one process reported in one of its scrapes"
	var out []measure
	add := func(id string, v *float64, unit, reason string) {
		if v != nil {
			m := diagnostic(id, *v, unit)
			m.Reason = reason
			out = append(out, m)
		}
	}
	add(measureRoomsPeak, peaks.Rooms, unitCount, gauge)
	for _, kind := range slices.Sorted(maps.Keys(peaks.Sockets)) {
		v := peaks.Sockets[kind]
		add(fmt.Sprintf(measureSocketsPeakFormat, kind), &v, unitCount, gauge)
	}
	add(measureDocumentEditorsPeak, peaks.DocumentEditors, unitCount, gauge)
	add(measureRoomResidentBytesPeak, peaks.RoomResidentBytes, unitBytes, gauge)
	add(measureRoomSyncSendsPeak, peaks.RoomSyncSendsPerSecond, unitSendsPerSecond,
		"sampled peak: the highest rate of one process between two of its scrapes, every channel summed")
	return out
}

// sampleWindow sums, per envoy_dispatch_* series, each process's delta over the window: its last
// value (its final metrics log when it ended, else its last scrape after the drain) minus its
// first value (0 for a process that started inside the window, since its registry began empty,
// else its first scrape at the window's start). A process that is not whole -- a lost scrape, a
// start or end not whole -- marks the whole window unmeasured, which the request measures read.
func sampleWindow(windowStart time.Time, procs []dispatchProcess, interval time.Duration) windowSeries {
	out := windowSeries{Delta: map[string]float64{}}
	for _, p := range procs {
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
		// A gap of more than two intervals between good scrapes is a lost scrape.
		for i := 1; i < len(good); i++ {
			if good[i].At.Sub(good[i-1].At) > 2*interval {
				out.Unmeasured, out.Reason = true, "a scrape of the process at "+p.Address+" was lost for more than two intervals"
			}
		}

		startedInWindow := !p.StartTime.IsZero() && !p.StartTime.Before(windowStart)
		var first map[string]float64
		if startedInWindow {
			first = nil // the registry began empty: count from zero
			if len(good) == 0 || good[0].At.Sub(p.StartTime) > 2*interval {
				out.Unmeasured, out.Reason = true, "the process at "+p.Address+" started in the window but its first scrape was not within two intervals of its start"
			}
		} else if len(good) == 0 {
			out.Unmeasured, out.Reason = true, "a process at "+p.Address+" had no scrape"
			continue
		} else {
			first = good[0].Series
		}

		var last map[string]float64
		if len(good) > 0 {
			last = good[len(good)-1].Series
		}
		switch {
		case p.Final != nil:
			if !p.Final.Complete {
				out.Unmeasured, out.Reason = true, "the process at "+p.Address+" ended with no complete final metrics line"
			}
			// The final log holds the four load-test series alone; every other series, the server's
			// GitHub call counter among them, keeps its last scrape after the drain.
			merged := maps.Clone(last)
			if merged == nil {
				merged = map[string]float64{}
			}
			maps.Copy(merged, p.Final.Series)
			last = merged
		case p.Ended:
			out.Unmeasured, out.Reason = true, "the process at "+p.Address+" ended with no complete final metrics line"
		}

		for key, v := range last {
			out.Delta[key] += v - first[key]
		}
		out.Unstamped += p.Unstamped
	}
	return out
}

// seriesHist aggregates, from the window's delta map, the buckets, count and sum of a histogram
// metric over every label combo keep accepts (the le label dropped). The buckets are the
// cumulative counts the exposition carries, by upper bound (math.Inf(1) for +Inf).
type seriesHist struct {
	Buckets []histBucket
	Count   float64
	Sum     float64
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

// atOrBelow is the cumulative count of observations at or below le: the count of the bucket whose
// upper bound is le, or, when no bucket has that exact bound, the count of the greatest bound at or
// below it (the buckets are cumulative). The judge's percentile verdict reads it at the limit's
// bucket, which is one of metrics.LimitBuckets.
func (h seriesHist) atOrBelow(le float64) float64 {
	count := 0.0
	for _, b := range h.Buckets {
		if b.le <= le {
			count = b.count
		}
	}
	return count
}

// interpolatedPercentile is the p-th percentile of a cumulative histogram, interpolated inside the
// bucket it falls in (Prometheus's histogram_quantile): the value is shown, labelled interpolated,
// while the verdict is the count at or below the limit's bucket. Zero observations give 0, false.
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

// scrapeEnvoyMetrics keeps the judge's four envoy_dispatch_* series (a process the scrape did not
// reach holds none).
func scrapeEnvoyMetrics(base string) (map[string]float64, error) {
	return scrapeMetricsPrefix(base, envoyMetricsPrefix)
}

// The final metrics log a process writes at its shutdown (cmd/dispatch's writeFinalMetrics under
// DISPATCH_FINAL_METRICS_LOG=1), as slog's text records: one finalMetricsLine per exposition line,
// then the finalMetricsEnd line with its count of lines and complete. The unstamped total is the
// events.UnstampedMessage line. These are the strings the server writes; the
// sampler follows each pod's log (kubectl logs -f) and reads them after the pod goes.
const (
	finalMetricsLinePrefix = "dispatch: final metrics "
	finalMetricsEndMessage = "dispatch: final metrics end"
)

// readFinalMetricsLog reads a process's final metrics log from r: its four series from the
// exposition lines each finalMetricsLinePrefix line carries, whether the end line was read with
// its count of lines matching and complete=true (a process whose end is whole), and the last
// unstamped total. A log with no end line (a kill) gives complete=false. It parses slog's text
// key=value records (parseLineFields), the exposition line unquoted from msg, not a bare prefix.
func readFinalMetricsLog(r io.Reader) (*finalMetrics, int64, error) {
	series := map[string]float64{}
	var unstamped int64
	read, endLines, endSeen, endComplete := 0, 0, false, false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		text := strings.TrimSpace(sc.Text())
		// The pod's whole log streams through here; only the final metrics and the unstamped lines
		// are parsed, the access lines passed over.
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
	// The end is whole when the end line was read with its count of lines and complete=true.
	complete := endSeen && endComplete && endLines == read
	return &finalMetrics{Series: series, Complete: complete}, unstamped, nil
}
