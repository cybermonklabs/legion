package envoyload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var SteppedSchedulePoints = []int{1, 2, 4, 6, 8, 10}

// prepareDebugHeapBytes is the narrow harness-control seam. Production reads
// preserve every byte; the two committed controls change only this helper.
func prepareDebugHeapBytes(raw []byte) []byte {
	return raw
}

type StepServer struct {
	Name      string
	URL       string
	CgroupDir string
	Accounts  []string
}

type TimedRead struct {
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	Object      *ObjectRef `json:"object"`
	Error       *string    `json:"error"`
	// FinishedAt also bounds failed reads, whose schema completed_at is null.
	FinishedAt time.Time `json:"-"`
	Path       string    `json:"-"`
}

// finish ends the read at at: with err, its error and no object; without, its completion at at.
func (r *TimedRead) finish(at time.Time, err error) {
	r.FinishedAt = at
	if err != nil {
		text := err.Error()
		r.Error, r.Object = &text, nil
		return
	}
	r.CompletedAt = &at
}

type AdvisorySubscriberRead struct {
	Account       string    `json:"account"`
	Subscriptions *int      `json:"subscriptions"`
	Read          TimedRead `json:"read"`
}

type StepServerReads struct {
	Server              string                   `json:"server"`
	HeapProfile         TimedRead                `json:"heap_profile"`
	HeapDebug1          TimedRead                `json:"heap_debug1"`
	Varz                TimedRead                `json:"varz"`
	JSZPages            []TimedRead              `json:"jsz_pages"`
	Raftz               TimedRead                `json:"raftz"`
	MemoryCurrent       TimedRead                `json:"memory_current"`
	MemoryStat          TimedRead                `json:"memory_stat"`
	MemoryCurrentBytes  *uint64                  `json:"memory_current_bytes"`
	MemoryStatValues    map[string]uint64        `json:"memory_stat_values"`
	MemStats            *MemStats                `json:"memstats"`
	MemStatsSumHolds    *bool                    `json:"memstats_sum_holds"`
	AdvisorySubscribers []AdvisorySubscriberRead `json:"advisory_subscribers,omitempty"`
	Cgroup              CgroupSnapshot           `json:"-"`
	VarzSnapshot        VarzSnapshot             `json:"-"`
	Pages               []JszPage                `json:"-"`
	RaftzSnapshot       RaftzSnapshot            `json:"-"`
}

type StepCollectionWindow struct {
	EarliestStart    time.Time  `json:"earliest_start"`
	LatestCompletion *time.Time `json:"latest_completion"`
	SpanS            *float64   `json:"span_s"`
	Within5S         bool       `json:"within_5s"`
}

type StepRecord struct {
	Phase                    string               `json:"phase"`
	Index                    int                  `json:"index"`
	LoadFactor               float64              `json:"load_factor"`
	StartedAt                time.Time            `json:"started_at"`
	EndedAt                  time.Time            `json:"ended_at"`
	Collection               StepCollectionWindow `json:"collection"`
	Servers                  []StepServerReads    `json:"servers"`
	PublishAck               LatencySummary       `json:"publish_ack"`
	Fetch                    LatencySummary       `json:"fetch"`
	IncludingAuditAdvisories bool                 `json:"including_audit_advisories"`
	Failures                 []FailureRecord      `json:"failures"`
}

// StepCollector reads servers concurrently, and preserves every required page's
// interval. Read, BeforeRead and Now are injectable so delayed starts and replies
// exercise the same window calculation without sleeping in unit tests.
// Read receives monitor routes or the relative cgroup file name.
type StepCollector struct {
	Servers                 []StepServer
	Client                  *http.Client
	Now                     func() time.Time
	Read                    func(context.Context, StepServer, string) ([]byte, error)
	BeforeRead              func(context.Context, StepServer, string) error
	StoreRead               func(context.Context, string, string, []byte) (ObjectRef, error)
	CheckNoAuditSubscribers bool
	// CollectJszPages already requires the empty terminal account page. This
	// optional extra terminal read also participates in the collection window.
	RequireEmptyTerminalPage bool
	JSZPageLimit             int
	PublishAckSamples        []time.Duration
	FetchSamples             []time.Duration
	IncludingAuditAdvisories bool
}

func (c *StepCollector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
func (c *StepCollector) fetch(ctx context.Context, server StepServer, path string) ([]byte, error) {
	if c.Read != nil {
		return c.Read(ctx, server, path)
	}
	if path == "memory.current" || path == "memory.stat" {
		if server.CgroupDir == "" {
			return nil, errors.New("server has no container cgroup directory")
		}
		return os.ReadFile(filepath.Join(server.CgroupDir, path))
	}
	return monitorGet(ctx, c.Client, server.URL, path)
}

// monitorGet reads path from the monitor at base with client, or with a client of a 5-second
// timeout where client is nil. An answer other than 2xx is an error.
func monitorGet(ctx context.Context, client *http.Client, base, path string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s answered HTTP %d", path, response.StatusCode)
	}
	return io.ReadAll(response.Body)
}

