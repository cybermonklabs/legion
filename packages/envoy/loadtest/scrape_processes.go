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
	meta := fs.String("meta", "", "the run's meta.json, whose window_start and window_end loadgen run writes before its window opens: the newest scrape of each address completed at or before each of them is kept whole, the counts the judge's window starts from and the counts at its end (required)")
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
		return errors.New("-meta is required: the run's meta.json, whose window_start and window_end decide which scrapes are kept whole")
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
	scraper := newProcessScraper(resolve, time.Now, metaWindow(*meta))
	runProcessScraper(ctx, scraper, *interval)
	podRecords, err := readPodsFile(*pods)
	if err != nil {
		return err
	}
	return scraper.writeRecords(*out, podRecords)
}

type processScraper struct {
	resolve func() ([]string, error)
	now     func() time.Time
	window  func() (reportWindow, bool)
	logger  *log.Logger
	seen    map[string]bool
	order   []string
	scrapes map[string][]processScrape
	track   map[string]*addrTrack
}

type addrTrack struct {
	hasGood     bool
	lastCounter float64
	lastGoodIdx int
	whole       []int
	boundary    map[int]bool
	declared    []string
}

// wholeUntilTheWindowIsKnown is how many of an address's newest scrapes stay whole while no window
// is known. The run writes its window only once the warm-up has ended, so the scrape that the
// window counts from can be older than the newest one by then.
const wholeUntilTheWindowIsKnown = 3

func newProcessScraper(resolve func() ([]string, error), now func() time.Time, window func() (reportWindow, bool)) *processScraper {
	return &processScraper{
		resolve: resolve,
		now:     now,
		window:  window,
		logger:  newLogger("scrape-processes"),
		seen:    map[string]bool{},
		scrapes: map[string][]processScrape{},
		track:   map[string]*addrTrack{},
	}
}

func metaWindow(path string) func() (reportWindow, bool) {
	var known reportWindow
	return func() (reportWindow, bool) {
		if !known.From.IsZero() {
			return known, true
		}
		meta, found, err := readStepFile[metaFile](path, "meta", "a run meta", true)
		if err != nil || !found || meta.WindowStart.IsZero() {
			return reportWindow{}, false
		}
		known = reportWindow{From: meta.WindowStart, To: meta.WindowEnd}
		return known, true
	}
}

func metaWindowStart(path string) func() (time.Time, bool) {
	window := metaWindow(path)
	return func() (time.Time, bool) {
		w, known := window()
		return w.From, known
	}
}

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
			if page, err := scrapeEnvoyMetrics("http://" + addr); err == nil {
				scrape.Series, scrape.Declared = page.series, page.declared
			} else {
				s.logger.Printf("scrape of %s failed: %v", addr, err)
			}
			scrape.CompletedAt = s.now().UTC()
			results[i] = scrape
		}()
	}
	wg.Wait()
	for i, addr := range addrs {
		s.record(addr, results[i])
	}
}

func (s *processScraper) record(addr string, scrape processScrape) {
	idx := len(s.scrapes[addr])
	s.scrapes[addr] = append(s.scrapes[addr], scrape)
	if scrape.Series == nil {
		return
	}
	t := s.track[addr]
	if t == nil {
		t = &addrTrack{boundary: map[int]bool{}}
		s.track[addr] = t
	}
	if slices.Equal(scrape.Declared, t.declared) {
		s.scrapes[addr][idx].Declared = nil
	} else {
		t.declared = scrape.Declared
	}
	c := processCounter(scrape.Series)
	if t.hasGood && c < t.lastCounter {
		t.boundary[t.lastGoodIdx], t.boundary[idx] = true, true
	}
	t.hasGood, t.lastCounter, t.lastGoodIdx = true, c, idx
	t.whole = append(t.whole, idx)
	keep := t.whole[max(0, len(t.whole)-wholeUntilTheWindowIsKnown):]
	if window, known := s.window(); known {
		keep = []int{idx}
		for _, edge := range []time.Time{window.From, window.To} {
			for _, i := range slices.Backward(t.whole) {
				if s.scrapes[addr][i].endedBy(edge) {
					keep = append(keep, i)
					break
				}
			}
		}
	}
	var whole []int
	for _, i := range t.whole {
		if t.boundary[i] || slices.Contains(keep, i) {
			whole = append(whole, i)
			continue
		}
		s.scrapes[addr][i].Series = reducedScrapeSeries(s.scrapes[addr][i].Series)
	}
	t.whole = whole
}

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
