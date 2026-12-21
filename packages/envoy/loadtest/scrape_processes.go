package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"
)

// loadgen scrape-processes samples each Dispatch process's /metrics over the measured window and
// writes the step's envoy-processes.jsonl, the per-process scrapes loadgen judge-input assembles.
// It runs in the run's Job's runner: cluster.sh adds the headless Service dispatch-pods, whose A
// records are the ready Dispatch pods, and this command resolves it each interval and scrapes every
// address with metrics.go's own scrape (a scrape that fails is a scrape with a null series, as
// processScrape says). On SIGTERM it reads -pods, cluster.sh's record of each Dispatch pod it saw,
// and writes one judgeProcessRecord for each pod at each address it scraped, an address pods held in
// turn split among them, and one for each pod of -pods it never scraped, in judge-input.go's
// layout; an address with no -pods record keeps an empty pod, a zero start and an empty final log.

// podEntry is one line of the -pods file: cluster.sh's record of one Dispatch pod it saw, which
// fills a process's edges the scrapes do not hold (its pod, its container start time, whether it
// ended in the window, the name of its final metrics log file, and its last unstamped total). Its
// address is the pod's when cluster.sh began to follow its log, so a pod gone by the end keeps it.
type podEntry struct {
	Pod       string    `json:"pod,omitempty"`
	Address   string    `json:"address"`
	StartTime time.Time `json:"start_time,omitempty"`
	Ended     bool      `json:"ended,omitempty"`
	FinalLog  string    `json:"final_log,omitempty"`
	Unstamped int64     `json:"unstamped,omitempty"`
}