func (c *StepCollector) read(ctx context.Context, server StepServer, path string, parse func([]byte) error) TimedRead {
	// BeforeRead is outside the interval: delayed scheduling must move started_at,
	// not merely lengthen the response interval.
	var err error
	if c.BeforeRead != nil {
		err = c.BeforeRead(ctx, server, path)
	}
	r := TimedRead{StartedAt: c.now(), Path: path}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		var raw []byte
		raw, err = c.fetch(ctx, server, path)
		if err == nil && len(bytes.TrimSpace(raw)) == 0 {
			err = errors.New("required read is empty")
		}
		if err == nil && c.StoreRead != nil {
			var object ObjectRef
			object, err = c.StoreRead(ctx, server.Name, path, raw)
			if err == nil {
				r.Object = &object
			}
		}
		if err == nil {
			err = parse(raw)
		}
	}
	r.finish(c.now(), err)
	return r
}

func (c *StepCollector) collectServer(ctx context.Context, server StepServer) StepServerReads {
	r := StepServerReads{Server: server.Name, JSZPages: []TimedRead{}}
	r.HeapProfile = c.read(ctx, server, "/debug/pprof/heap", func(raw []byte) error { _, err := ParseHeapProfile(raw); return err })
	r.HeapDebug1 = c.read(ctx, server, "/debug/pprof/heap?debug=1", func(raw []byte) error {
		stats, err := ParseHeapDebug1MemStats(prepareDebugHeapBytes(raw))
		if err != nil {
			return err
		}
		r.MemStats = &stats
		err = stats.VerifySysSum()
		holds := err == nil
		r.MemStatsSumHolds = &holds
		return err
	})
	r.Varz = c.read(ctx, server, "/varz", func(raw []byte) (err error) { r.VarzSnapshot, err = ParseVarz(raw); return err })
	limit := c.JSZPageLimit
	if limit <= 0 {
		limit = jszPageLimit
	}
	var terminalOffset int
	pages, err := CollectJszPages(ctx, func(ctx context.Context, offset int) ([]byte, error) {
		terminalOffset = offset
		path := jszPagePath(limit, offset)
		var data []byte
		read := c.read(ctx, server, path, func(raw []byte) error { data = raw; _, err := ParseJszPage(raw); return err })
		r.JSZPages = append(r.JSZPages, read)
		if read.Error != nil {
			return nil, errors.New(*read.Error)
		}
		return data, nil
	})
	r.Pages = pages
	if err != nil {
		text := err.Error()
		if len(r.JSZPages) == 0 {
			r.JSZPages = append(r.JSZPages, TimedRead{StartedAt: c.now(), FinishedAt: c.now(), Error: &text})
		} else {
			last := &r.JSZPages[len(r.JSZPages)-1]
			last.Error, last.CompletedAt, last.Object = &text, nil, nil
		}
	}
	if err == nil && c.RequireEmptyTerminalPage {
		path := jszPagePath(limit, terminalOffset) + "&terminal=true"
		r.JSZPages = append(r.JSZPages, c.read(ctx, server, path, func(raw []byte) error {
			page, err := ParseJszPage(raw)
			if err != nil {
				return err
			}
			if !page.IsTerminalPage() {
				return errors.New("required terminal jsz page is not empty")
			}
			return nil
		}))
	}
	r.Raftz = c.read(ctx, server, "/raftz", func(raw []byte) (err error) { r.RaftzSnapshot, err = ParseRaftz(raw); return err })
	r.MemoryCurrent = c.read(ctx, server, "memory.current", func(raw []byte) error {
		value, err := ParseMemoryCurrent(raw)
		if err == nil {
			r.MemoryCurrentBytes = &value
			r.Cgroup.MemoryCurrent = value
		}
		return err
	})
	r.MemoryStat = c.read(ctx, server, "memory.stat", func(raw []byte) (err error) {
		r.MemoryStatValues, err = ParseMemoryStat(raw)
		r.Cgroup.MemoryStat = r.MemoryStatValues
		return err
	})
	if c.CheckNoAuditSubscribers {
		accounts := slices.Clone(server.Accounts)
		for _, page := range pages {
			for _, account := range page.AccountDetails {
				name := account.Name
				if name == "" {
					name = account.ID
				}
				if name != "" && !slices.Contains(accounts, name) {
					accounts = append(accounts, name)
				}
			}
		}
		if len(accounts) == 0 {
			text := "no accounts available for audit subscriber check"
			r.AdvisorySubscribers = append(r.AdvisorySubscribers, AdvisorySubscriberRead{Read: TimedRead{StartedAt: c.now(), FinishedAt: c.now(), Error: &text}})
		}
		for _, account := range accounts {
			entry := AdvisorySubscriberRead{Account: account}
			path := "/subsz?subs=1&test=" + url.QueryEscape("$JS.EVENT.ADVISORY.API") + "&acc=" + url.QueryEscape(account)
			entry.Read = c.read(ctx, server, path, func(raw []byte) error {
				subs, err := ParseSubsz(raw)
				if err != nil {
					return err
				}
				count := max(subs.Total, len(subs.Subscriptions))
				entry.Subscriptions = &count
				if count != 0 {
					return fmt.Errorf("account %s has %d audit subscribers", account, count)
				}
				return nil
			})
			r.AdvisorySubscribers = append(r.AdvisorySubscribers, entry)
		}
	}
	return r
}

