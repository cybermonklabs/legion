package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/pprof/profile"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const clkTck = 100.0

type sample struct {
	At                time.Time             `json:"at"`
	CPUTicks          map[string]float64    `json:"cpu_ticks"`
	RSSKiB            map[string]float64    `json:"rss_kib"`
	SysBusy           float64               `json:"sys_busy_ticks"`
	SysTotal          float64               `json:"sys_total_ticks"`
	PGConns           map[string]int        `json:"pg_conns"`
	PGTotal           int                   `json:"pg_total"`
	Goroutines        int                   `json:"goroutines"`
	PoolWait          int                   `json:"pool_acquire_goroutines"`
	GoroutinesSkipped bool                  `json:"goroutines_skipped,omitempty"`
	HeapLiveBytes     float64               `json:"heap_live_bytes"`
	HeapLiveObjects   float64               `json:"heap_live_objects"`
	MemStatsHeapInuse float64               `json:"heap_inuse,omitzero"`
	HeapAt            time.Time             `json:"heap_at,omitzero"`
	HeapInWindow      bool                  `json:"heap_in_window,omitempty"`
	Metrics           map[string]float64    `json:"metrics,omitempty"`
	MetricsProcess    string                `json:"metrics_process,omitempty"`
	Pods              map[string]podSample  `json:"pods,omitempty"`
	HeapPods          map[string]heapSample `json:"heap_pods,omitempty"`
	NATS              map[string]float64    `json:"nats"`
	InWindow          bool                  `json:"in_window"`
	FailedReads       []string              `json:"failed_reads,omitempty"`
}

type podSample struct {
	Goroutines int `json:"goroutines"`
	PoolWait   int `json:"pool_acquire_goroutines"`
}

type heapSample struct {
	LiveBytes   float64 `json:"live_bytes"`
	LiveObjects float64 `json:"live_objects"`
}

const (
	readPostgres   = "postgres"
	readGoroutines = "goroutines"
	readHeap       = "heap"
	readMetrics    = "metrics"
	readNATS       = "nats"
)

const sampleInterval = 5 * time.Second

type sampler struct {
	pids        map[string]int
	stackPath   string
	pprof       string
	pods        *dispatchPods
	metrics     string
	natsMon     string
	pgURL       string
	stitch      map[string]*cpuStitch
	kick        chan struct{}
	heapSamples bool
	goroutines  struct {
		every time.Duration
		next  time.Time
	}
	pulls      *pullSpy
	mu         sync.Mutex
	samples    []sample
	exits      map[string]stackExit
	restarting string
}

type stackExit struct {
	Name          string    `json:"name"`
	PID           int       `json:"pid"`
	FirstSeenGone time.Time `json:"first_seen_gone"`
}

func newSampler(ep endpoints) *sampler {
	s := &sampler{pids: maps.Clone(ep.pids), pprof: ep.pprof, metrics: ep.metrics, natsMon: ep.natsMon, pgURL: ep.pg,
		stitch: map[string]*cpuStitch{}, kick: make(chan struct{}, 1), exits: map[string]stackExit{}}
	if len(ep.pids) > 0 {
		s.stackPath = ep.stack
	}
	return s
}

type cpuStitch struct {
	mu      sync.Mutex
	retired float64
	pid     int
	last    float64
	left    map[int]bool
	seen    bool
}

func (c *cpuStitch) observe(pid int, ticks float64) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.left[pid] {
		return c.retired + c.last
	}
	if c.seen && pid != c.pid {
		if c.left == nil {
			c.left = map[int]bool{}
		}
		c.left[c.pid] = true
		c.retired += c.last
		c.last = 0
	}
	c.pid, c.last, c.seen = pid, max(c.last, ticks), true
	return c.retired + c.last
}

func (c *cpuStitch) total() (float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.retired + c.last, c.seen
}

func (s *sampler) stitchOf(name string) *cpuStitch {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.stitch[name]
	if c == nil {
		c = &cpuStitch{}
		s.stitch[name] = c
	}
	return c
}

func (s *sampler) refreshPIDs() {
	if s.stackPath == "" {
		return
	}
	st, err := loadStack(s.stackPath)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, pid := range st.PIDs.byName() {
		if pid > 0 {
			s.pids[name] = pid
		}
	}
}

func (s *sampler) currentPIDs() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.pids)
}

func (s *sampler) setRestarting(name string) {
	s.mu.Lock()
	s.restarting = name
	s.mu.Unlock()
}

