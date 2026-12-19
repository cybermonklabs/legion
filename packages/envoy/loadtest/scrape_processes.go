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
// and writes one judgeProcessRecord per scraped address, in judge-input.go's layout; an address
// with no -pods record keeps a zero start and empty final log.

// podEntry is one line of the -pods file: cluster.sh's record of one Dispatch pod it saw, which
// fills a process's edges the scrapes do not hold (its container start time, whether it ended in
// the window, the name of its final metrics log file, and its last unstamped total).
type podEntry struct {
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
	pods := fs.String("pods", "", "cluster.sh's JSON record of each Dispatch pod it saw (an array of {address, start_time, ended, final_log, unstamped})")
	out := fs.String("out", "", "where envoy-processes.jsonl is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen scrape-processes -targets <host:port> -interval <d> -pods <file> -out <step>/envoy-processes.jsonl")
		_, _ = fmt.Fprintln(fs.Output(), "Resolves the headless Service of the Dispatch pods each interval and scrapes every address's")
		_, _ = fmt.Fprintln(fs.Output(), "/metrics; on SIGTERM reads -pods and writes one process record per address, the sampler input")
		_, _ = fmt.Fprintln(fs.Output(), "loadgen judge-input assembles.")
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
	scraper := newProcessScraper(resolve, time.Now)
	runProcessScraper(ctx, scraper, *interval)
	podRecords, err := readPodsFile(*pods)
	if err != nil {
		return err
	}
	return scraper.writeRecords(*out, podRecords)
}

// processScraper collects each address's scrapes over the window. seen and order keep each address
// once, in the order it was first resolved, so a pod that appears mid-run gets its own record. To
// bound its memory, it keeps the full series only at each process's first and newest good scrape
// and at a counter-reset boundary (what sampleWindow and the split read whole); every other
// scrape's series is cut to reducedScrapeSeries, which keeps its time, the outbox gauge and the
// counter the split needs.
type processScraper struct {
	resolve func() ([]string, error)
	now     func() time.Time
	logger  *log.Logger
	seen    map[string]bool
	order   []string
	scrapes map[string][]processScrape
	track   map[string]*addrTrack
}

// addrTrack is one address's running state as the scraper decides which scrapes to keep whole: its
// last good counter and scrape index, and the indices it must keep whole (its first good scrape and
// each counter-reset boundary).
type addrTrack struct {
	hasGood     bool
	lastCounter float64
	lastGoodIdx int
	keepFull    map[int]bool
}

func newProcessScraper(resolve func() ([]string, error), now func() time.Time) *processScraper {
	return &processScraper{
		resolve: resolve,
		now:     now,
		logger:  newLogger("scrape-processes"),
		seen:    map[string]bool{},
		scrapes: map[string][]processScrape{},
		track:   map[string]*addrTrack{},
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

// record appends a scrape for addr and bounds the address's memory: it keeps the first good scrape
// and each counter-reset boundary whole, keeps the newest good scrape whole until a newer one
// arrives, and cuts every interior good scrape to reducedScrapeSeries. A failed scrape (nil series)
// keeps only its time, so the window still sees its gap.
func (s *processScraper) record(addr string, scrape processScrape) {
	idx := len(s.scrapes[addr])
	s.scrapes[addr] = append(s.scrapes[addr], scrape)
	if scrape.Series == nil {
		return
	}
	t := s.track[addr]
	if t == nil {
		t = &addrTrack{lastGoodIdx: -1, keepFull: map[int]bool{}}
		s.track[addr] = t
	}
	c := processCounter(scrape.Series)
	switch {
	case !t.hasGood:
		t.keepFull[idx] = true // the first good scrape, read whole
	case c < t.lastCounter:
		// a counter reset: the previous good scrape ends one process and this one begins the
		// next, and the split reads both whole.
		t.keepFull[t.lastGoodIdx] = true
		t.keepFull[idx] = true
	case !t.keepFull[t.lastGoodIdx]:
		// the previous good scrape is interior now that a newer one arrived: keep only what
		// every scrape needs.
		s.scrapes[addr][t.lastGoodIdx].Series = reducedScrapeSeries(s.scrapes[addr][t.lastGoodIdx].Series)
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

// writeRecords writes one judgeProcessRecord per scraped address, in first-seen order, merging each
// address's -pods record (its container start, end, final metrics log and unstamped total); an
// address with no record keeps a zero start and empty final log.
func (s *processScraper) writeRecords(out string, pods map[string]podEntry) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, addr := range s.order {
		pod := pods[addr]
		rec := judgeProcessRecord{
			Address:   addr,
			StartTime: pod.StartTime,
			Ended:     pod.Ended,
			Unstamped: pod.Unstamped,
			FinalLog:  pod.FinalLog,
			Scrapes:   s.scrapes[addr],
		}
		if err := enc.Encode(rec); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	s.logger.Printf("wrote %s: %d processes", out, len(s.order))
	return nil
}

// readPodsFile reads the -pods file into a record per address; an empty path is no records, which
// leaves every process's edges at their zero.
func readPodsFile(path string) (map[string]podEntry, error) {
	if path == "" {
		return map[string]podEntry{}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the -pods record: %w", err)
	}
	var entries []podEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("%s is not a pods record: %w", path, err)
	}
	m := make(map[string]podEntry, len(entries))
	for _, e := range entries {
		m[e.Address] = e
	}
	return m, nil
}
