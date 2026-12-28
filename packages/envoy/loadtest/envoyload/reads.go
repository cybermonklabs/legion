package envoyload

import (
	"bytes"
	"cmp"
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

func prepareDebugHeapBytes(raw []byte) []byte {
	return raw
}

const debugHeapPath = "/debug/pprof/heap?debug=1"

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
	FinishedAt  time.Time  `json:"-"`
	Path        string     `json:"-"`
	raw         []byte
}

func (r *TimedRead) finish(at time.Time, err error) {
	r.FinishedAt = at
	if err != nil {
		text := err.Error()
		r.Error, r.Object = &text, nil
		return
	}
	r.CompletedAt = &at
}

func (r *TimedRead) stored(ref *ObjectRef, failure string) {
	r.Object = ref
	if failure != "" {
		r.Error = &failure
	}
}

type AdvisorySubscriberRead struct {
	Account       string    `json:"account"`
	Subscriptions *int      `json:"subscriptions"`
	Read          TimedRead `json:"read"`
}

// AccountRaftRead is one account's /raftz read of a step: how many Raft groups the server listed for
// it, and how many replicated streams and consumers of the account that server's /jsz pages named
// just before, each of which has a group.
type AccountRaftRead struct {
	Account    string    `json:"account"`
	Groups     *int      `json:"groups"`
	Replicated int       `json:"replicated"`
	Read       TimedRead `json:"read"`
}

type StepServerReads struct {
	Server              string                   `json:"server"`
	HeapProfile         TimedRead                `json:"heap_profile"`
	HeapDebug1          TimedRead                `json:"heap_debug1"`
	Varz                TimedRead                `json:"varz"`
	JSZPages            []TimedRead              `json:"jsz_pages"`
	Raftz               TimedRead                `json:"raftz"`
	RaftzAccounts       []AccountRaftRead        `json:"raftz_accounts"`
	MemoryCurrent       TimedRead                `json:"memory_current"`
	MemoryStat          TimedRead                `json:"memory_stat"`
	MemoryCurrentBytes  *uint64                  `json:"memory_current_bytes"`
	MemoryStatValues    map[string]uint64        `json:"memory_stat_values"`
	IOStat              TimedRead                `json:"io_stat"`
	IOPressure          TimedRead                `json:"io_pressure"`
	IOStatValues        []IOStatEntry            `json:"io_stat_values"`
	IOPressureValues    map[string]Pressure      `json:"io_pressure_values"`
	DiskStats           TimedRead                `json:"diskstats"`
	DiskStatsValues     *DiskStat                `json:"diskstats_values"`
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
// CheckNoAuditSubscribers fails a step whose servers list a subscriber to the audit advisories;
// ReadAuditSubscribers alone only records them.
type StepCollector struct {
	Servers                  []StepServer
	Client                   *http.Client
	Now                      func() time.Time
	Read                     func(context.Context, StepServer, string) ([]byte, error)
	BeforeRead               func(context.Context, StepServer, string) error
	StoreRead                func(context.Context, string, string, []byte) (ObjectRef, error)
	CheckNoAuditSubscribers  bool
	RequireEmptyTerminalPage bool
	JSZPageLimit             int
	PublishAckSamples        []time.Duration
	FetchSamples             []time.Duration
	ReadAuditSubscribers     bool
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
	if slices.Contains(stepNodeFiles, path) {
		if server.CgroupDir == "" {
			return nil, errors.New("server has no container cgroup directory")
		}
		return os.ReadFile(filepath.Join(server.CgroupDir, path))
	}
	return monitorGet(ctx, c.Client, server.URL, path)
}

const monitorReadLimit = 5 * time.Second

func monitorGet(ctx context.Context, client *http.Client, base, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, monitorReadLimit)
	defer cancel()
	client = httpClientOr(client)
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
	var err error
	if c.BeforeRead != nil {
		err = c.BeforeRead(ctx, server, path)
	}
	r := TimedRead{StartedAt: c.now(), Path: path}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		r.raw, err = c.fetch(ctx, server, path)
		if err == nil && path == debugHeapPath {
			r.raw = prepareDebugHeapBytes(r.raw)
		}
		if err == nil && len(bytes.TrimSpace(r.raw)) == 0 {
			err = errors.New("required read is empty")
		}
		if err == nil {
			err = parse(r.raw)
		}
	}
	r.finish(c.now(), err)
	return r
}

func (c *StepCollector) storeReads(ctx context.Context, servers []StepServerReads) error {
	if c.StoreRead == nil {
		return nil
	}
	var storing sync.WaitGroup
	var mu sync.Mutex
	var failed error
	for i := range servers {
		for _, read := range stepReads(&servers[i]) {
			if len(read.raw) == 0 {
				continue
			}
			storing.Go(func() {
				object, err := c.StoreRead(ctx, servers[i].Server, read.Path, read.raw)
				read.raw = nil
				if err == nil {
					read.Object = &object
					return
				}
				mu.Lock()
				defer mu.Unlock()
				failed = errors.Join(failed, fmt.Errorf("store %s %s: %w", servers[i].Server, read.Path, err))
			})
		}
	}
	storing.Wait()
	return failed
}