func runScrapeProcesses(args []string) error {
	fs := newCommandFlagSet("scrape-processes", "", "")
	targets := fs.String("targets", "", "the headless Service host:port of the Dispatch pods, dispatch-pods.<ns>.svc:<metrics port> (required)")
	interval := fs.Duration("interval", judgeScrapeInterval, "how often each address is scraped")
	pods := fs.String("pods", "", "cluster.sh's JSON record of each Dispatch pod it saw (an array of {pod, address, start_time, ended, final_log, unstamped}, the address the pod's when its log was first followed)")
	meta := fs.String("meta", "", "the run's meta.json, whose window_start loadgen run writes before its window opens: the newest scrape of each address at or before it is kept whole, the count the judge's window starts from (required)")
	out := fs.String("out", "", "where envoy-processes.jsonl is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen scrape-processes -targets <host:port> -interval <d> -meta <step>/meta.json -pods <file> -out <step>/envoy-processes.jsonl")
		_, _ = fmt.Fprintln(fs.Output(), "Resolves the headless Service of the Dispatch pods each interval and scrapes every address's")
		_, _ = fmt.Fprintln(fs.Output(), "/metrics; on SIGTERM reads -pods and writes one process record per address, with its pod, and one for")
		_, _ = fmt.Fprintln(fs.Output(), "each pod of -pods never scraped, the sampler input loadgen judge-input assembles.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *targets == "":
		return errors.New("-targets is required: the headless Service host:port of the Dispatch pods")
	case *out == "":
		return errors.New("-out is required: where envoy-processes.jsonl is written")
	case *meta == "":
		return errors.New("-meta is required: the run's meta.json, whose window_start decides which scrape the window counts from")
	case *interval <= 0:
		return fmt.Errorf("-interval must be above 0, not %s", *interval)
	}
	host, port, err := net.SplitHostPort(*targets)
	if err != nil {
		return fmt.Errorf("-targets must be host:port: %w", err)
	}
	resolve := func() ([]string, error) {
		ips, err := net.DefaultResolver.LookupHost(context.Background(), host)
		if err != nil {
			return nil, err
		}
		addrs := make([]string, 0, len(ips))
		for _, ip := range ips {
			addrs = append(addrs, net.JoinHostPort(ip, port))
		}
		slices.Sort(addrs)
		return addrs, nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	scraper := newProcessScraper(resolve, time.Now, metaWindowStart(*meta))
	runProcessScraper(ctx, scraper, *interval)
	podRecords, err := readPodsFile(*pods)
	if err != nil {
		return err
	}
	return scraper.writeRecords(*out, podRecords)
}

// processScraper collects each address's scrapes over the window. seen and order keep each address
// once, in the order it was first resolved, so a pod that appears mid-run gets its own record. To
// bound its memory, it keeps the full series only at each process's newest good scrape at or before
// the window's start, its newest good scrape and each counter-reset boundary (what sampleWindow and
// the split read whole); every other scrape's series is cut to reducedScrapeSeries, which keeps its
// time, the outbox gauge and the counter the split needs. windowStart is the window's start once the
// run has named it; until then every scrape is at or before it.
type processScraper struct {
	resolve     func() ([]string, error)
	now         func() time.Time
	windowStart func() (time.Time, bool)
	logger      *log.Logger
	seen        map[string]bool
	order       []string
	scrapes     map[string][]processScrape
	track       map[string]*addrTrack
}

// addrTrack is one address's running state as the scraper decides which scrapes to keep whole: its
// last good counter and scrape index, its newest good scrape at or before the window's start
// (baseline, -1 before one) and each counter-reset boundary.
type addrTrack struct {
	hasGood     bool
	lastCounter float64
	lastGoodIdx int
	baseline    int
	boundary    map[int]bool
}

func newProcessScraper(resolve func() ([]string, error), now func() time.Time, windowStart func() (time.Time, bool)) *processScraper {
	return &processScraper{
		resolve:     resolve,
		now:         now,
		windowStart: windowStart,
		logger:      newLogger("scrape-processes"),
		seen:        map[string]bool{},
		scrapes:     map[string][]processScrape{},
		track:       map[string]*addrTrack{},
	}
}

// metaWindowStart reads the window's start from the run's meta.json at path once the run has
// written it, and keeps it once read.
func metaWindowStart(path string) func() (time.Time, bool) {
	var known time.Time
	return func() (time.Time, bool) {
		if !known.IsZero() {
			return known, true
		}
		meta, found, err := readStepFile[metaFile](path, "meta", "a run meta", true)
		if err != nil || !found || meta.WindowStart.IsZero() {
			return time.Time{}, false
		}
		known = meta.WindowStart
		return known, true
	}
}

// round resolves the targets and scrapes each address once, every address of the round at once so a
// slow address does not shift a later address's time; a scrape that fails is kept with a null
// series, as metrics.go's processScrape says, so the window sees its gap. A round that cannot
// resolve the Service adds no scrape. The scrapes are recorded in address order, so the records and
// their order do not depend on which address answered first.
func (s *processScraper) round() {
	addrs, err := s.resolve()
	if err != nil {
		s.logger.Printf("could not resolve the Dispatch pods: %v", err)
		return
	}
	for _, addr := range addrs {
		if !s.seen[addr] {
			s.seen[addr] = true
			s.order = append(s.order, addr)
		}
	}
	results := make([]processScrape, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			scrape := processScrape{At: s.now().UTC()}
			if series, err := scrapeEnvoyMetrics("http://" + addr); err == nil {
				scrape.Series = series
			} else {
				s.logger.Printf("scrape of %s failed: %v", addr, err)
			}
			results[i] = scrape
		}()
	}
	wg.Wait()
	for i, addr := range addrs {
		s.record(addr, results[i])
	}
}

// record appends a scrape for addr and bounds the address's memory: it keeps whole the newest good
// scrape at or before the window's start, each counter-reset boundary and the newest good scrape
// until a newer one arrives, and cuts every other good scrape to reducedScrapeSeries. A failed
// scrape (nil series) keeps only its time, so the window still sees its gap.
func (s *processScraper) record(addr string, scrape processScrape) {
	idx := len(s.scrapes[addr])
	s.scrapes[addr] = append(s.scrapes[addr], scrape)
	if scrape.Series == nil {
		return
	}
	t := s.track[addr]
	if t == nil {
		t = &addrTrack{lastGoodIdx: -1, baseline: -1, boundary: map[int]bool{}}
		s.track[addr] = t
	}
	c := processCounter(scrape.Series)
	if t.hasGood && c < t.lastCounter {
		// a counter reset: the previous good scrape ends one process and this one begins the
		// next, and the split reads both whole.
		t.boundary[t.lastGoodIdx], t.boundary[idx] = true, true
	}
	if ws, known := s.windowStart(); !known || !scrape.At.After(ws) {
		t.baseline = idx
	}
	if prev := t.lastGoodIdx; t.hasGood && prev != t.baseline && !t.boundary[prev] {
		// the previous good scrape is interior now that a newer one arrived: keep only what
		// every scrape needs.
		s.scrapes[addr][prev].Series = reducedScrapeSeries(s.scrapes[addr][prev].Series)
	}
	t.hasGood, t.lastCounter, t.lastGoodIdx = true, c, idx
}