func (s *sampler) sampleNow() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *sampler) followExit(name string, pid int) {
	c := s.stitchOf(name)
	for {
		st, ok := readProcStat(pid)
		if !ok || st.state == "Z" || st.state == "X" {
			return
		}
		c.observe(pid, st.utime+st.stime)
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *sampler) checkAlive(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, pid := range s.pids {
		if name == s.restarting {
			continue
		}
		if _, seen := s.exits[name]; !seen && !procAlive(pid) {
			s.exits[name] = stackExit{Name: name, PID: pid, FirstSeenGone: now}
		}
	}
}

func (s *sampler) stackExits() []stackExit {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Collect(maps.Values(s.exits))
	slices.SortFunc(out, func(a, b stackExit) int {
		if c := a.FirstSeenGone.Compare(b.FirstSeenGone); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

type procStatFields struct {
	state                        string
	ppid                         int
	utime, stime, cutime, cstime float64
}

func readProcStat(pid int) (procStatFields, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procStatFields{}, false
	}
	s := string(b)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || end+2 > len(s) {
		return procStatFields{}, false
	}
	f := strings.Fields(s[end+2:])
	if len(f) < 15 {
		return procStatFields{}, false
	}
	var p procStatFields
	p.state = f[0]
	p.ppid, _ = strconv.Atoi(f[1])
	p.utime, _ = strconv.ParseFloat(f[11], 64)
	p.stime, _ = strconv.ParseFloat(f[12], 64)
	p.cutime, _ = strconv.ParseFloat(f[13], 64)
	p.cstime, _ = strconv.ParseFloat(f[14], 64)
	return p, true
}

func procRSS(pid int) float64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			if fields := strings.Fields(v); len(fields) > 0 {
				n, _ := strconv.ParseFloat(fields[0], 64)
				return n
			}
		}
	}
	return 0
}

func procAlive(pid int) bool {
	st, ok := readProcStat(pid)
	return ok && st.state != "Z" && st.state != "X"
}

func childrenOf(pid int) []int {
	ents, _ := os.ReadDir("/proc")
	ents = slices.CompactFunc(ents, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	var out []int
	for _, e := range ents {
		child, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if st, ok := readProcStat(child); ok && st.ppid == pid {
			out = append(out, child)
		}
	}
	return out
}

func postgresUsage(postmaster int) (ticks, rssKiB float64, ok bool) {
	st, ok := readProcStat(postmaster)
	if !ok {
		return 0, 0, false
	}
	ticks = st.utime + st.stime + st.cutime + st.cstime
	rssKiB = procRSS(postmaster)
	for _, child := range childrenOf(postmaster) {
		if c, ok := readProcStat(child); ok {
			ticks += c.utime + c.stime
			rssKiB += procRSS(child)
		}
	}
	return ticks, rssKiB, true
}

func sysCPU() (busy, total float64) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 2 {
		return 0, 0
	}
	for i, v := range f[1:] {
		n, _ := strconv.ParseFloat(v, 64)
		total += n
		if i != 3 && i != 4 {
			busy += n
		}
	}
	return busy, total
}

func boxBusy(ctx context.Context, window time.Duration) (float64, bool) {
	busy0, total0 := sysCPU()
	if !sleepUntil(ctx, time.Now().Add(window)) {
		return 0, false
	}
	busy1, total1 := sysCPU()
	if total1 <= total0 {
		return 0, false
	}
	return (busy1 - busy0) / (total1 - total0), true
}