func (c *StepCollector) collectServer(ctx context.Context, server StepServer) StepServerReads {
	r := StepServerReads{Server: server.Name, JSZPages: []TimedRead{}}
	r.HeapProfile = c.read(ctx, server, "/debug/pprof/heap", func(raw []byte) error { _, err := ParseHeapProfile(raw); return err })
	r.HeapDebug1 = c.read(ctx, server, debugHeapPath, func(raw []byte) error {
		stats, err := ParseHeapDebug1MemStats(raw)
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
	r.RaftzAccounts = []AccountRaftRead{}
	for _, account := range replicatedAccounts(pages) {
		account.Read = c.read(ctx, server, "/raftz?acc="+url.QueryEscape(account.Account), func(raw []byte) error {
			snapshot, err := ParseRaftz(raw)
			if err != nil {
				return err
			}
			listed := 0
			for _, group := range snapshot.Groups {
				if group.Account == account.Account {
					listed++
				}
			}
			account.Groups = &listed
			return nil
		})
		r.RaftzAccounts = append(r.RaftzAccounts, account)
	}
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
	r.IOStat = c.read(ctx, server, "io.stat", func(raw []byte) (err error) { r.IOStatValues, err = ParseIOStat(raw); return err })
	r.IOPressure = c.read(ctx, server, "io.pressure", func(raw []byte) (err error) { r.IOPressureValues, err = ParsePressure(raw); return err })
	r.DiskStats = c.read(ctx, server, "diskstats", func(raw []byte) (err error) { r.DiskStatsValues, err = ParseDiskLine(string(raw)); return err })
	if c.CheckNoAuditSubscribers || c.ReadAuditSubscribers {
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
				if count != 0 && c.CheckNoAuditSubscribers {
					return fmt.Errorf("account %s has %d audit subscribers", account, count)
				}
				return nil
			})
			r.AdvisorySubscribers = append(r.AdvisorySubscribers, entry)
		}
	}
	return r
}

const jszPageLimit = 1024

func jszPagePath(limit, offset int) string {
	return "/jsz?accounts=true&streams=true&consumers=true&config=true&limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
}

func stepReads(server *StepServerReads) []*TimedRead {
	reads := []*TimedRead{&server.HeapProfile, &server.HeapDebug1, &server.Varz, &server.Raftz, &server.MemoryCurrent, &server.MemoryStat, &server.IOStat, &server.IOPressure, &server.DiskStats}
	for i := range server.JSZPages {
		reads = append(reads, &server.JSZPages[i])
	}
	for i := range server.RaftzAccounts {
		reads = append(reads, &server.RaftzAccounts[i].Read)
	}
	for i := range server.AdvisorySubscribers {
		reads = append(reads, &server.AdvisorySubscribers[i].Read)
	}
	return reads
}

func replicatedAccounts(pages []JszPage) []AccountRaftRead {
	var accounts []AccountRaftRead
	replicated := func(cluster *JszClusterInfo) int {
		if cluster == nil || len(cluster.Replicas) == 0 {
			return 0
		}
		return 1
	}
	for _, page := range pages {
		for _, detail := range page.AccountDetails {
			account := AccountRaftRead{Account: cmp.Or(detail.Name, detail.ID)}
			for _, stream := range detail.Streams {
				account.Replicated += replicated(stream.Cluster)
				for _, consumer := range stream.Consumers {
					account.Replicated += replicated(consumer.Cluster)
				}
			}
			accounts = append(accounts, account)
		}
	}
	return accounts
}

func lateReads(servers []StepServerReads, earliest time.Time) string {
	var said []string
	for i := range servers {
		var slowest *TimedRead
		var late []string
		for _, read := range stepReads(&servers[i]) {
			took := read.FinishedAt.Sub(read.StartedAt)
			if slowest == nil || took > slowest.FinishedAt.Sub(slowest.StartedAt) {
				slowest = read
			}
			if ended := read.FinishedAt.Sub(earliest); ended > stepReadSpan {
				late = append(late, fmt.Sprintf("%s ended at %.3fs and took %.3fs", read.Path, ended.Seconds(), took.Seconds()))
			}
		}
		if len(late) > 0 {
			said = append(said, fmt.Sprintf("%s: %s; its slowest read, %s, took %.3fs", servers[i].Server, strings.Join(late, ", "),
				slowest.Path, slowest.FinishedAt.Sub(slowest.StartedAt).Seconds()))
		}
	}
	return strings.Join(said, "; ")
}

const stepReadSpan = 5 * time.Second