// runProcessScraper scrapes once at once and then every interval until ctx ends (SIGTERM).
func runProcessScraper(ctx context.Context, s *processScraper, interval time.Duration) {
	s.round()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.round()
		}
	}
}

// writeRecords writes, for each scraped address in first-seen order, one judgeProcessRecord for
// each -pods record of that address, with its pod, container start, end, final metrics log and
// unstamped total, and one record with an empty pod, a zero start and an empty final log for an
// address no record names; then one record with no scrape for each -pods record whose address the
// scraper never reached, a pod that started and ended between two scrapes, whose final log the
// judge still reads. An address pods held in turn (a pod gone and its address given to a later one)
// has its scrapes split among them by their starts (scrapesByPod), so each pod's record holds its
// own scrapes and keeps its own final log.
func (s *processScraper) writeRecords(out string, pods []podEntry) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	byAddress := map[string][]podEntry{}
	for _, p := range pods {
		byAddress[p.Address] = append(byAddress[p.Address], p)
	}
	recs := make([]judgeProcessRecord, 0, len(s.order))
	for _, addr := range s.order {
		held := byAddress[addr]
		if len(held) == 0 {
			recs = append(recs, judgeProcessRecord{Address: addr, Scrapes: s.scrapes[addr]})
			continue
		}
		slices.SortStableFunc(held, func(a, b podEntry) int { return a.StartTime.Compare(b.StartTime) })
		for i, scrapes := range scrapesByPod(held, s.scrapes[addr]) {
			pod := held[i]
			recs = append(recs, judgeProcessRecord{Address: addr, Pod: pod.Pod, StartTime: pod.StartTime, Ended: pod.Ended,
				Unstamped: pod.Unstamped, FinalLog: pod.FinalLog, Scrapes: scrapes})
		}
	}
	for _, pod := range pods {
		if !s.seen[pod.Address] {
			recs = append(recs, judgeProcessRecord{Address: pod.Address, Pod: pod.Pod, StartTime: pod.StartTime, Ended: pod.Ended,
				Unstamped: pod.Unstamped, FinalLog: pod.FinalLog, Scrapes: []processScrape{}})
		}
	}
	enc := json.NewEncoder(f)
	for _, rec := range recs {
		if err := enc.Encode(rec); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	s.logger.Printf("wrote %s: %d processes", out, len(recs))
	return nil
}

// scrapesByPod splits one address's scrapes, oldest first, among the pods that held it, in the
// order of their starts: each scrape goes to the latest pod started at or before it (a zero start
// is a pod up before the window, so before every scrape), a scrape before every start to the first.
// A pod none of whose scrapes is its own has none.
func scrapesByPod(held []podEntry, scrapes []processScrape) [][]processScrape {
	out := make([][]processScrape, len(held))
	for i := range out {
		out[i] = []processScrape{}
	}
	for _, sc := range scrapes {
		owner := 0
		for i, pod := range held {
			if !pod.StartTime.After(sc.At) {
				owner = i
			}
		}
		out[owner] = append(out[owner], sc)
	}
	return out
}

// readPodsFile reads the -pods file's records; an empty path is no records, which leaves every
// process's edges at their zero.
func readPodsFile(path string) ([]podEntry, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the -pods record: %w", err)
	}
	var entries []podEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("%s is not a pods record: %w", path, err)
	}
	return entries, nil
}