func (s *sampler) loop(ctx context.Context, window knownWindow, lg *log.Logger) {
	var pg *pgx.Conn
	pgErrs := readErrors{name: "sampler: postgres", lg: lg}
	pprofErrs := readErrors{name: "sampler: pprof", lg: lg}
	metricsErrs := readErrors{name: "sampler: metrics", lg: lg}
	natsErrs := readErrors{name: "sampler: nats", lg: lg}
	heaps, heapsDone := make(chan heapRead, 1), make(chan struct{})
	clk := clock.Real()
	if s.heapSamples {
		go func() {
			defer close(heapsDone)
			s.readHeaps(ctx, heaps)
		}()
	} else {
		close(heapsDone)
	}
	defer func() {
		if pg != nil {
			pg.Close(context.Background())
		}
		pgErrs.done()
		pprofErrs.done()
		metricsErrs.done()
		natsErrs.done()
		<-heapsDone
	}()
	inWindow := func(at time.Time) bool {
		_, winEnd, ok := window(at)
		return ok && !at.After(winEnd.Add(sampleInterval))
	}
	ticks := clock.NewTicker(clk, sampleInterval, true)
	defer func() { ticks.Stop() }()
	self := os.Getpid()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
		case <-s.kick:
			ticks.Stop()
			ticks = clock.NewTicker(clk, sampleInterval, true)
			continue
		}
		s.refreshPIDs()
		sm := sample{At: clk.Now(), CPUTicks: map[string]float64{}, RSSKiB: map[string]float64{}, PGConns: map[string]int{}, NATS: map[string]float64{}}
		sm.InWindow = inWindow(sm.At)
		failed := func(read string, errs *readErrors, err error) {
			if ctx.Err() != nil {
				return
			}
			sm.FailedReads = append(sm.FailedReads, read)
			errs.add(err)
		}
		s.checkAlive(sm.At)
		for name, pid := range s.currentPIDs() {
			c := s.stitchOf(name)
			if name == "postgres" {
				if tk, rss, ok := postgresUsage(pid); ok {
					c.observe(pid, tk)
					sm.RSSKiB[name] = rss
				}
			} else if st, ok := readProcStat(pid); ok && st.state != "Z" && st.state != "X" {
				c.observe(pid, st.utime+st.stime)
				sm.RSSKiB[name] = procRSS(pid)
			}
			if tk, ok := c.total(); ok {
				sm.CPUTicks[name] = tk
			}
		}
		if st, ok := readProcStat(self); ok {
			sm.CPUTicks["loadgen"] = st.utime + st.stime
			sm.RSSKiB["loadgen"] = procRSS(self)
		}
		sm.SysBusy, sm.SysTotal = sysCPU()
		var err error
		if pg == nil {
			pg, err = pgx.Connect(ctx, s.pgURL)
		}
		if err == nil {
			var conns map[string]int
			if conns, sm.PGTotal, err = pgActivity(ctx, pg); err == nil {
				sm.PGConns = conns
			} else {
				pg.Close(context.Background())
				pg = nil
			}
		}
		if err != nil {
			failed(readPostgres, &pgErrs, err)
		}
		if err := s.readGoroutines(ctx, &sm); err != nil {
			failed(readGoroutines, &pprofErrs, err)
		}
		select {
		case h := <-heaps:
			sm.HeapAt, sm.HeapInWindow = h.at, inWindow(h.at)
			if h.err != nil {
				failed(readHeap, &pprofErrs, h.err)
			} else {
				sm.HeapLiveBytes, sm.HeapLiveObjects, sm.HeapPods = h.LiveBytes, h.LiveObjects, h.pods
			}
		default:
		}
		if s.metrics == "" {
			sm.FailedReads = append(sm.FailedReads, readMetrics)
		} else if page, err := scrapeMetricsPage(s.metrics, metricsPrefixes...); err != nil {
			failed(readMetrics, &metricsErrs, err)
		} else {
			sm.Metrics, sm.MetricsProcess = page.series, page.process
		}
		if v, err := natsVarz(s.natsMon); err != nil {
			failed(readNATS, &natsErrs, err)
		} else {
			sm.NATS = v
		}
		maps.Copy(sm.NATS, natsJsz(s.natsMon))
		if s.pulls != nil {
			sm.NATS["pull_requests"] = float64(s.pulls.total.Load())
			sm.NATS["session_pull_requests"] = float64(s.pulls.sessions.Load())
		}
		s.mu.Lock()
		if ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		s.samples = append(s.samples, sm)
		s.mu.Unlock()
		ticks.Next()
	}
}

const (
	heapReadEvery   = 15 * time.Second
	heapReadTimeout = 2 * time.Minute
)

type heapRead struct {
	at time.Time
	heapSample
	pods map[string]heapSample
	err  error
}

func (s *sampler) readHeaps(ctx context.Context, out chan<- heapRead) {
	clk := clock.Real()
	for next := clk.Now(); sleepUntil(ctx, next); {
		h := s.readHeap(ctx)
		h.at = clk.Now()
		select {
		case out <- h:
		case <-ctx.Done():
			return
		}
		next = next.Add(heapReadEvery)
		if behind := clk.Now().Sub(next); behind > 0 {
			next = next.Add(behind.Truncate(heapReadEvery) + heapReadEvery)
		}
	}
}