// jszPageLimit is the accounts of one /jsz page where the step collector names no limit, and of
// each page the consumer sampler reads in a kill window.
const jszPageLimit = 1024

// jszPagePath is the step's /jsz read of the page at the account offset: accounts, streams,
// consumers and their configurations, limit accounts to a page.
func jszPagePath(limit, offset int) string {
	return "/jsz?accounts=true&streams=true&consumers=true&config=true&limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
}

func allStepReads(server StepServerReads) []TimedRead {
	reads := []TimedRead{server.HeapProfile, server.HeapDebug1, server.Varz, server.Raftz, server.MemoryCurrent, server.MemoryStat}
	reads = append(reads, server.JSZPages...)
	for _, subscriber := range server.AdvisorySubscribers {
		reads = append(reads, subscriber.Read)
	}
	return reads
}

// Collect returns a record even when a required read failed, and fails closed on
// every missing interval, parser failure or collection span above five seconds.
func (c *StepCollector) Collect(ctx context.Context, phase string, index int, loadFactor float64) (StepRecord, error) {
	r := StepRecord{Phase: phase, Index: index, LoadFactor: loadFactor, StartedAt: c.now(), Failures: []FailureRecord{}, Servers: make([]StepServerReads, len(c.Servers)), IncludingAuditAdvisories: c.IncludingAuditAdvisories}
	r.PublishAck, r.Fetch = durationSummary(c.PublishAckSamples), durationSummary(c.FetchSamples)
	var workers sync.WaitGroup
	for i, server := range c.Servers {
		workers.Add(1)
		go func() { defer workers.Done(); r.Servers[i] = c.collectServer(ctx, server) }()
	}
	workers.Wait()
	r.EndedAt = c.now()
	var earliest, latest time.Time
	fail := func(detail string) { r.Failures = append(r.Failures, FailureRecord{Kind: "step_read", Detail: detail}) }
	if len(c.Servers) == 0 {
		fail("no servers to collect")
	}
	for _, server := range r.Servers {
		if len(server.JSZPages) == 0 {
			fail(server.Server + ": missing jsz account pages")
		}
		for _, read := range allStepReads(server) {
			if read.StartedAt.IsZero() || read.FinishedAt.IsZero() || read.CompletedAt == nil || read.Error != nil {
				detail := "missing required read"
				if read.Error != nil {
					detail = *read.Error
				}
				fail(server.Server + " " + read.Path + ": " + detail)
			}
			if !read.StartedAt.IsZero() && (earliest.IsZero() || read.StartedAt.Before(earliest)) {
				earliest = read.StartedAt
			}
			if read.FinishedAt.After(latest) {
				latest = read.FinishedAt
			}
			if read.FinishedAt.Before(read.StartedAt) {
				fail(server.Server + ": read completed before it started")
			}
		}
	}
	if !earliest.IsZero() && !latest.IsZero() {
		span := latest.Sub(earliest).Seconds()
		r.Collection.EarliestStart, r.Collection.LatestCompletion, r.Collection.SpanS = earliest, &latest, &span
		if span > 5 {
			fail(fmt.Sprintf("required read span is %.6fs, above 5s", span))
		}
	}
	r.Collection.Within5S = len(r.Failures) == 0 && r.Collection.SpanS != nil && *r.Collection.SpanS <= 5
	if len(r.Failures) > 0 {
		errs := make([]error, len(r.Failures))
		for i, failure := range r.Failures {
			errs[i] = errors.New(failure.Detail)
		}
		return r, errors.Join(errs...)
	}
	return r, nil
}