// Collect reads each server and records the step. A missing interval, a parser failure and a
// collection span above five seconds are the record's Failures, which the judge fails: a server too
// busy to answer in time is a result of the load. An error is of a reply that was not stored.
func (c *StepCollector) Collect(ctx context.Context, phase string, index int, loadFactor float64) (StepRecord, error) {
	r := StepRecord{Phase: phase, Index: index, LoadFactor: loadFactor, StartedAt: c.now(), Failures: []FailureRecord{}, Servers: make([]StepServerReads, len(c.Servers))}
	r.PublishAck, r.Fetch = durationSummary(c.PublishAckSamples), durationSummary(c.FetchSamples)
	var workers sync.WaitGroup
	for i, server := range c.Servers {
		workers.Add(1)
		go func() { defer workers.Done(); r.Servers[i] = c.collectServer(ctx, server) }()
	}
	workers.Wait()
	r.EndedAt = c.now()
	storeErr := c.storeReads(ctx, r.Servers)
	var earliest, latest time.Time
	fail := func(detail string) { r.Failures = append(r.Failures, FailureRecord{Kind: "step_read", Detail: detail}) }
	if len(c.Servers) == 0 {
		fail("no servers to collect")
	}
	for i := range r.Servers {
		server := &r.Servers[i]
		if len(server.JSZPages) == 0 {
			fail(server.Server + ": missing jsz account pages")
		}
		if slices.ContainsFunc(server.AdvisorySubscribers, func(a AdvisorySubscriberRead) bool { return a.Subscriptions != nil && *a.Subscriptions > 0 }) {
			r.IncludingAuditAdvisories = true
		}
		for _, read := range stepReads(server) {
			if read.StartedAt.IsZero() || read.FinishedAt.IsZero() || read.CompletedAt == nil || read.Error != nil {
				detail := "missing required read"
				if read.Error != nil {
					detail = *read.Error
				}
				fail(fmt.Sprintf("%s %s after %.3fs: %s", server.Server, read.Path, read.FinishedAt.Sub(read.StartedAt).Seconds(), detail))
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
		if span > stepReadSpan.Seconds() {
			fail(fmt.Sprintf("required read span is %.6fs, above 5s: %s", span, lateReads(r.Servers, earliest)))
		}
	}
	r.Collection.Within5S = len(r.Failures) == 0 && r.Collection.SpanS != nil && *r.Collection.SpanS <= stepReadSpan.Seconds()
	return r, storeErr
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

// ConsumerReadRequest is one request of a consumer sample, including its unanswered sends. Stream is
// the stream it reads, empty for the names of them all.
// AnsweredAt is null when no send answered within the sample's bound; otherwise it is the first
// answer's, the one the sample uses (send used). SendRecords holds each send in the order they
// began; object names where each answer is stored.
type ConsumerReadRequest struct {
	Name        string             `json:"name"`
	Stream      string             `json:"stream,omitempty"`
	StartedAt   time.Time          `json:"started_at"`
	Sends       int                `json:"sends"`
	AnsweredAt  *time.Time         `json:"answered_at"`
	SendRecords []ConsumerReadSend `json:"send_records"`
	object      string
	used        int
}

func (r ConsumerReadRequest) of() string {
	return strings.TrimSpace(r.Stream + " " + r.Name)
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
	samples         []resourceSample
}

type resourceSample struct {
	At     time.Time      `json:"at"`
	Memory uint64         `json:"memory_bytes"`
	CPU    *time.Duration `json:"cpu_ns"`
}

func (s *ProcessResourceSummary) Observe(at time.Time, memory uint64, cpu time.Duration) error {
	if at.IsZero() || cpu < 0 || (!s.lastAt.IsZero() && (!at.After(s.lastAt) || cpu < s.lastCPU)) {
		return errors.New("resource samples need increasing time and cumulative CPU")
	}
	s.observeMemory(at, memory)
	s.samples[len(s.samples)-1].CPU = &cpu
	s.CPUSeconds = new(cpu.Seconds())
	if !s.lastAt.IsZero() {
		cores := (cpu - s.lastCPU).Seconds() / at.Sub(s.lastAt).Seconds()
		s.EndCPUCores = &cores
		if s.PeakCPUCores == nil || cores > *s.PeakCPUCores {
			s.PeakCPUCores = new(cores)
		}
	}
	s.lastAt, s.lastCPU = at, cpu
	return nil
}

func (s *ProcessResourceSummary) observeMemory(at time.Time, memory uint64) {
	if s.PeakMemoryBytes == nil || memory > *s.PeakMemoryBytes {
		s.PeakMemoryBytes = new(memory)
	}
	s.EndMemoryBytes = new(memory)
	s.samples = append(s.samples, resourceSample{At: at, Memory: memory})
}

func (s *ProcessResourceSummary) observeAgain(samples []resourceSample) error {
	for _, sample := range samples {
		if sample.CPU == nil {
			s.observeMemory(sample.At, sample.Memory)
			continue
		}
		if err := s.Observe(sample.At, sample.Memory, *sample.CPU); err != nil {
			return err
		}
	}
	return nil
}