func (s *sampler) readGoroutines(ctx context.Context, sm *sample) error {
	if g := &s.goroutines; g.every > sampleInterval {
		if sm.At.Before(g.next) {
			sm.GoroutinesSkipped = true
			return nil
		}
		g.next = sm.At.Add(g.every - sampleInterval/2)
	}
	pods, err := s.pods.find(ctx)
	if err != nil {
		return err
	}
	if len(pods) < 2 {
		sm.Goroutines, sm.PoolWait, err = goroutineCounts(s.pprof)
		return err
	}
	read, total := map[string]podSample{}, podSample{}
	for _, p := range pods {
		var r podSample
		if r.Goroutines, r.PoolWait, err = goroutineCounts(p.pprof); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		read[p.name] = r
		total.Goroutines += r.Goroutines
		total.PoolWait += r.PoolWait
	}
	sm.Goroutines, sm.PoolWait, sm.Pods = total.Goroutines, total.PoolWait, read
	return nil
}

func (s *sampler) readHeap(ctx context.Context) (h heapRead) {
	pods, err := s.pods.find(ctx)
	if err != nil {
		return heapRead{err: err}
	}
	if len(pods) < 2 {
		h.LiveBytes, h.LiveObjects, h.err = heapLive(ctx, s.pprof)
		return h
	}
	h.pods = map[string]heapSample{}
	for _, p := range pods {
		var r heapSample
		if r.LiveBytes, r.LiveObjects, err = heapLive(ctx, p.pprof); err != nil {
			return heapRead{err: fmt.Errorf("%s: %w", p.name, err)}
		}
		h.pods[p.name] = r
		h.LiveBytes += r.LiveBytes
		h.LiveObjects += r.LiveObjects
	}
	return h
}

type dispatchPod struct {
	name, pprof string
}

type dispatchPods struct {
	service, pprof string
	lookup         func(context.Context, string) ([]string, error)
}

func newDispatchPods(ep endpoints) *dispatchPods {
	if ep.dispatchPods == "" {
		return nil
	}
	return &dispatchPods{service: ep.dispatchPods, pprof: ep.pprof, lookup: net.DefaultResolver.LookupHost}
}

func (d *dispatchPods) find(ctx context.Context) ([]dispatchPod, error) {
	if d == nil {
		return nil, nil
	}
	service, err := url.Parse(d.service)
	if err != nil {
		return nil, fmt.Errorf("-dispatch-pods: %w", err)
	}
	pprof, err := url.Parse(d.pprof)
	if err != nil {
		return nil, fmt.Errorf("-pprof: %w", err)
	}
	addresses, err := d.lookup(ctx, service.Hostname())
	if err != nil {
		return nil, fmt.Errorf("resolve the Dispatch pods: %w", err)
	}
	slices.Sort(addresses)
	var pods []dispatchPod
	for _, address := range slices.Compact(addresses) {
		at := func(base url.URL) string {
			base.Host = net.JoinHostPort(address, base.Port())
			return base.String()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, at(*service)+"/livez", nil)
		if err != nil {
			return nil, err
		}
		resp, err := shortClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("name the Dispatch pod at %s: %w", address, err)
		}
		resp.Body.Close()
		pods = append(pods, dispatchPod{name: cmp.Or(resp.Header.Get(docs.ProcessHeader), address), pprof: at(*pprof)})
	}
	return pods, nil
}

func pgActivity(ctx context.Context, conn *pgx.Conn) (map[string]int, int, error) {
	rows, err := conn.Query(ctx, `select coalesce(state,'') || '|' || coalesce(wait_event_type,''), count(*)::int from pg_stat_activity where datname='dispatch' group by 1`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	conns, total := map[string]int{}, 0
	for rows.Next() {
		var k string
		var v int
		if err := rows.Scan(&k, &v); err != nil {
			return nil, 0, err
		}
		conns[k] = v
		total += v
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return conns, total, nil
}

func (s *sampler) all() []sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sample(nil), s.samples...)
}

var shortClient = &http.Client{Timeout: 10 * time.Second}

func getOK(ctx context.Context, client *http.Client, url string) (io.ReadCloser, error) {
	resp, err := getResponse(ctx, client, url)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func getResponse(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s answered %d %s", redactURL(url), resp.StatusCode, trunc(b))
	}
	return resp, nil
}