func durationSummary(samples []time.Duration) LatencySummary {
	ms := make([]float64, len(samples))
	for i, sample := range samples {
		ms[i] = float64(sample) / float64(time.Millisecond)
	}
	return latencySummary(ms)
}

// ConsumerReadRecord is emitted every ten seconds, including a failed read. DurationMS covers
// the whole sample, not just its last request.
type ConsumerReadRecord struct {
	At         time.Time             `json:"at"`
	Values     any                   `json:"values"`
	Error      string                `json:"error,omitempty"`
	StartedAt  time.Time             `json:"started_at,omitzero"`
	DurationMS *float64              `json:"duration_ms,omitempty"`
	Requests   []ConsumerReadRequest `json:"requests,omitempty"`
}

// ConsumerReadRequest is one request of a consumer sample, including its unanswered sends.
// AnsweredAt is null when no send answered within the sample's bound; otherwise it is the first
// answer's, the one the sample uses (send used). SendRecords holds each send in the order they
// began; object names where each answer is stored.
type ConsumerReadRequest struct {
	Name        string             `json:"name"`
	StartedAt   time.Time          `json:"started_at"`
	Sends       int                `json:"sends"`
	AnsweredAt  *time.Time         `json:"answered_at"`
	SendRecords []ConsumerReadSend `json:"send_records"`
	object      string
	used        int
}

// ConsumerReadSend is one send of a consumer sample's request: when it began, when its answer
// came, null where none came before the sample ended, and that answer as the server sent it,
// stored after the timed sample (Raw), with Error where that storage failed.
type ConsumerReadSend struct {
	StartedAt  time.Time  `json:"started_at"`
	AnsweredAt *time.Time `json:"answered_at"`
	Raw        *ObjectRef `json:"raw"`
	Error      string     `json:"error,omitempty"`
	reply      []byte
}

func CollectConsumerReads(ctx context.Context, now func() time.Time, sleep func(context.Context, time.Duration) error, read func(context.Context) (any, error), emit func(ConsumerReadRecord) error) error {
	if now == nil || sleep == nil || read == nil || emit == nil {
		return errors.New("consumer reads need a clock, reader and writer")
	}
	next := now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		values, err := read(ctx)
		r := ConsumerReadRecord{At: now(), Values: values}
		if err != nil {
			r.Error = err.Error()
		}
		if err := emit(r); err != nil {
			return err
		}
		next = next.Add(10 * time.Second)
		if err := sleep(ctx, max(0, next.Sub(now()))); err != nil {
			return err
		}
	}
}

// KVWriteRate rejects counter resets instead of reporting a negative rate.
func KVWriteRate(before, after uint64, elapsed time.Duration) (float64, error) {
	if elapsed <= 0 || after < before {
		return 0, errors.New("KV rate needs increasing counters and a positive interval")
	}
	return float64(after-before) / elapsed.Seconds(), nil
}
func StreamBytesPerDeliveredMessage(bytes uint64, delivered int) *float64 {
	if delivered <= 0 {
		return nil
	}
	value := float64(bytes) / float64(delivered)
	return &value
}

// ProcessResourceSummary distinguishes unread values (null) from measured zero.
type ProcessResourceSummary struct {
	PeakMemoryBytes *uint64  `json:"peak_memory_bytes"`
	EndMemoryBytes  *uint64  `json:"end_memory_bytes"`
	PeakCPUCores    *float64 `json:"peak_cpu_cores"`
	EndCPUCores     *float64 `json:"end_cpu_cores"`
	CPUSeconds      *float64 `json:"cpu_seconds"`
	lastAt          time.Time
	lastCPU         time.Duration
}

func (s *ProcessResourceSummary) Observe(at time.Time, memory uint64, cpu time.Duration) error {
	if at.IsZero() || cpu < 0 || (!s.lastAt.IsZero() && (!at.After(s.lastAt) || cpu < s.lastCPU)) {
		return errors.New("resource samples need increasing time and cumulative CPU")
	}
	if s.PeakMemoryBytes == nil || memory > *s.PeakMemoryBytes {
		value := memory
		s.PeakMemoryBytes = &value
	}
	endMemory, seconds := memory, cpu.Seconds()
	s.EndMemoryBytes, s.CPUSeconds = &endMemory, &seconds
	if !s.lastAt.IsZero() {
		cores := (cpu - s.lastCPU).Seconds() / at.Sub(s.lastAt).Seconds()
		s.EndCPUCores = &cores
		if s.PeakCPUCores == nil || cores > *s.PeakCPUCores {
			peak := cores
			s.PeakCPUCores = &peak
		}
	}
	s.lastAt, s.lastCPU = at, cpu
	return nil
}