func goroutineCounts(pprof string) (total, poolWait int, err error) {
	url := pprof + "/debug/pprof/goroutine?debug=1"
	body, err := getOK(context.Background(), shortClient, url)
	if err != nil {
		return 0, 0, err
	}
	defer body.Close()
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	block := 0
	inPool, haveTotal := false, false
	flush := func() {
		if inPool {
			poolWait += block
		}
		block, inPool = 0, false
	}
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "goroutine profile: total "); ok {
			total, err = strconv.Atoi(v)
			haveTotal = err == nil
			continue
		}
		if line == "" {
			flush()
			continue
		}
		if !strings.HasPrefix(line, "#") {
			flush()
			if f := strings.Fields(line); len(f) > 0 {
				block, _ = strconv.Atoi(f[0])
			}
			continue
		}
		if strings.Contains(line, "puddle/v2.(*Pool[...]).Acquire") || strings.Contains(line, "puddle/v2.(*Pool).Acquire") {
			inPool = true
		}
	}
	flush()
	if err := sc.Err(); err != nil {
		return 0, 0, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	if !haveTotal {
		return 0, 0, fmt.Errorf("GET %s: no goroutine profile total", redactURL(url))
	}
	return total, poolWait, nil
}

func heapLive(ctx context.Context, pprof string) (bytes, objects float64, err error) {
	url := pprof + "/debug/pprof/heap"
	body, err := getOK(ctx, &http.Client{Timeout: heapReadTimeout}, url)
	if err != nil {
		return 0, 0, err
	}
	defer body.Close()
	p, err := profile.Parse(body)
	if err != nil {
		return 0, 0, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	bi, err := valueIndex(p, "inuse_space")
	if err != nil {
		return 0, 0, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	oi, err := valueIndex(p, "inuse_objects")
	if err != nil {
		return 0, 0, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	var b, o int64
	for _, s := range p.Sample {
		b += s.Value[bi]
		o += s.Value[oi]
	}
	return float64(b), float64(o), nil
}

func natsVarz(mon string) (map[string]float64, error) {
	url := mon + "/varz"
	body, err := getOK(context.Background(), shortClient, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var v struct {
		CPU         float64 `json:"cpu"`
		Mem         float64 `json:"mem"`
		Connections float64 `json:"connections"`
		InMsgs      float64 `json:"in_msgs"`
		OutMsgs     float64 `json:"out_msgs"`
		SlowCons    float64 `json:"slow_consumers"`
		Subs        float64 `json:"subscriptions"`
	}
	if err := json.NewDecoder(body).Decode(&v); err != nil {
		return nil, fmt.Errorf("GET %s: %w", redactURL(url), err)
	}
	return map[string]float64{"cpu_pct": v.CPU, "mem": v.Mem, "connections": v.Connections, "in_msgs": v.InMsgs, "out_msgs": v.OutMsgs, "slow_consumers": v.SlowCons, "subscriptions": v.Subs}, nil
}

func natsJsz(mon string) map[string]float64 {
	resp, err := shortClient.Get(mon + "/jsz")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var v struct {
		Streams   float64 `json:"streams"`
		Consumers float64 `json:"consumers"`
		Messages  float64 `json:"messages"`
		API       struct {
			Total  float64 `json:"total"`
			Errors float64 `json:"errors"`
		} `json:"api"`
	}
	b, _ := io.ReadAll(resp.Body)
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	return map[string]float64{"js_streams": v.Streams, "js_consumers": v.Consumers, "js_messages": v.Messages, "js_api_total": v.API.Total, "js_api_errors": v.API.Errors}
}

func xidRate(ctx context.Context, url string, from, to time.Time, until func(context.Context, time.Time) bool, lg *log.Logger) (*float64, error) {
	r, err := readXIDRate(ctx, url, from, to, until)
	if err != nil {
		err = fmt.Errorf("xid probe: %w", err)
		lg.Print(err)
		return nil, err
	}
	return &r, nil
}

func readXIDRate(ctx context.Context, url string, from, to time.Time, until func(context.Context, time.Time) bool) (float64, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.Background())
	read := func(at time.Time) (xid int64, readAt time.Time, err error) {
		if !until(ctx, at) {
			return 0, time.Time{}, fmt.Errorf("the step ended before the read at %s: %w", at.UTC().Format(time.RFC3339), context.Cause(ctx))
		}
		if err := conn.QueryRow(ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text::bigint`).Scan(&xid); err != nil {
			return 0, time.Time{}, err
		}
		return xid, time.Now(), nil
	}
	x0, t0, err := read(from)
	if err != nil {
		return 0, err
	}
	x1, t1, err := read(to)
	if err != nil {
		return 0, err
	}
	if !t1.After(t0) {
		return 0, fmt.Errorf("the read at the window end (%s) is not after the read at its start (%s)", t1.UTC().Format(time.RFC3339Nano), t0.UTC().Format(time.RFC3339Nano))
	}
	return float64(x1-x0) / t1.Sub(t0).Seconds(), nil
}

type stat struct {
	N     int     `json:"n"`
	P50   float64 `json:"p50"`
	P90   float64 `json:"p90"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
	noP95 bool
}

// UnmarshalJSON reads a stat as summary.json holds it, marking one with no p95 (noP95).
func (s *stat) UnmarshalJSON(b []byte) error {
	type plain stat
	var v struct {
		plain
		P95 *float64 `json:"p95"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = stat(v.plain)
	if v.P95 == nil {
		s.P95, s.noP95 = 0, true
	} else {
		s.P95 = *v.P95
	}
	return nil
}

// MarshalJSON writes a stat with no p95 (noP95) without one, so a summary.json written again (the
// cgroup merge rewrites its replay block) does not turn it into a measured 0.
func (s stat) MarshalJSON() ([]byte, error) {
	type plain stat
	if !s.noP95 {
		return json.Marshal(plain(s))
	}
	return json.Marshal(struct {
		plain
		P95 *float64 `json:"p95,omitempty"`
	}{plain: plain(s)})
}

func (s stat) measuredP95() float64 {
	if s.noP95 {
		return math.NaN()
	}
	return s.P95
}

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(p/100*float64(len(sorted)-1))]
}

func mkStat(xs []float64) stat {
	if len(xs) == 0 {
		return stat{}
	}
	ys := append([]float64(nil), xs...)
	sort.Float64s(ys)
	return stat{N: len(ys), P50: pct(ys, 50), P90: pct(ys, 90), P95: pct(ys, 95), P99: pct(ys, 99), Max: ys[len(ys)-1]}
}

type resourcesSummary struct {
	WindowS                 float64                 `json:"window_s"`
	CPUCoresMean            map[string]float64      `json:"cpu_cores_mean"`
	CPUCoresPeak5s          map[string]float64      `json:"cpu_cores_peak_5s"`
	RSSMiBMax               map[string]float64      `json:"rss_mib_max"`
	SysBusyFrac             float64                 `json:"sys_busy_frac"`
	Pods                    map[string]podResources `json:"pods,omitempty"`
	Goroutines              stat                    `json:"goroutines"`
	PoolAcquireGoroutines   stat                    `json:"pool_acquire_goroutines"`
	PGConnsTotal            stat                    `json:"pg_conns_total"`
	PGConnsByState          map[string]stat         `json:"pg_conns_by_state"`
	HeapLiveMiB             stat                    `json:"heap_live_mib"`
	MemStatsHeapInuseMiB    *stat                   `json:"heap_inuse_mib,omitempty"`
	NATSOutMsgsPerS         *float64                `json:"nats_out_msgs_per_s"`
	NATSInMsgsPerS          *float64                `json:"nats_in_msgs_per_s"`
	NATSSlowConsumers       *float64                `json:"nats_slow_consumers"`
	JSConsumersMax          *float64                `json:"js_consumers_max"`
	JSConsumersLast         *float64                `json:"js_consumers_last"`
	JSAPIPerS               *float64                `json:"js_api_per_s"`
	PullRequestsPerS        *float64                `json:"pull_requests_per_s"`
	SessionPullRequestsPerS *float64                `json:"session_pull_requests_per_s"`
	Trends                  map[string]trend        `json:"trends"`
	DispatchCPUSPerOp       *float64                `json:"dispatch_cpu_s_per_op"`
	XIDsPerS                *float64                `json:"xids_per_s"`
	XIDReadError            string                  `json:"xid_read_error,omitempty"`
	CPUThrottledPeriods     *int64                  `json:"cpu_throttled_periods"`
	CPUThrottledMs          *float64                `json:"cpu_throttled_ms"`
	PGReadErrors            int                     `json:"pg_read_errors"`
	PprofReadErrors         int                     `json:"pprof_read_errors"`
	NATSReadErrors          int                     `json:"nats_read_errors"`
}

type podResources struct {
	Goroutines            stat `json:"goroutines"`
	PoolAcquireGoroutines stat `json:"pool_acquire_goroutines"`
	HeapLiveMiB           stat `json:"heap_live_mib"`
}

func summarizePodResources(ss []sample) map[string]podResources {
	goroutines, poolWait, heap := map[string][]float64{}, map[string][]float64{}, map[string][]float64{}
	for _, s := range ss {
		if s.InWindow {
			for name, p := range s.Pods {
				goroutines[name] = append(goroutines[name], float64(p.Goroutines))
				poolWait[name] = append(poolWait[name], float64(p.PoolWait))
			}
		}
		if s.HeapInWindow {
			for name, p := range s.HeapPods {
				heap[name] = append(heap[name], p.LiveBytes/1048576)
			}
		}
	}
	names := map[string]bool{}
	for _, m := range []map[string][]float64{goroutines, heap} {
		for name := range m {
			names[name] = true
		}
	}
	if len(names) == 0 {
		return nil
	}
	out := map[string]podResources{}
	for name := range names {
		out[name] = podResources{Goroutines: mkStat(goroutines[name]), PoolAcquireGoroutines: mkStat(poolWait[name]), HeapLiveMiB: mkStat(heap[name])}
	}
	return out
}

func (r *resourcesSummary) failedReads() int { return r.PGReadErrors + r.PprofReadErrors }

func summarizeResources(ss []sample, ops int, durationS float64) *resourcesSummary {
	var win []sample
	for _, s := range ss {
		if s.InWindow {
			win = append(win, s)
		}
	}
	if len(win) < 2 {
		return nil
	}
	a, b := win[0], win[len(win)-1]
	dt := b.At.Sub(a.At).Seconds()
	if dt <= 0 {
		return nil
	}
	res := &resourcesSummary{WindowS: dt, CPUCoresMean: map[string]float64{}, CPUCoresPeak5s: map[string]float64{}, RSSMiBMax: map[string]float64{}, PGConnsByState: map[string]stat{}}
	for name := range b.CPUTicks {
		if _, ok := a.CPUTicks[name]; !ok {
			continue
		}
		res.CPUCoresMean[name] = (b.CPUTicks[name] - a.CPUTicks[name]) / clkTck / dt
		for i := 1; i < len(win); i++ {
			d := win[i].At.Sub(win[i-1].At).Seconds()
			if d > 0 {
				res.CPUCoresPeak5s[name] = max(res.CPUCoresPeak5s[name], (win[i].CPUTicks[name]-win[i-1].CPUTicks[name])/clkTck/d)
			}
		}
	}
	var gor, pw, pgTot, heap []float64
	var natsOK []sample
	pgState := map[string][]float64{}
	most, mostHeap := 0, 0
	for _, s := range ss {
		if s.InWindow {
			most = max(most, len(s.Pods))
		}
		if s.HeapInWindow {
			mostHeap = max(mostHeap, len(s.HeapPods))
		}
	}
	for _, s := range ss {
		if !s.HeapInWindow {
			continue
		}
		if slices.Contains(s.FailedReads, readHeap) || len(s.HeapPods) < mostHeap {
			res.PprofReadErrors++
		} else if s.HeapLiveBytes > 0 {
			heap = append(heap, s.HeapLiveBytes/1048576)
		}
	}
	for _, s := range win {
		for k, v := range s.RSSKiB {
			res.RSSMiBMax[k] = max(res.RSSMiBMax[k], v/1024)
		}
		switch {
		case s.GoroutinesSkipped:
		case slices.Contains(s.FailedReads, readGoroutines) || len(s.Pods) < most:
			res.PprofReadErrors++
		default:
			gor = append(gor, float64(s.Goroutines))
			pw = append(pw, float64(s.PoolWait))
		}
		if slices.Contains(s.FailedReads, readNATS) {
			res.NATSReadErrors++
		} else {
			natsOK = append(natsOK, s)
		}
		if slices.Contains(s.FailedReads, readPostgres) {
			res.PGReadErrors++
			continue
		}
		pgTot = append(pgTot, float64(s.PGTotal))
		for k, v := range s.PGConns {
			pgState[k] = append(pgState[k], float64(v))
		}
	}
	for k, v := range pgState {
		res.PGConnsByState[k] = mkStat(v)
	}
	res.Goroutines, res.PoolAcquireGoroutines, res.PGConnsTotal, res.HeapLiveMiB = mkStat(gor), mkStat(pw), mkStat(pgTot), mkStat(heap)
	res.Pods = summarizePodResources(ss)
	if total := b.SysTotal - a.SysTotal; total > 0 {
		res.SysBusyFrac = (b.SysBusy - a.SysBusy) / total
	}
	if len(natsOK) > 0 {
		last := natsOK[len(natsOK)-1]
		slow := last.NATS["slow_consumers"]
		res.NATSSlowConsumers = &slow
		if d := last.At.Sub(natsOK[0].At).Seconds(); len(natsOK) >= 2 && d > 0 {
			out := (last.NATS["out_msgs"] - natsOK[0].NATS["out_msgs"]) / d
			in := (last.NATS["in_msgs"] - natsOK[0].NATS["in_msgs"]) / d
			res.NATSOutMsgsPerS, res.NATSInMsgsPerS = &out, &in
		}
	}
	rate := func(key string) *float64 {
		x, okA := a.NATS[key]
		y, okB := b.NATS[key]
		if !okA || !okB {
			return nil
		}
		v := (y - x) / dt
		return &v
	}
	res.JSAPIPerS, res.PullRequestsPerS, res.SessionPullRequestsPerS = rate("js_api_total"), rate("pull_requests"), rate("session_pull_requests")
	for _, s := range win {
		if c, ok := s.NATS["js_consumers"]; ok {
			if res.JSConsumersMax == nil || c > *res.JSConsumersMax {
				res.JSConsumersMax = &c
			}
		}
	}
	if c, ok := b.NATS["js_consumers"]; ok {
		res.JSConsumersLast = &c
	}
	res.Trends = trends(win)
	if dc, ok := res.CPUCoresMean["dispatch"]; ok && ops > 0 && durationS > 0 {
		v := dc / (float64(ops) / durationS)
		res.DispatchCPUSPerOp = &v
	}
	return res
}

type trend struct {
	CoresFirstThird    float64 `json:"cores_first_third"`
	CoresLastThird     float64 `json:"cores_last_third"`
	RSSMiBFirstThird   float64 `json:"rss_mib_first_third"`
	RSSMiBLastThird    float64 `json:"rss_mib_last_third"`
	RSSSlopeMiBPerMin  float64 `json:"rss_slope_mib_per_min"`
	SamplesInEachThird int     `json:"samples_in_each_third"`
}

func trends(win []sample) map[string]trend {
	out := map[string]trend{}
	k := len(win) / 3
	if k < 2 {
		return out
	}
	first, last := win[:k], win[len(win)-k:]
	cores := func(part []sample, name string) (float64, bool) {
		a, b := part[0], part[len(part)-1]
		ta, okA := a.CPUTicks[name]
		tb, okB := b.CPUTicks[name]
		dt := b.At.Sub(a.At).Seconds()
		if !okA || !okB || dt <= 0 {
			return 0, false
		}
		return (tb - ta) / clkTck / dt, true
	}
	meanRSS := func(part []sample, name string) float64 {
		var sum float64
		for _, s := range part {
			sum += s.RSSKiB[name] / 1024
		}
		return sum / float64(len(part))
	}
	for name := range win[len(win)-1].CPUTicks {
		c1, ok1 := cores(first, name)
		c2, ok2 := cores(last, name)
		if !ok1 || !ok2 {
			continue
		}
		var n, sx, sy, sxx, sxy float64
		for _, s := range win {
			if _, ok := s.RSSKiB[name]; !ok {
				continue
			}
			x, y := s.At.Sub(win[0].At).Minutes(), s.RSSKiB[name]/1024
			n, sx, sy, sxx, sxy = n+1, sx+x, sy+y, sxx+x*x, sxy+x*y
		}
		var slope float64
		if d := n*sxx - sx*sx; d > 0 {
			slope = (n*sxy - sx*sy) / d
		}
		out[name] = trend{CoresFirstThird: c1, CoresLastThird: c2, RSSMiBFirstThird: meanRSS(first, name), RSSMiBLastThird: meanRSS(last, name),
			RSSSlopeMiBPerMin: slope, SamplesInEachThird: k}
	}
	return out
}

func logSamplerStart(lg *log.Logger, ep endpoints) {
	if ep.metrics == "" {
		lg.Printf("sampler: no -metrics endpoint (-allow-foreign): every metrics sample is skipped, so the Pools and admission columns stay empty")
	} else {
		lg.Printf("sampler: metrics %s/metrics", redactURL(ep.metrics))
	}
	names := make([]string, 0, len(ep.pids))
	for name, pid := range ep.pids {
		names = append(names, fmt.Sprintf("%s=%d", name, pid))
	}
	sort.Strings(names)
	if len(names) == 0 {
		lg.Printf("sampler: no stack pids (-allow-foreign): /proc CPU and RSS columns stay empty except loadgen's")
		return
	}
	lg.Printf("sampler: pids %s", strings.Join(names, " "))
}
