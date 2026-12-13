//go:build intake_memory_proof && linux

package processor_test

//ci:reads packages/envoy/scripts/fixtures/github/** memoryProofSmallest reads the mapped fixture corpus outside the measured process

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/selective"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// This test is deliberately not part of ordinary CI. NATS, corpus selection,
// payload construction and listing verification belong to the driver, never
// the measured child. The test-binary RSS is report-only; the compiled-program
// cgroup peak and working set remain the separate harness's measurements.
// It runs on Linux alone: the measured child runs on the processor's production
// CPUs (memoryProofCPUs) by the scheduler affinity it inherits.
const (
	memoryProofBucketBytes = 2500 << 20
	memoryProofLimit       = uint64(1503238553) // floor(0.70 * 2 GiB)
	memoryProofCIState     = 360 << 20          // the specification's 877,000-head cache bound
	// Churn rounds below write exactly 1,000 records. The shared one-sided
	// bound must admit those current-round changes in addition to live records.
	memoryProofChurnChanges = 1000
	// memoryProofCPUs is the CPU count of the processor's container, its component's default.
	memoryProofCPUs = 2
)

var memoryProofAccess held.ProofBridge

func init() { memoryProofHelper = memoryProofRunHelper }

type memoryProofShape struct {
	Name, Event, Path, Kind string
	Route                   delivery.Route
	Size                    int
}

type memoryProofCommand struct {
	Op, Point string
	Count     int
	Shape     memoryProofShape
}

type memoryProofTerm struct {
	Name              string
	Derived, Measured uint64
	Kind              string
}

type memoryProofReading struct {
	Operation, Error string
	PID, Processors  int
	// CPUs is how many CPUs the child may run on (its scheduler affinity), and CPU the user and
	// system CPU time it has spent.
	CPUs int
	CPU  time.Duration
	// Waited is how long an "await-indexed" or "await-scan-end" command waited, and ScanSpan the
	// span an "await-scan-end" command read from its scan's first key to its last.
	Waited, ScanSpan                   time.Duration
	Count, Decodes                     int
	Baseline, Retained                 int64
	Layout                             held.IndexMemoryLayout
	Terms                              []memoryProofTerm
	RefreshPeak, RefreshBound          uint64
	RefreshExcess                      int64
	Encoded, Materialized              uint64
	SnapshotBytes                      uint64
	Shape                              memoryProofShape
	Decode                             map[string]uint64
	Heap, Stack, Runtime, NonHeap, RSS uint64
	Admin                              string
	Reads, Mapped, Network, Waiting    map[string]int
	OrderErrors                        []string
	FirstKeys                          [2]string
	Processed                          map[string]int64
	// Outcomes is every series of processor.ProcessedMetric by
	// "route/outcome": a delivery acknowledged held, malformed or with its
	// body absent is no delivery Processed counts.
	Outcomes map[string]int64
	// Indexed is the held index's records by "route/reason" (held.HeldMetric)
	// and Admitted each admission gate's granted slots, beside Waiting's
	// queued tickets. Due, read only for a "status" command whose Point is
	// "detail", is each route's records the timer reads as due and not
	// started (held.Timer.Waiting): due in its heap, or claimed and waiting for
	// admission or for its leader read. That read walks the whole heap under
	// the store's lock, so a polled status leaves it out.
	Indexed  map[string]int64
	Admitted map[string]int
	Due      map[string]int
	// LeaderReads counts the held store's leader reads by "route/kind"
	// (memoryProofLeaderReads).
	LeaderReads map[string]int64
	// StoreFull is processor.StoreFullMetric by store and Gaps
	// pending.GapsMetric by "hook/reason".
	StoreFull, Gaps map[string]int64
	// Clock is the running processor's fake clock and Armed its pending
	// deadlines, each an offset from Clock with how many wait there: a step
	// that failed waits on that clock, which the driver moves only at a
	// phase's end.
	Clock         time.Time
	Armed         []string
	Churn         []memoryProofChurn
	RefreshStages []memoryProofRefreshStage
	// Running says whether a processor runs in the child as it replies, on every reply.
	Running bool
	// Cost, on the replies to "await-indexed" and "await-scan-end", is what the held leader reads
	// of the processor bootProduction started cost since its boot or the last such reply.
	Cost *memoryProofCostReading
}

type memoryProofChurn struct {
	Round, Live, Changes, Indexed         int
	Retained                              int64
	Bound                                 uint64
	RefreshPeak                           [2]int64
	TimeToFirstReads, TimeToFullOccupancy memoryProofElapsed
	ConcurrentFull                        bool
	LeaderReads                           memoryProofLeaderReadCounts
	RequestChildrenAfterJoin              int
}

type memoryProofRefreshStage struct {
	Stage                                       string
	Peak                                        [2]int64
	Heap, Stack, PendingReplies                 uint64
	Executors, RequestChildren, AddedGoroutines int
	// Numeric times are measured from arming. Observed distinguishes a read
	// at arming from a stage that was never reached, without string storage.
	TimeToFirstReads, TimeToFullOccupancy memoryProofElapsed
	ConcurrentFull                        bool
	LeaderReads                           memoryProofLeaderReadCounts
}

// Both backing arrays are allocated before Baseline and kept reachable through
// Retained and every error return. Rows contain numeric observations and fixed
// stage literals, so filling them adds no map, string payload or backing array.
type memoryProofReportStorage struct {
	Stages []memoryProofRefreshStage
	Churn  []memoryProofChurn
}

func newMemoryProofReportStorage(stages, rounds int) memoryProofReportStorage {
	return memoryProofReportStorage{
		Stages: make([]memoryProofRefreshStage, stages),
		Churn:  make([]memoryProofChurn, rounds),
	}
}

// memoryProofHeadKeys are the fill's held keys whose leader reads a sampled refresh holds on the
// wire: every Slack key of the fill and the 4*RefreshReadsPerRoute GitHub keys a scan of the full
// bucket reaches first. A scan reads the keys in their sorted order (bus.KeyValue's
// VisitStoredKeys), so the head of that order parks each route's refresh workers within the scan's
// first listing page, however large the population.
func memoryProofHeadKeys(count int) []string {
	const githubKeys = 4 * held.RefreshReadsPerRoute
	var slack, github []string
	for i := range count {
		if i < 8*held.RefreshReadsPerRoute && i%2 != 0 {
			slack = append(slack, string(delivery.Slack)+"."+bus.SenderToken(memoryProofID(0, i)))
			continue
		}
		key := string(delivery.GitHub) + "." + bus.SenderToken(memoryProofID(0, i))
		if len(github) == githubKeys && key >= github[githubKeys-1] {
			continue
		}
		at, _ := slices.BinarySearch(github, key)
		github = slices.Insert(github, at, key)
		if len(github) > githubKeys {
			github = github[:githubKeys]
		}
	}
	return append(slack, github...)
}

// memoryProofScanKeys are, of the fill's GitHub records with ids below stored, the first key a scan
// reads in the keys' sorted order, the second last and the last. The occupancy reads id 0's record
// later, so neither of the last two is id 0's.
func memoryProofScanKeys(stored int) (first, secondLast, last string) {
	for i := range stored {
		if i < 8*held.RefreshReadsPerRoute && i%2 != 0 {
			continue
		}
		key := string(delivery.GitHub) + "." + bus.SenderToken(memoryProofID(0, i))
		if first == "" || key < first {
			first = key
		}
		if i == 0 {
			continue
		}
		switch {
		case key > last:
			secondLast, last = last, key
		case key > secondLast:
			secondLast = key
		}
	}
	return first, secondLast, last
}

// memoryProofPeerID is the id of the peer subtest's new GitHub record: of round 9's first 65,536
// ids, the one whose key sorts last before last, so a scan reaches it at its end.
func memoryProofPeerID(last string) string {
	var id, key string
	for i := range 1 << 16 {
		candidate := memoryProofID(9, i)
		k := string(delivery.GitHub) + "." + bus.SenderToken(candidate)
		if k < last && k > key {
			id, key = candidate, k
		}
	}
	return id
}

func memoryProofWire(ctx context.Context, op string, sample bool) error {
	return memoryProofWireQuery(ctx, "op="+op+"&sample="+strconv.FormatBool(sample))
}

func memoryProofWireRoute(ctx context.Context, op string, route delivery.Route) error {
	return memoryProofWireQuery(ctx, "op="+op+"&route="+string(route))
}

func memoryProofWireQuery(ctx context.Context, query string) error {
	bounded, cancel := context.WithTimeout(ctx, bus.RequestTimeout/2)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodPost, os.Getenv("ENVOY_MEMORY_PROOF_WIRE")+"?"+query, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		return fmt.Errorf("wire barrier %s: HTTP %d: %s", query, response.StatusCode, body)
	}
	_, err = io.Copy(io.Discard, response.Body)
	return err
}

type memoryProofRefreshBarrier struct {
	keys           map[string]bool
	active, peak   [3][2]atomic.Int64
	release        [2]chan struct{}
	opened         [2]sync.Once
	baseGoroutines int
	probes         [2]atomic.Int32
	onProbeDone    func(context.Context, delivery.Route)
	mu             sync.Mutex
	armErr         error
	occupancy      [3]memoryProofConcurrentOccupancy
	reads          memoryProofLeaderReads
}

func newMemoryProofRefreshBarrier(keys map[string]bool) *memoryProofRefreshBarrier {
	armed := time.Now()
	b := &memoryProofRefreshBarrier{
		keys:           keys,
		release:        [2]chan struct{}{make(chan struct{}), make(chan struct{})},
		baseGoroutines: runtime.NumGoroutine(),
	}
	for stage := range b.occupancy {
		b.occupancy[stage].armed = armed
	}
	return b
}

func (b *memoryProofRefreshBarrier) observe(ctx context.Context, _ uint64, route delivery.Route, key, point string, encoded uint64) {
	b.reads.observe(route, point, encoded)
	lane := 0
	if route == delivery.Slack {
		lane = 1
	}
	isFilter := key == string(route)+".>"
	answered := point == "response" || (point == "done" && encoded == 0)
	probe := (point == "request" && isFilter && b.probes[lane].CompareAndSwap(0, 1)) ||
		(answered && b.probes[lane].CompareAndSwap(1, 2))
	if probe {
		if answered && b.onProbeDone != nil {
			b.onProbeDone(ctx, route)
		}
		return
	}
	if b.keys != nil && !isFilter && !b.keys[key] {
		return
	}
	stage := 0
	switch point {
	case "request":
	case "response":
		b.change(0, lane, -1)
		stage = 1
	case "decoded":
		stage = 2
	case "done":
		if encoded == 0 {
			b.change(0, lane, -1)
		}
		return
	default:
		return
	}
	b.change(stage, lane, 1)
	if stage == 0 {
		return // The external selective proxy holds the request on the wire.
	}
	defer b.change(stage, lane, -1)
	select {
	case <-b.release[stage-1]:
	case <-ctx.Done():
	}
}
func (b *memoryProofRefreshBarrier) change(stage, lane int, delta int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.active[stage][lane].Add(delta)
	if n > b.peak[stage][lane].Load() {
		b.peak[stage][lane].Store(n)
	}
	b.occupancy[stage].observe(time.Now(), [2]int64{b.active[stage][0].Load(), b.active[stage][1].Load()}, int64(held.RefreshReadsPerRoute))
}

func (b *memoryProofRefreshBarrier) open(stage string) {
	i := 0
	if stage == "decoded" {
		i = 1
	}
	b.opened[i].Do(func() { close(b.release[i]) })
}

func (b *memoryProofRefreshBarrier) sample(ctx context.Context, point string, requireFull bool) (memoryProofRefreshStage, error) {
	row := memoryProofRefreshStage{Stage: point}
	stages := [3]string{"request", "response", "decoded"}
	stage := slices.Index(stages[:], point)
	if stage < 0 {
		return row, fmt.Errorf("unknown refresh stage %q", point)
	}
	row.Stage = stages[stage]
	limit := int64(held.RefreshReadsPerRoute)
	// Calibration and occupancy keep their two-second window after the first
	// reads. Churn instead uses the finite reach bound to wait for both full
	// lanes together across the existing overlap interval.
	reach := time.NewTimer(memoryProofRefreshReach)
	tick := time.NewTicker(time.Millisecond)
	defer reach.Stop()
	defer tick.Stop()
	var window *time.Timer
	defer func() {
		if window != nil {
			window.Stop()
		}
	}()
	var windowEnd <-chan time.Time
	var sampleErr error
observing:
	for {
		row.AddedGoroutines = max(row.AddedGoroutines, runtime.NumGoroutine()-b.baseGoroutines)
		b.mu.Lock()
		active := [2]int64{b.active[stage][0].Load(), b.active[stage][1].Load()}
		row.ConcurrentFull = b.occupancy[stage].observe(time.Now(), active, limit)
		row.TimeToFirstReads, row.TimeToFullOccupancy = b.occupancy[stage].times()
		b.mu.Unlock()
		if active[0] > limit || active[1] > limit || row.AddedGoroutines > 4*held.RefreshReadsPerRoute+32 {
			if requireFull {
				sampleErr = errors.New("refresh occupancy or goroutine bound exceeded")
			}
			break
		}
		if !requireFull && windowEnd == nil && active[0] > 0 && active[1] > 0 {
			window = time.NewTimer(2 * time.Second)
			windowEnd = window.C
		}
		if row.ConcurrentFull {
			break
		}
		select {
		case <-ctx.Done():
			sampleErr = ctx.Err()
			break observing
		case <-reach.C:
			break observing
		case <-windowEnd:
			break observing
		case <-tick.C:
		}
	}
	row.Heap = uint64(memoryProofHeap())
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	row.Stack = stats.StackInuse
	row.Peak = [2]int64{b.peak[stage][0].Load(), b.peak[stage][1].Load()}
	row.PendingReplies = uint64(max(int64(0), b.active[0][0].Load()+b.active[0][1].Load()))
	executors, children := memoryProofRefreshGoroutines()
	row.Executors, row.RequestChildren = executors, children.total()
	row.LeaderReads = b.reads.fixedSnapshot()
	if requireFull {
		if err := memoryProofRefreshOccupancyError(row.Peak, row.ConcurrentFull, limit); err != nil {
			sampleErr = errors.Join(sampleErr, fmt.Errorf("%w; reach bound=%s: first reads=%q full occupancy=%q peaks=%v limit=%d leader reads=%v", err, memoryProofRefreshReach, row.TimeToFirstReads, row.TimeToFullOccupancy, row.Peak, limit, row.LeaderReads))
		}
	}
	return row, sampleErr
}

// memoryProofRequestChildren counts the goroutines leader requests leave behind, each in the one
// bucket its entry closure names: an unanswered inbox's unsubscribe (bus.endReplies), a reply
// wait's connection watcher (bus.connWatch.bound) and a bounded read of the connection's state
// (bus.readWithin). A cancelled request can own both an unsubscribe and a watcher until each is
// scheduled to return, so each kind has a bound of its own.
type memoryProofRequestChildren struct {
	Unsubscribes, Watchers, Reads int
}

func (c memoryProofRequestChildren) total() int { return c.Unsubscribes + c.Watchers + c.Reads }

// memoryProofRefreshGoroutines counts a scan's executors, its route goroutines and its pool's
// workers, and the request children, each under the closure its goroutine started in, its
// outermost frame outside the runtime.
func memoryProofRefreshGoroutines() (executors int, children memoryProofRequestChildren) {
	stacks := make([]runtime.StackRecord, runtime.NumGoroutine()+16)
	n, ok := runtime.GoroutineProfile(stacks)
	for !ok {
		stacks = make([]runtime.StackRecord, n+16)
		n, ok = runtime.GoroutineProfile(stacks)
	}
	for _, stack := range stacks[:n] {
		frames := stack.Stack()
		executor := false
		entry := ""
		for i := len(frames) - 1; i >= 0; i-- {
			fn := runtime.FuncForPC(frames[i])
			if fn == nil {
				continue
			}
			name := fn.Name()
			executor = executor || strings.Contains(name, "held.(*Store).refreshRoute") || strings.Contains(name, "held.(*refreshScan)") || strings.Contains(name, "held.pool.")
			if entry == "" && !strings.HasPrefix(name, "runtime.") {
				entry = name
			}
		}
		if executor {
			executors++
		}
		switch {
		case strings.Contains(entry, "bus.endReplies."):
			children.Unsubscribes++
		case strings.Contains(entry, "bus.connWatch.bound."):
			children.Watchers++
		case strings.Contains(entry, "bus.readWithin["):
			children.Reads++
		}
	}
	return executors, children
}

func memoryProofCheckRefresh(t *testing.T, rows []memoryProofRefreshStage) {
	t.Helper()
	require.Len(t, rows, 3, "all three real refresh stages must be measured")
	for _, row := range rows {
		// Each row is logged before its assertions, so a failure keeps its numbers.
		t.Logf("refresh stage=%s time-to-first-reads=%q time-to-full-occupancy=%q concurrent-full=%t peaks=%v executors=%d request children=%d added goroutines=%d heap=%d stacks=%d pending replies=%d leader reads=%v", row.Stage, row.TimeToFirstReads, row.TimeToFullOccupancy, row.ConcurrentFull, row.Peak, row.Executors, row.RequestChildren, row.AddedGoroutines, row.Heap, row.Stack, row.PendingReplies, row.LeaderReads)
	}
	for _, row := range rows {
		require.True(t, row.ConcurrentFull, "%s refresh requires both full route limits together across 50ms; first reads=%q full occupancy=%q peaks=%v", row.Stage, row.TimeToFirstReads, row.TimeToFullOccupancy, row.Peak)
		for lane, route := range delivery.Routes() {
			require.LessOrEqual(t, row.Peak[lane], int64(held.RefreshReadsPerRoute), "%s %s refresh occupancy-never-exceeds-limit", row.Stage, route)
			require.EqualValues(t, held.RefreshReadsPerRoute, row.Peak[lane], "%s %s refresh occupancy-equals-limit", row.Stage, route)
		}
		require.LessOrEqual(t, row.Executors, 2*(held.RefreshReadsPerRoute+1)+4, "%s bounded-worker assertion", row.Stage)
		// Request children are independent of refresh executors. Concurrent
		// materialization/replay reads have their own admission bounds.
		admitted := admission.IncomingGitHubLimit + admission.HeldGitHubLimit + admission.IncomingSlackLimit + admission.HeldSlackLimit + 1
		require.LessOrEqual(t, row.RequestChildren, 2*held.RefreshReadsPerRoute+admitted+4)
		require.LessOrEqual(t, row.AddedGoroutines, 4*held.RefreshReadsPerRoute+2*admitted+12)
	}
}

// memoryProofChild is the measured child as the driver runs it: its process, with each command's
// reply due by an end and its stop bounded (memoryProofProcess), and its stderr as the driver keeps it.
type memoryProofChild struct {
	*memoryProofProcess
	log memoryProofLog
	// rig and phase are what diagnose reads outside the measured child: the
	// shape's stores, and the deliveries the running phase sends or holds.
	rig   *proctest.Rig
	phase []memoryProofHeldKey
	// refreshKeys are the held keys whose leader reads a sampled refresh holds on the wire
	// (memoryProofHeadKeys).
	refreshKeys []string
}

// memoryProofLogKept is how many lines a failure prints from each window of
// memoryProofLog, memoryProofLineBytes the longest line it keeps whole, and
// memoryProofCrashLines how many lines it keeps from a panic's first line on.
const (
	memoryProofLogKept    = 200
	memoryProofLineBytes  = 4 << 10
	memoryProofCrashLines = 60
)

// memoryProofLog is the child's stderr as the driver keeps it: the last lines
// of any kind, and the last lines that are WARN or ERROR records or no JSON
// record at all (the helper's own refusal, a runtime error), so the INFO lines
// of the work that kept going do not push a failed step's line out. It keeps
// the first lines of a panic apart, since a goroutine dump outruns both
// windows. The processors' lines, the bus client's and the runtime's all reach
// it, each JSON record in one Write (memoryProofStderr).
type memoryProofLog struct {
	mu              sync.Mutex
	partial         []byte
	written         int
	last, notable   []string
	crash           []string
	crashing, ended bool
}

func (l *memoryProofLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for rest := p; len(rest) > 0; {
		line, more, complete := bytes.Cut(rest, []byte("\n"))
		if room := memoryProofLineBytes + 1 - len(l.partial); room > 0 {
			l.partial = append(l.partial, line[:min(len(line), room)]...)
		}
		if !complete {
			break
		}
		l.keep(string(l.partial))
		l.partial = l.partial[:0]
		rest = more
	}
	return len(p), nil
}

func (l *memoryProofLog) keep(line string) {
	l.written++
	if len(line) > memoryProofLineBytes {
		line = line[:memoryProofLineBytes] + " …(line cut)"
	}
	l.last = memoryProofKeepLast(l.last, line)
	if !strings.HasPrefix(line, "{") || strings.Contains(line, `"level":"WARN"`) || strings.Contains(line, `"level":"ERROR"`) {
		l.notable = memoryProofKeepLast(l.notable, line)
	}
	if !l.crashing && (strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ")) {
		l.crashing = true
	}
	if l.crashing && !l.ended {
		l.crash = append(l.crash, line)
		l.ended = len(l.crash) == memoryProofCrashLines
	}
}

func memoryProofKeepLast(lines []string, line string) []string {
	if len(lines) == memoryProofLogKept {
		lines = append(lines[:0], lines[1:]...)
	}
	return append(lines, line)
}

func (l *memoryProofLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "the child wrote %d lines to its stderr", l.written)
	for _, window := range []struct {
		what  string
		lines []string
	}{
		{"its panic's first", l.crash},
		{"its last WARN, ERROR or non-JSON", l.notable},
		{"its last", l.last},
	} {
		if len(window.lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s %d lines:\n%s", window.what, len(window.lines), strings.Join(window.lines, "\n"))
	}
	if len(l.partial) != 0 {
		fmt.Fprintf(&b, "\nand an unfinished line: %s", l.partial)
	}
	return b.String()
}

// watch prints the child's kept lines (memoryProofLog) as t ends once t has
// failed, so the shape's failures and each subtest's carry the child's last
// log lines.
func (c *memoryProofChild) watch(t *testing.T) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("memory proof child pid %d: %s", c.cmd.Process.Pid, c.log.String())
		}
	})
}

func memoryProofStart(t *testing.T, rig *proctest.Rig, generator string, refreshKeys []string) *memoryProofChild {
	t.Helper()
	c := &memoryProofChild{rig: rig, refreshKeys: refreshKeys}
	proxy := testnats.StartProxy(t, rig.URL)
	var wireMu sync.Mutex
	var wireGates []*testnats.Withheld
	wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		wireMu.Lock()
		defer wireMu.Unlock()
		switch request.URL.Query().Get("op") {
		case "hold":
			subject := "$JS.API.STREAM.MSG.GET.KV_" + bus.IntakeHeldBucket
			if route := request.URL.Query().Get("route"); route != "" {
				wireGates = append(wireGates, proxy.Withhold(subject, `"next_by_subj":"$KV.`+bus.IntakeHeldBucket+`.`+route+`.`))
				return
			}
			if len(wireGates) != 0 {
				http.Error(w, "leader requests already held", http.StatusConflict)
				return
			}
			for _, route := range delivery.Routes() {
				wireGates = append(wireGates, proxy.Withhold(subject, `"next_by_subj":"$KV.`+bus.IntakeHeldBucket+`.`+string(route)+`.`))
			}
		case "release":
			for _, gate := range wireGates {
				gate.Release()
			}
			wireGates = nil
		default:
			http.Error(w, "unknown wire barrier operation", http.StatusBadRequest)
		}
	}))
	t.Cleanup(wire.Close)
	// The child lives until the cleanup below has stopped it (memoryProofProcess.stop). t.Context
	// ends before every cleanup runs, so a child under it is killed before that stop;
	// testwait.Context's cancel is a cleanup registered here, before the stop's, so it runs after
	// it, and its give-up deadline still kills a child that outlives the test binary's bound.
	life := testwait.Context(t)
	cmd := exec.CommandContext(life, memoryProofCopy(t))
	cmd.Env = append(os.Environ(), memoryProofRole+"=measure", "ENVOY_MEMORY_PROOF_URL="+proxy.URL(), "ENVOY_MEMORY_PROOF_NATS="+rig.URL, "ENVOY_MEMORY_PROOF_GENERATOR="+generator, "ENVOY_MEMORY_PROOF_WIRE="+wire.URL, fmt.Sprintf("GOMAXPROCS=%d", memoryProofCPUs))
	process, err := newMemoryProofProcess(life, cmd, &c.log, testwait.CleanupShare)
	require.NoError(t, err)
	c.memoryProofProcess = process
	require.NoError(t, memoryProofStartOnProcessorCPUs(cmd))
	t.Cleanup(func() {
		if err := c.stop(false); err != nil {
			t.Errorf("memory proof child: %v; %s", err, c.log.String())
		}
	})
	c.watch(t)
	return c
}

// memoryProofStartOnProcessorCPUs starts cmd on the first memoryProofCPUs CPUs this thread may
// run on, the processor container's CPU count. A forked process inherits the affinity of the
// thread that forks it, so the starting thread takes that set for the start and its own back
// after. NATS and the driver, in this process, keep every CPU, those two included.
func memoryProofStartOnProcessorCPUs(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var own, processor unix.CPUSet
	if err := unix.SchedGetaffinity(0, &own); err != nil {
		return fmt.Errorf("read the CPUs this thread may run on: %w", err)
	}
	for cpu, seen := 0, 0; seen < own.Count() && processor.Count() < memoryProofCPUs; cpu++ {
		if own.IsSet(cpu) {
			seen++
			processor.Set(cpu)
		}
	}
	if processor.Count() < memoryProofCPUs {
		return fmt.Errorf("this thread may run on %d CPUs, fewer than the processor's %d", own.Count(), memoryProofCPUs)
	}
	if err := unix.SchedSetaffinity(0, &processor); err != nil {
		return fmt.Errorf("take the processor's CPUs for the child's start: %w", err)
	}
	started := cmd.Start()
	if err := unix.SchedSetaffinity(0, &own); err != nil {
		return errors.Join(started, fmt.Errorf("give this thread its CPUs back: %w", err))
	}
	return started
}

// ask sends command to the child and returns its reply, due by the moment the test's waits give
// up (testwait.GiveUpAt): a long command, a full population's drain among them, keeps the test's
// whole bound.
func (c *memoryProofChild) ask(t *testing.T, command memoryProofCommand) memoryProofReading {
	t.Helper()
	end, _ := testwait.GiveUpAt(t)
	return c.askBy(t, command, end)
}

// askBy is ask with the reply due by end, or with no end when end is zero. A reply that does not
// come by then fails t, and the child, whose protocol it leaves out of step, is killed and joined
// with a bounded wait (memoryProofProcess.exchange). Only a failure reads the child's stderr.
func (c *memoryProofChild) askBy(t *testing.T, command memoryProofCommand, end time.Time) memoryProofReading {
	t.Helper()
	var read memoryProofReading
	if err := c.request(command.Op, command, &read, end, &c.log); err != nil {
		t.Fatalf("memory proof child: %v", err)
	}
	if read.Error != "" {
		t.Errorf("helper operation %s: %s", command.Op, read.Error)
	}
	require.NotEqual(t, os.Getpid(), read.PID, "NATS/generator must be outside the measured heap")
	return read
}

func TestHeldMemoryDerivationAndDecodeOccupancy(t *testing.T) {
	var fills []memoryProofReading
	decodeMax := map[string]uint64{}
	var maximum memoryProofReading
	for _, shape := range []string{"smallest corpus", "512 KiB inline"} {
		t.Run(shape, func(t *testing.T) {
			// Two occupancy phases each retain about 550 MiB of acknowledged
			// deliveries until age; their stores stay outside the measured child.
			rig := proctest.NewRig(t, intaketest.HeldLimit(memoryProofBucketBytes), intaketest.BodiesLimit(1024<<20), intaketest.PendingBodiesLimit(512<<20), intaketest.DeliveriesLimit(2048<<20), func(s *stores.Store) {
				if s.Name == bus.IntakeCIPendingStream {
					s.Stream.MaxBytes = 1024 << 20
				}
			})
			generator := memoryProofGenerator(t)
			count := memoryProofFill(t, rig, shape)
			child := memoryProofStart(t, rig, generator.URL, memoryProofHeadKeys(count))
			read := child.ask(t, memoryProofCommand{Op: "calibrate", Count: count})
			require.Equal(t, memoryProofCPUs, read.Processors, "the measured child's GOMAXPROCS is the processor's production CPUs")
			require.Equal(t, memoryProofCPUs, read.CPUs, "the measured child may run on the processor's production CPUs alone")
			fills = append(fills, read)
			// A failed check of the calibration fails this subtest alone; every later subtest of
			// the shape still runs and names its own cause.
			t.Run("calibration", func(t *testing.T) {
				memoryProofCheckCalibration(t, read)
				memoryProofCheckRefresh(t, read.RefreshStages)
			})
			fault := child.ask(t, memoryProofCommand{Op: "omitted-snapshot", Count: count})
			require.GreaterOrEqual(t, fault.SnapshotBytes, uint64(96*count))
			if memoryProofDistance(fault.Retained, int64(fault.Layout.Retained())) <= int64(32*count) {
				t.Errorf("omitted sorted snapshot escaped aggregate comparison: %+v", fault)
			}
			// Both fills are also checked below as a pair: a planted omission
			// must fail the growth check, not just a named-term assertion.
			fills = append(fills, fault)
			for _, term := range read.Terms {
				t.Logf("layout term: %s", memoryProofJSON(term))
			}
			t.Logf("calibration: %s", memoryProofJSON(read))
			maximum = memoryProofLarger(maximum, read)
			for _, stage := range read.RefreshStages {
				maximum.Stack = max(maximum.Stack, stage.Stack)
			}
			if shape == "smallest corpus" {
				for _, row := range memoryProofShapes() {
					peak := child.ask(t, memoryProofCommand{Op: "decode", Shape: row})
					for point, bytes := range peak.Decode {
						decodeMax[point] = max(decodeMax[point], bytes)
					}
					maximum = memoryProofLarger(maximum, peak)
					t.Logf("decode: %s", memoryProofJSON(peak))
				}
			}
			// Listing is complete and field-exact while no retry can change it.
			t.Run("streamed admin listing", func(t *testing.T) {
				child.watch(t)
				started := child.ask(t, memoryProofCommand{Op: "boot"})
				memoryProofVerifyListing(t, rig, started.Admin, count)
			})
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			t.Run("production peer writes", func(t *testing.T) {
				child.watch(t)
				memoryProofPeerWrites(t, rig, child, count)
			})
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			occupied := t.Run("simultaneous occupancy", func(t *testing.T) {
				child.watch(t)
				memoryProofOccupancy(t, rig, child, count)
			})
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			if !occupied {
				// A passing occupancy deletes every record of its phases; a failed one leaves them
				// in the full bucket, which would refuse the writes of every later subtest.
				memoryProofPurgePhase(t, rig, child)
			}
			t.Run("refused retries remain durable", func(t *testing.T) {
				child.watch(t)
				memoryProofRefusedRetries(t, rig, child)
			})
			child.ask(t, memoryProofCommand{Op: "stop"})
			allDue := t.Run("all due together", func(t *testing.T) {
				child.watch(t)
				memoryProofAllDue(t, rig, child)
			})
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			if !allDue {
				// A passing all-due pass publishes every record and leaves the bucket empty; a failed
				// one leaves the rest of the fill, which the churn's scans would read as records it
				// never wrote and report as a lost survivor.
				memoryProofPurgeHeld(t, rig)
			}
			t.Run("failed-scan churn", func(t *testing.T) {
				child.watch(t)
				churn := memoryProofFailedScanChurn(t, rig, child)
				maximum = memoryProofLarger(maximum, churn)
				t.Logf("failed-scan churn: %s", memoryProofJSON(churn))
			})
		})
	}
	if len(fills) == 4 {
		a, omittedA, b, omittedB := fills[0], fills[1], fills[2], fills[3]
		allowance := int64(32) * memoryProofDistance(int64(a.Count), int64(b.Count))
		growth := (b.Retained - a.Retained) - (int64(b.Layout.Retained()) - int64(a.Layout.Retained()))
		if memoryProofDistance(growth, 0) > allowance {
			t.Errorf("layout growth residual=%d B exceeds %d B for count change %d", growth, allowance, b.Count-a.Count)
		}
		faultGrowth := (omittedB.Retained - omittedA.Retained) - (int64(omittedB.Layout.Retained()) - int64(omittedA.Layout.Retained()))
		if memoryProofDistance(faultGrowth, 0) <= allowance {
			t.Errorf("omitted sorted snapshot escaped growth comparison: residual=%d allowance=%d", faultGrowth, allowance)
		}
	}
	memoryProofAccount(t, fills, decodeMax, maximum)
	// This dependency is deliberately a failure, not a skipped row or a
	// zero-byte cache. Every available measurement above must still run.
	t.Errorf("waits on INFRA-8376: envoy_ci_evidence 877,000-head resident workload and evidence-cache term are not on this branch yet")
}

func memoryProofJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("JSON encoding failed: %v", err)
	}
	return string(data)
}

func memoryProofDistance(a, b int64) int64 {
	if a < b {
		return b - a
	}
	return a - b
}

func memoryProofLarger(a, b memoryProofReading) memoryProofReading {
	a.Heap, a.Stack, a.Runtime, a.NonHeap, a.RSS = max(a.Heap, b.Heap), max(a.Stack, b.Stack), max(a.Runtime, b.Runtime), max(a.NonHeap, b.NonHeap), max(a.RSS, b.RSS)
	a.Processors = max(a.Processors, b.Processors)
	return a
}

func memoryProofCheckCalibration(t *testing.T, read memoryProofReading) {
	t.Helper()
	derived := int64(read.Layout.Retained())
	if memoryProofDistance(read.Retained, derived) > int64(32*read.Count) {
		t.Errorf("retained=%d derived=%d residual=%d allowance=%d at N=%d", read.Retained, derived, read.Retained-derived, 32*read.Count, read.Count)
	}
	for _, term := range read.Terms {
		if term.Measured > term.Derived {
			t.Errorf("%s: measured allocation=%d exceeds derived=%d", term.Name, term.Measured, term.Derived)
		}
	}
	if read.RefreshExcess > 0 {
		t.Errorf("in-place refresh exceeded its actual-layout bound by %d B: peak=%d bound=%d", read.RefreshExcess, read.RefreshPeak, read.RefreshBound)
	}
}

// Select the smallest existing mapped corpus member, rather than call an empty
// JSON object a valid delivery. Corpus construction remains outside the child.
func memoryProofSmallest(t *testing.T) (string, []byte) {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	root := testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "github"))
	var smallest []byte
	var selected, selectedFile string
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		name := strings.TrimPrefix(entry.Name(), "e2e-")
		var event string
		for _, prefix := range []string{"pull-request-review-comment", "pull-request-review", "pull-request", "check-suite", "check-run", "workflow-run", "issue-comment", "sub-issues", "merge-group", "issues", "push", "pull_request_review_comment", "pull_request_review", "pull_request", "check_suite", "check_run", "workflow_run", "issue_comment", "sub_issues", "merge_group"} {
			if strings.HasPrefix(name, prefix+"-") || name == prefix+".json" {
				event = strings.ReplaceAll(prefix, "-", "_")
				break
			}
		}
		if event == "" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		payload, err := selective.Decode(body, string(delivery.GitHub), event)
		if err != nil {
			return err
		}
		mapped := len(contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Body: payload}, "@legion")) != 0 || len(contracts.GithubCIObservations(event, payload, "")) != 0
		if mapped && (smallest == nil || len(body) < len(smallest)) {
			selected, selectedFile, smallest = event, entry.Name(), body
		}
		return nil
	}))
	require.NotEmpty(t, smallest, "the pinned corpus must contain a mapped delivery")
	t.Logf("smallest mapped corpus member=%s event=%s bytes=%d", selectedFile, selected, len(smallest))
	return selected, smallest
}

func memoryProofID(round, i int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", round, i) }

func memoryProofEncode(t *testing.T, r held.Record) []byte {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, gob.NewEncoder(&out).Encode(r))
	return out.Bytes()
}

// memoryProofReceived is when the driver's run began, the receipt time of every record it writes.
// A processor on a fake clock from the proof's first moment reads such a record as received in its
// future, and one on the real clock as received within the run, far inside processor.LateCopyAge,
// so neither counts it as a late copy.
var memoryProofReceived = time.Now().UTC().Truncate(time.Second)

func memoryProofRecord(route delivery.Route, id, event string, body []byte, due time.Time) held.Record {
	d := intaketest.Delivery(route, id, body)
	d.Event, d.Hook, d.Attempt = event, intaketest.FirstAppHookID, "a"
	d.Received = memoryProofReceived
	if d.Object != "" {
		identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
		if err != nil {
			panic(err)
		}
		d.Object = delivery.ObjectName(identity, d.Attempt)
		d.Body = nil
	}
	return held.Record{Delivery: d, Reason: held.ReasonRefused, NextTry: due}
}

// memoryProofFill writes records of shape to the held bucket, ids 0 on, until the bucket refuses
// one as full, and returns how many it stored. It writes one record at a time: the refusal must
// come at the first record past the byte limit, so the stored records are exactly ids 0 to
// count-1, the set memoryProofHeadKeys, memoryProofScanKeys and the subtests' purges by id derive
// their keys from. Writes in flight together reach the server in no fixed order, so at the limit a
// later id could be stored and an earlier one refused.
func memoryProofFill(t *testing.T, rig *proctest.Rig, shape string) int {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	event, body := memoryProofSmallest(t)
	if shape == "512 KiB inline" {
		// An unread padding member keeps every 512 KiB record a valid mapped
		// delivery without making each published envelope 512 KiB.
		body = memoryProofSized(delivery.InlineLimit, `{"action":"opened","repository":{"full_name":"a/b","name":"b","owner":{"login":"a"}},"issue":{"number":1,"title":"t"},"intake_test_padding":"`, "x", `"}`)
		event = "issues"
	}
	due := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)
	count := 0
	for {
		route, recordEvent, recordBody := delivery.GitHub, event, body
		// Keep a bounded Slack sample in the same full bucket, so both
		// declared route pools can fill for either record class. The rest
		// of the population remains the existing smallest GitHub corpus.
		if count < 8*held.RefreshReadsPerRoute && count%2 != 0 {
			route = delivery.Slack
			// The smallest corpus keeps Slack's own published event whole:
			// memoryProofWorkBody pads with a member of its own, so it makes
			// only bodies larger than the event with that member empty.
			recordEvent, recordBody = "event_callback", slackBody(t, memoryProofID(0, count))
			if shape == "512 KiB inline" {
				recordEvent, recordBody = memoryProofWorkBody(t, route, memoryProofID(0, count), delivery.InlineLimit)
			}
		}
		r := memoryProofRecord(route, memoryProofID(0, count), recordEvent, recordBody, due)
		_, err := kv.Put(held.Key(intaketest.Identity(t, r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)), memoryProofEncode(t, r))
		if err != nil {
			info, readErr := rig.JS.StreamInfo("KV_" + bus.IntakeHeldBucket)
			require.NoError(t, readErr)
			encoded := len(memoryProofEncode(t, r)) + 512
			require.Greater(t, info.State.Bytes+uint64(encoded), uint64(memoryProofBucketBytes), "fill stopped short: %v", err)
			require.EqualValues(t, count, info.State.Msgs)
			t.Logf("held fill %s count=%d stored_bytes=%d max_bytes=%d refusal=%v", shape, count, info.State.Bytes, info.Config.MaxBytes, err)
			break
		}
		count++
	}
	return count
}

func memoryProofGenerator(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var shape memoryProofShape
		if err := json.NewDecoder(r.Body).Decode(&shape); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, err := memoryProofBody(shape)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server
}

// Complete tokens plus trailing JSON whitespace give an exact admitted size.
func memoryProofSized(size int, prefix, element, suffix string) []byte {
	out := make([]byte, size)
	at := copy(out, prefix)
	for at+len(element)+len(suffix) <= size {
		at += copy(out[at:], element)
	}
	at += copy(out[at:], suffix)
	for at < len(out) {
		out[at] = ' '
		at++
	}
	return out
}

func memoryProofBody(s memoryProofShape) ([]byte, error) {
	switch s.Kind {
	case "unused":
		return memoryProofSized(s.Size, `{"unused":[`, `{"":0},`, `{}]}`), nil
	case "PR array":
		return memoryProofSized(s.Size, `{"action":"completed","repository":{"full_name":"a/b","owner":{"login":"a"},"name":"b"},"`+s.Event+`":{"path":".github/workflows/ci-results.yaml","name":"ci","id":7,"head_sha":"abc","pull_requests":[`, `{"number":0},`, `{}]}}`), nil
	case "recursive":
		return memoryProofSized(s.Size, `{"type":"event_callback","event_id":"ev","event":{"type":"message","`+s.Path+`":[`+strings.Repeat("[", 9990), `{"a":{"text":"雪 <&>\\\""}},`, `{}`+strings.Repeat("]", 9990)+`]}}`), nil
	case "labels":
		return memoryProofSized(s.Size, `{"action":"queued","repository":{"id":1,"full_name":"a/b"},"workflow_job":{"id":1,"run_id":2,"labels":[`, `"雪<&>\\\"",`, `null]}}`), nil
	case "tree-string":
		container, field, ok := strings.Cut(s.Path, ".")
		if !ok {
			return nil, errors.New("missing Slack display path")
		}
		return memoryProofSized(s.Size, `{"type":"event_callback","event_id":"ev","event":{"type":"message","`+container+`":[{"`+field+`":"`, `雪\u003c\u0026\"`, `"}]}}`), nil
	case "string":
		root := map[string]any{"action": "completed", "repository": map[string]any{"id": 1, "full_name": "a/b", "owner": map[string]any{"login": "a"}, "name": "b", "default_branch": "main"}, "ref": "refs/heads/main"}
		if s.Route == delivery.Slack {
			root["type"], root["event_id"], root["event"] = "event_callback", "ev", map[string]any{"type": "message", "subtype": "message_changed", "channel": "C1", "text": "text", "message": map[string]any{"text": "edited"}}
		} else {
			root[s.Event] = map[string]any{"id": 7, "number": 42, "path": ".github/workflows/ci-results.yaml", "name": "ci", "head_sha": "abc", "pull_requests": []any{map[string]any{"number": 42}}}
		}
		current := root
		parts := strings.Split(s.Path, ".")
		for _, part := range parts[:len(parts)-1] {
			next, ok := current[part].(map[string]any)
			if !ok {
				next = map[string]any{}
				current[part] = next
			}
			current = next
		}
		const marker = "memory-proof-string-marker"
		current[parts[len(parts)-1]] = marker
		template, err := json.Marshal(root)
		if err != nil {
			return nil, err
		}
		prefix, suffix, found := bytes.Cut(template, []byte(marker))
		if !found {
			return nil, errors.New("maximal string marker missing")
		}
		return memoryProofSized(s.Size, string(prefix), `雪\u003c\u0026\"`, string(suffix)), nil
	default:
		return nil, fmt.Errorf("unknown workload kind %q", s.Kind)
	}
}

func memoryProofShapes() []memoryProofShape {
	var out []memoryProofShape
	add := func(route delivery.Route, event, kind, path string) {
		size := 25 << 20
		if route == delivery.Slack {
			size = 1 << 20
		}
		out = append(out, memoryProofShape{Name: string(route) + "/" + event + "/" + kind + "/" + path, Route: route, Event: event, Kind: kind, Path: path, Size: size})
	}
	add(delivery.GitHub, "unknown", "unused", "")
	for _, event := range []string{"workflow_run", "check_run", "check_suite"} {
		add(delivery.GitHub, event, "PR array", "")
	}
	for _, path := range []string{"blocks", "attachments", "files"} {
		add(delivery.Slack, "", "recursive", path)
	}
	add(delivery.GitHub, "workflow_job", "labels", "")
	for _, container := range []string{"blocks", "attachments"} {
		for _, field := range strings.Fields("pretext author_name author_subname title text alt_text value footer type fallback") {
			add(delivery.Slack, "", "tree-string", container+"."+field)
		}
	}
	for _, field := range []string{"name", "title", "filetype"} {
		add(delivery.Slack, "", "tree-string", "files."+field)
	}
	// Keep this matrix explicit: every fully read scalar/complete-value field
	// in selective/tables.go gets its own maximal, escaping-expanded string.
	fields := map[string]string{
		"unknown":                     "action repository.owner.login repository.name repository.full_name",
		"issue_comment":               "issue.number issue.title comment.body comment.user.login comment.html_url",
		"pull_request_review_comment": "pull_request.number pull_request.title pull_request.head.sha comment.body comment.user.login comment.html_url comment.path comment.line comment.original_line",
		"pull_request_review":         "pull_request.number pull_request.title pull_request.head.sha review.body review.user.login review.html_url review.state review.id review.submitted_at review.commit_id",
		"pull_request":                "before sender.login pull_request.number pull_request.title pull_request.user.login pull_request.html_url pull_request.head.sha pull_request.head.ref pull_request.head.repo.full_name pull_request.base.ref pull_request.state pull_request.draft pull_request.merged pull_request.merge_commit_sha pull_request.merged_at pull_request.merged_by.login pull_request.updated_at pull_request.body pull_request.stack.number pull_request.stack.base.ref pull_request.stack.position pull_request.stack.size",
		"issues":                      "issue.number issue.title issue.user.login issue.html_url issue.body",
		"sub_issues":                  "parent_issue.number parent_issue.title parent_issue.html_url sub_issue.number sub_issue.title sub_issue.html_url parent_issue_repo.full_name sub_issue_repo.full_name sender.login",
		"push":                        "ref after before pusher.name sender.login head_commit.message compare",
		"workflow_run":                "repository.default_branch workflow_run.name workflow_run.path workflow_run.head_branch workflow_run.status workflow_run.conclusion workflow_run.event workflow_run.id workflow_run.run_attempt workflow_run.head_sha workflow_run.run_started_at workflow_run.updated_at workflow_run.html_url workflow_run.head_repository.full_name",
		"check_run":                   "repository.default_branch check_run.app.id check_run.app.slug check_run.check_suite.head_branch check_run.details_url check_run.head_sha check_run.status check_run.conclusion check_run.id check_run.name check_run.html_url check_run.completed_at check_run.started_at",
		"check_suite":                 "check_suite.head_branch check_suite.head_sha check_suite.app.id check_suite.status check_suite.conclusion check_suite.id check_suite.updated_at",
		"merge_group":                 "merge_group.head_sha merge_group.head_ref merge_group.base_sha merge_group.base_ref reason",
		"workflow_job":                "action repository.full_name workflow_job.check_run_url workflow_job.status workflow_job.conclusion workflow_job.created_at workflow_job.started_at workflow_job.completed_at workflow_job.runner_name workflow_job.runner_group_name",
	}
	events := make([]string, 0, len(fields))
	for event := range fields {
		events = append(events, event)
	}
	slices.Sort(events)
	for _, event := range events {
		for _, path := range strings.Fields(fields[event]) {
			add(delivery.GitHub, event, "string", path)
		}
	}
	for _, path := range strings.Fields("type event_id team_id event.type event.subtype event.event_ts event.username event.bot_profile.name event.deleted_ts event.root.ts event.channel event.channel_type event.user event.bot_id event.ts event.thread_ts event.text event.edited.user event.message.channel event.message.channel_type event.message.user event.message.bot_id event.message.ts event.message.thread_ts event.message.text event.message.edited.user") {
		add(delivery.Slack, "", "string", path)
	}
	return out
}

func memoryProofHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func memoryProofMemory(read *memoryProofReading) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	read.PID = os.Getpid()
	read.Processors = runtime.GOMAXPROCS(0)
	read.Heap, read.Stack = max(read.Heap, m.HeapAlloc), max(read.Stack, m.StackSys)
	read.Runtime = max(read.Runtime, m.MSpanSys+m.MCacheSys+m.GCSys+m.OtherSys)
	read.NonHeap = max(read.NonHeap, m.Sys-m.HeapSys)
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		read.RSS = uint64(usage.Maxrss) * 1024 // Linux reports ru_maxrss in KiB.
		read.CPU = time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
	}
	var allowed unix.CPUSet
	if unix.SchedGetaffinity(0, &allowed) == nil {
		read.CPUs = allowed.Count()
	}
}

type memoryProofComponent struct {
	client                 *bus.Client
	clock                  *clocktest.Fake
	p                      *processor.Processor
	stop                   context.CancelFunc
	done                   chan error
	admin                  *admin.Server
	reads, mapped, network map[string]*memoryProofBarrier
	orderMu                sync.Mutex
	first                  [2]string
	registry               *metrics.Registry
	peak                   memoryProofReading
	refreshClock           *materializationRefreshClock
	refresh                *memoryProofRefreshBarrier
	leaderReads            *memoryProofLeaderReads
	// clockAt is the latest moment any fake clock of this child has read. Each new fake starts
	// there, so a time that a stopped processor wrote, such as its released lease's deadline, is
	// never ahead of the next processor's clock, as on a real clock.
	clockAt time.Time
	// own is the client of a processor that bootProduction started, closed when it stops.
	own *bus.Client
	// cost attributes the leader reads of a processor bootProduction started (memoryProofScanCost),
	// and costMark is the cost reading the next "await-indexed" or "await-scan-end" reply counts from.
	cost     *memoryProofProductionScanCost
	costMark memoryProofCostReading
	// restoreHooks takes the running processor's held store off the read hook it was booted with,
	// once its run, every scan of it and every request to its admin server have ended (shutdown).
	restoreHooks func()
}

// memoryProofScanCostOpen bounds all retained leader-read timings together,
// partitioned equally between the two route meters. Untracked reads are counted
// as untimed, and their completions cannot change a retained read.
const memoryProofScanCostOpen = 1024

// memoryProofCPUStatPath is the cgroup v2 cpu.stat of the container the child runs in.
const memoryProofCPUStatPath = "/sys/fs/cgroup/cpu.stat"

// The per-route meters retain only bounded open reads and O(1) interval
// accumulators. Page details have a separate fixed tail; its overwrites do not
// discard any interval from the running attribution.
type memoryProofProductionScanCost struct {
	routes [2]*memoryProofScanCost
	reads  *memoryProofLeaderReads
	pages  bus.ProofStoredKeysPageRing
}

func newMemoryProofProductionScanCost(at time.Time) *memoryProofProductionScanCost {
	cost := &memoryProofProductionScanCost{reads: &memoryProofLeaderReads{}}
	for lane := range cost.routes {
		cost.routes[lane] = newMemoryProofScanCost(memoryProofScanCostOpen / len(cost.routes))
		cost.routes[lane].activity = memoryProofScanActivity{last: at, limit: int64(held.RefreshReadsPerRoute)}
	}
	return cost
}

type memoryProofRouteCostReading struct {
	Reads                            memoryProofScanCostReading
	Requests, Live, Markers, Decoded int64
	AttributionIncomplete            string `json:",omitempty"`
	memoryProofScanActivityReading
}

// memoryProofCostReading is what held leader reads cost over a span: their count and time
// (memoryProofScanCost), the child's user and system CPU time (getrusage), and the cpu.stat counters
// of its cgroup, which it shares with the driver and NATS. CgroupError labels a
// missing or failed baseline or current reading; no delta is reported unless
// both readings supplied counters without error.
type memoryProofCostReading struct {
	Reads        memoryProofScanCostReading
	Routes       map[string]memoryProofRouteCostReading
	Listing      bus.ProofStoredKeysPages
	User, System time.Duration
	Cgroup       map[string]uint64 `json:",omitempty"`
	CgroupError  string            `json:",omitempty"`
}

func (r memoryProofScanCostReading) attributionIncomplete() string {
	if r.Untimed == 0 {
		return ""
	}
	return fmt.Sprintf("%d untimed leader reads since boot; read timing, occupancy and unattributed residual are incomplete", r.Untimed)
}

// memoryProofCostNow is cost's counts with the child's CPU time and its cgroup's counters now.
func memoryProofCostNow(cost *memoryProofProductionScanCost) memoryProofCostReading {
	r := memoryProofCostReading{Routes: make(map[string]memoryProofRouteCostReading, 2)}
	for lane, route := range delivery.Routes() {
		counts := cost.reads.routeSnapshot(lane)
		name := string(route)
		meter := cost.routes[lane]
		reads := meter.snapshot()
		r.Routes[name] = memoryProofRouteCostReading{
			Reads: reads, Requests: counts.Requests, Live: counts.Live,
			Markers: counts.Markers, Decoded: counts.Decoded,
			AttributionIncomplete:          reads.attributionIncomplete(),
			memoryProofScanActivityReading: meter.activityAt(time.Now()),
		}
		r.Reads.Requests += reads.Requests
		r.Reads.Responses += reads.Responses
		r.Reads.Decoded += reads.Decoded
		r.Reads.Untimed += reads.Untimed
		r.Reads.Open += reads.Open
		r.Reads.WaitNanos += reads.WaitNanos
		r.Reads.DecodeNanos += reads.DecodeNanos
	}
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		r.User, r.System = time.Duration(usage.Utime.Nano()), time.Duration(usage.Stime.Nano())
	}
	var err error
	if r.Cgroup, err = memoryProofReadCPUStat(memoryProofCPUStatPath); err != nil {
		r.CgroupError = err.Error()
	}
	return r
}

func (r memoryProofCostReading) since(before memoryProofCostReading) memoryProofCostReading {
	since := memoryProofCostReading{Reads: r.Reads.since(before.Reads), User: r.User - before.User, System: r.System - before.System}
	since.Cgroup, since.CgroupError = memoryProofCPUStatDeltaReading(before.Cgroup, r.Cgroup, before.CgroupError, r.CgroupError)
	since.Routes = make(map[string]memoryProofRouteCostReading, 2)
	for name, route := range r.Routes {
		previous := before.Routes[name]
		since.Routes[name] = memoryProofRouteCostReading{
			Reads: route.Reads.since(previous.Reads), Requests: route.Requests - previous.Requests,
			Live: route.Live - previous.Live, Markers: route.Markers - previous.Markers, Decoded: route.Decoded - previous.Decoded,
			// An untimed read can cross this mark. Keep the cumulative
			// warning even when this window added no further untimed read.
			AttributionIncomplete:          route.AttributionIncomplete,
			memoryProofScanActivityReading: route.memoryProofScanActivityReading.since(previous.memoryProofScanActivityReading),
		}
	}
	return since
}

// costSinceMark is what the leader reads of the processor bootProduction started cost since
// costMark, and moves costMark to now; nil when no such processor runs.
func (c *memoryProofComponent) costSinceMark() *memoryProofCostReading {
	if c.cost == nil {
		return nil
	}
	now := memoryProofCostNow(c.cost)
	since := now.since(c.costMark)
	since.Listing = c.cost.pages.ReadAndReset()
	c.costMark = now
	return &since
}

// bootProduction starts a processor as production runs its held timer: on the real clock,
// through a client of its own straight to NATS with the production bucket read bound, with no
// admission pause, materialization barrier, refresh gate or publisher barrier. It has the proof's
// hook list and no service client or grant of a deployed processor. Leader reads
// and listing boundaries are observed per route, alongside the scan's first and
// last keys. Attribution covers the same boot-to-reading or reading-to-reading
// window as the cost counters; unattributed time can include inter-scan waits.
func (c *memoryProofComponent) bootProduction(ctx context.Context, _ string) error {
	if c.p != nil {
		return errors.New("processor already running")
	}
	logger := logging.NewWithWriter("memory-proof-production", memoryProofStderr)
	client, err := bus.Connect([]string{os.Getenv("ENVOY_MEMORY_PROOF_NATS")}, bus.WithName("production memory proof"), bus.WithStreamMessageReads(), bus.WithLogger(slog.New(slog.NewJSONHandler(memoryProofStderr, nil))), bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		return err
	}
	c.clock, c.refreshClock, c.refresh = nil, nil, nil
	c.registry = metrics.New()
	cost := newMemoryProofProductionScanCost(time.Now())
	mark := memoryProofCostNow(cost)
	p, err := processor.New(processor.Config{Bus: client, Publisher: ghrename.Publishing(client, ghrename.Renames{}, logger), Hooks: proctest.HookList(), Holder: "memory-proof-production", Clock: clock.Real(), Logger: logger, Metrics: c.registry})
	if err != nil {
		client.Close()
		return err
	}
	c.p, c.own = p, client
	reads := cost.reads
	c.leaderReads, c.cost, c.costMark = reads, cost, mark
	restorePages := bus.ObserveStoredKeysPagesForProof(&cost.pages, func(keys, point string, at time.Time) {
		route, _, _ := strings.Cut(keys, ".")
		lane := slices.Index(delivery.Routes(), delivery.Route(route))
		if lane < 0 {
			return
		}
		delta := int64(1)
		if point == "answer" {
			delta = -1
		}
		cost.routes[lane].listing(at, delta)
	})
	restoreReads := memoryProofAccess.ReadHooks(processor.HeldStoreForTest(p), func(_ context.Context, read uint64, route delivery.Route, key, point string, encoded uint64) {
		reads.observe(route, point, encoded)
		if lane := slices.Index(delivery.Routes(), route); lane >= 0 {
			cost.routes[lane].observe(read, point, encoded, time.Now())
		}
	})
	c.restoreHooks = func() {
		restoreReads()
		restorePages()
	}
	return c.start(ctx)
}

func memoryProofLogScanAttribution(t *testing.T, scan string, cost *memoryProofCostReading) {
	t.Helper()
	if cost == nil {
		return
	}
	for _, route := range delivery.Routes() {
		r := cost.Routes[string(route)]
		t.Logf("production %s route=%s attribution: elapsed=%s open-read integral=%s any-read-open=%s leader-reads-at-configured-count(%d)=%s listing=%s listing-with-no-read-open=%s unattributed=%s requests=%d live=%d markers=%d decoded=%d untimed=%d incomplete=%q",
			scan, route, time.Duration(r.ElapsedNanos), time.Duration(r.OpenReadNanos), time.Duration(r.AnyReadNanos), held.RefreshReadsPerRoute, time.Duration(r.LeaderReadsAtConfiguredCountNanos),
			time.Duration(r.ListingNanos), time.Duration(r.ListingNoReadNanos), time.Duration(r.UnattributedNanos), r.Requests, r.Live, r.Markers, r.Decoded, r.Reads.Untimed, r.AttributionIncomplete)
	}
	t.Logf("production %s listing page tail: %s", scan, memoryProofJSON(cost.Listing))
}

// awaitScanEnd waits, within the proof's wait bound, for the next complete GitHub refresh scan of
// the processor that bootProduction started to join and return nil, and reports how long it waited
// (Waited) and that completed scan's wall-clock span (ScanSpan).
func (c *memoryProofComponent) awaitScanEnd(ctx context.Context) (memoryProofReading, error) {
	var read memoryProofReading
	if c.p == nil || c.own == nil {
		return read, errors.New("no processor that bootProduction started is running")
	}
	timer := processor.HeldTimerForTest(c.p)
	before, _, _ := memoryProofAccess.CompletedScans(timer, delivery.GitHub)
	began := time.Now()
	bound := time.NewTimer(memoryProofWaitBound)
	defer bound.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		count, scanStart, scanEnd := memoryProofAccess.CompletedScans(timer, delivery.GitHub)
		if count > before {
			read.Waited = time.Since(began)
			if !scanStart.IsZero() && !scanEnd.IsZero() && scanEnd.After(scanStart) {
				read.ScanSpan = scanEnd.Sub(scanStart)
			}
			return read, nil
		}
		select {
		case <-tick.C:
		case <-bound.C:
			read.Waited = time.Since(began)
			return read, fmt.Errorf("no complete GitHub refresh scan joined within %s (completed=%d)", read.Waited, count)
		case <-ctx.Done():
			return read, ctx.Err()
		}
	}
}

// awaitIndexed waits, without stopping the processor's world as a status reading does, until its
// held index holds count records, and answers how long that took from the call.
func (c *memoryProofComponent) awaitIndexed(ctx context.Context, count int) (memoryProofReading, error) {
	read := memoryProofReading{Count: count}
	if c.p == nil {
		return read, errors.New("no processor is running")
	}
	store := processor.HeldStoreForTest(c.p)
	began := time.Now()
	bound := time.NewTimer(memoryProofWaitBound)
	defer bound.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		indexed := memoryProofAccess.Entries(store)
		if indexed >= count {
			read.Count, read.Waited = indexed, time.Since(began)
			return read, nil
		}
		select {
		case <-ctx.Done():
			return read, ctx.Err()
		case <-bound.C:
			read.Count, read.Waited = indexed, time.Since(began)
			return read, fmt.Errorf("the held index holds %d of %d records after %s", indexed, count, read.Waited)
		case <-tick.C:
		}
	}
}

// newClock is a fake clock that starts at clockAt, or at the proof's first moment.
func (c *memoryProofComponent) newClock() *clocktest.Fake {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if c.clockAt.After(at) {
		at = c.clockAt
	}
	return clocktest.New(at)
}

// keepClock records how far clk has read, for the next newClock.
func (c *memoryProofComponent) keepClock(clk clock.Clock) {
	if now := clk.Now(); now.After(c.clockAt) {
		c.clockAt = now
	}
}

// memoryProofLeaderReads counts the held store's leader reads by route as the
// bridge's read hook sees them (held.ProofBridge.ReadHooks): each request,
// each live record answered and each delete or purge marker answered, whose
// value is empty. A request with neither answer failed, or is still in flight.
type memoryProofLeaderReads struct {
	requests, live, markers, decoded [2]atomic.Int64
}

type memoryProofRouteLeaderReadCounts struct {
	Requests, Live, Markers, Decoded int64
}

type memoryProofLeaderReadCounts struct {
	GitHub memoryProofRouteLeaderReadCounts `json:"github"`
	Slack  memoryProofRouteLeaderReadCounts `json:"slack"`
}

func (r memoryProofLeaderReadCounts) String() string {
	return fmt.Sprintf("github={requests:%d live:%d markers:%d decoded:%d} slack={requests:%d live:%d markers:%d decoded:%d}",
		r.GitHub.Requests, r.GitHub.Live, r.GitHub.Markers, r.GitHub.Decoded,
		r.Slack.Requests, r.Slack.Live, r.Slack.Markers, r.Slack.Decoded)
}

func (r *memoryProofLeaderReads) routeSnapshot(lane int) memoryProofRouteLeaderReadCounts {
	if r == nil {
		return memoryProofRouteLeaderReadCounts{}
	}
	return memoryProofRouteLeaderReadCounts{
		Requests: r.requests[lane].Load(), Live: r.live[lane].Load(),
		Markers: r.markers[lane].Load(), Decoded: r.decoded[lane].Load(),
	}
}

func (r *memoryProofLeaderReads) fixedSnapshot() memoryProofLeaderReadCounts {
	return memoryProofLeaderReadCounts{GitHub: r.routeSnapshot(0), Slack: r.routeSnapshot(1)}
}

func (r *memoryProofLeaderReads) observe(route delivery.Route, point string, encoded uint64) {
	lane := slices.Index(delivery.Routes(), route)
	if lane < 0 {
		return
	}
	switch {
	case point == "request":
		r.requests[lane].Add(1)
	case point == "response" && encoded == 0:
		r.markers[lane].Add(1)
	case point == "response":
		r.live[lane].Add(1)
	case point == "decoded":
		r.decoded[lane].Add(1)
	}
}

func (r *memoryProofLeaderReads) snapshot() map[string]int64 {
	out := map[string]int64{}
	if r == nil {
		return out
	}
	for lane, route := range delivery.Routes() {
		counts := r.routeSnapshot(lane)
		out[string(route)+"/requests"] = counts.Requests
		out[string(route)+"/live"] = counts.Live
		out[string(route)+"/markers"] = counts.Markers
		out[string(route)+"/decoded"] = counts.Decoded
	}
	return out
}

// memoryProofStderr takes every log line the child writes, which the driver
// keeps (memoryProofLog). Each JSON handler writes a record in one Write; the
// lock keeps the records of the child's several loggers apart.
var memoryProofStderr io.Writer = &memoryProofLockedWriter{w: os.Stderr}

type memoryProofLockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *memoryProofLockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

type memoryProofBarrier struct {
	mu      sync.Mutex
	inside  int
	open    bool
	release chan struct{}
}

func memoryProofNewBarrier() *memoryProofBarrier {
	return &memoryProofBarrier{release: make(chan struct{})}
}
func (b *memoryProofBarrier) pass(ctx context.Context) {
	b.mu.Lock()
	b.inside++
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.inside--; b.mu.Unlock() }()
	select {
	case <-ctx.Done():
	case <-b.release:
	}
}
func (b *memoryProofBarrier) count() int { b.mu.Lock(); defer b.mu.Unlock(); return b.inside }
func (b *memoryProofBarrier) unblock() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		b.open = true
		close(b.release)
	}
}

func memoryProofPoint(route delivery.Route, stage admission.Stage) string {
	if stage == admission.Incoming {
		return string(route) + "/incoming"
	}
	return string(route) + "/held"
}

type memoryProofPublisher struct {
	component *memoryProofComponent
	under     processor.Publisher
}

func (p memoryProofPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	if strings.HasPrefix(item.SourceEventID, "00000002-") {
		if gate := p.component.network[item.Source]; gate != nil {
			gate.pass(ctx)
		}
	}
	return p.under.PublishEachWithin(ctx, item, published)
}

func memoryProofRunHelper(role string) error {
	if role != "measure" {
		return fmt.Errorf("unknown role %q", role)
	}
	logger := slog.New(slog.NewJSONHandler(memoryProofStderr, nil))
	// The memory observation's client: a leader read the proxy holds for a sample, and a listing of
	// the full bucket, may take up to memoryProofRefreshReach. The production timing proof uses a
	// client of its own with the production bound (bootProduction).
	client, err := bus.Connect([]string{os.Getenv("ENVOY_MEMORY_PROOF_URL")}, bus.WithName("isolated memory proof"), bus.WithStreamMessageReads(), bus.WithLogger(logger), bus.WithEnvironment(func(string) (string, bool) { return "", false }), bus.WithBucketReadTimeout(memoryProofRefreshReach))
	if err != nil {
		return err
	}
	defer client.Close()
	c := &memoryProofComponent{client: client}
	defer c.shutdown()
	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var cmd memoryProofCommand
		if err := decoder.Decode(&cmd); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		read := memoryProofReading{Operation: cmd.Op}
		var err error
		switch cmd.Op {
		case "calibrate", "omitted-snapshot":
			read, err = c.calibrate(context.Background(), cmd.Count, cmd.Op == "omitted-snapshot")
		case "decode":
			read, err = c.decode(context.Background(), cmd.Shape)
		case "boot":
			err = c.boot(context.Background())
			if err == nil {
				read.Admin = "http://" + c.admin.Addr().String()
			}
		case "status":
			read = c.status(cmd.Point == "detail")
		case "open-read", "open-mapped", "open-network":
			gates := c.reads
			if cmd.Op == "open-mapped" {
				gates = c.mapped
			}
			if cmd.Op == "open-network" {
				gates = c.network
			}
			if cmd.Point == "" {
				for _, gate := range gates {
					gate.unblock()
				}
			} else if gate := gates[cmd.Point]; gate != nil {
				gate.unblock()
			} else {
				err = fmt.Errorf("no barrier %q", cmd.Point)
			}
		case "resume":
			for _, route := range delivery.Routes() {
				processor.MaterializationAdmissionForTest(c.p).Gate(route, admission.Held).Resume()
			}
		case "advance":
			if c.clock == nil {
				err = errors.New("the running processor reads the real clock, which no command moves")
				break
			}
			c.clock.Set(c.clock.Now().Add(time.Duration(cmd.Count) * time.Second))
		case "stop":
			err = c.shutdown()
		case "churn":
			read, err = c.churn(context.Background(), cmd.Count, cmd.Point)
		case "all-due":
			read, err = c.allDue(context.Background(), cmd.Count)
		case "boot-production":
			err = c.bootProduction(context.Background(), cmd.Point)
		case "await-indexed":
			read, err = c.awaitIndexed(context.Background(), cmd.Count)
			read.Cost = c.costSinceMark()
		case "await-scan-end":
			read, err = c.awaitScanEnd(context.Background())
			read.Cost = c.costSinceMark()
		case "refresh-start":
			if c.p == nil {
				err = errors.New("refresh occupancy needs a running processor")
				break
			}
			c.orderMu.Lock()
			keys := map[string]bool{}
			for key := range strings.SplitSeq(cmd.Point, ",") {
				keys[key] = true
			}
			barrier := newMemoryProofRefreshBarrier(keys)
			barrier.onProbeDone = func(ctx context.Context, route delivery.Route) {
				if armErr := memoryProofWireRoute(ctx, "hold", route); armErr != nil {
					barrier.mu.Lock()
					barrier.armErr = errors.Join(barrier.armErr, armErr)
					barrier.mu.Unlock()
				}
			}
			c.refresh = barrier
			c.orderMu.Unlock()
			for range 2 {
				c.refreshClock.permits <- struct{}{}
			}
		case "refresh-sample":
			if c.refresh == nil {
				err = errors.New("refresh barriers not installed")
				break
			}
			var sample memoryProofRefreshStage
			sample, err = c.refresh.sample(context.Background(), cmd.Point, false)
			read.RefreshStages = []memoryProofRefreshStage{sample}
		case "refresh-open":
			if cmd.Point == "request" {
				err = memoryProofWire(context.Background(), "release", false)
			} else if c.refresh != nil {
				c.refresh.open(cmd.Point)
			}
		default:
			err = fmt.Errorf("unknown command %q", cmd.Op)
		}
		if err != nil {
			read.Error = err.Error()
		}
		memoryProofMemory(&read)
		c.peak = memoryProofLarger(c.peak, read)
		read = memoryProofLarger(read, c.peak)
		read.Running = c.p != nil
		if err := encoder.Encode(read); err != nil {
			return err
		}
	}
}

func (c *memoryProofComponent) calibrate(ctx context.Context, count int, omitted bool) (memoryProofReading, error) {
	read := memoryProofReading{Count: count}
	// A previous calibration may have grown response maps and request caches.
	// This fresh client has never constructed or exercised a refresh pool.
	client, err := bus.Connect([]string{os.Getenv("ENVOY_MEMORY_PROOF_URL")}, bus.WithName("fresh held calibration"), bus.WithStreamMessageReads(),
		bus.WithLogger(slog.New(slog.NewJSONHandler(io.Discard, nil))), bus.WithEnvironment(func(string) (string, bool) { return "", false }), bus.WithBucketReadTimeout(memoryProofRefreshReach))
	if err != nil {
		return read, err
	}
	defer client.Close()
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		return read, err
	}
	state, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeStateBucket)
	if err != nil {
		return read, err
	}
	clk := c.newClock()
	defer c.keepClock(clk)
	l, err := lease.New(lease.Config{State: state, Name: held.LeaseName, Holder: "memory-proof-calibration", Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		return read, err
	}
	registry := metrics.New()
	if err := memoryProofAccess.WarmClient(ctx, kv); err != nil {
		return read, err
	}
	for range 2 {
		if err := memoryProofAccess.Warm(ctx, kv); err != nil {
			return read, err
		}
	}
	reports := newMemoryProofReportStorage(3, 0)
	read.RefreshStages = reports.Stages[:0]
	defer func() { runtime.KeepAlive(reports) }()
	read.Baseline = memoryProofHeap()
	store, err := held.Open(kv, clk)
	if err != nil {
		return read, err
	}
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Metrics: registry, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Publish: func(context.Context, delivery.Delivery) error { return bus.ErrRefused }})
	if err != nil {
		return read, err
	}
	var readMu sync.Mutex
	memoryProofAccess.AfterDecode(store, func(encoded, materialized uint64) {
		readMu.Lock()
		defer readMu.Unlock()
		read.Decodes++
		read.Encoded, read.Materialized = max(read.Encoded, encoded), max(read.Materialized, materialized)
	})
	running, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- timer.Run(running) }()
	for len(clk.Armed()) < 6 {
		select {
		case err := <-done:
			stop()
			return read, fmt.Errorf("timer ended before both pools and refreshers armed: %v", err)
		case <-ctx.Done():
			stop()
			<-done
			return read, ctx.Err()
		default:
			runtime.Gosched()
		}
	}
	barriers := newMemoryProofRefreshBarrier(nil)
	barriers.onProbeDone = func(ctx context.Context, route delivery.Route) {
		if armErr := memoryProofWireRoute(ctx, "hold", route); armErr != nil {
			barriers.mu.Lock()
			barriers.armErr = errors.Join(barriers.armErr, armErr)
			barriers.mu.Unlock()
		}
	}
	restore := memoryProofAccess.ReadHooks(store, barriers.observe)
	refreshDone := make(chan error, 1)
	go func() { refreshDone <- memoryProofAccess.Refresh(ctx, store) }()
	var refreshErr error
	for _, stage := range []string{"request", "response", "decoded"} {
		sample, sampleErr := barriers.sample(ctx, stage, false)
		refreshErr = errors.Join(refreshErr, sampleErr)
		read.RefreshStages = append(read.RefreshStages, sample)
		layout := memoryProofAccess.Layout(store, timer)
		live := int64(sample.Heap) - read.Baseline
		readMu.Lock()
		encoded, materialized := read.Encoded, read.Materialized
		readMu.Unlock()
		bound := layout.RefreshBound(encoded, materialized)
		read.RefreshBound = max(read.RefreshBound, bound)
		read.RefreshExcess = max(read.RefreshExcess, live-int64(bound))
		memoryProofMemory(&read)
		if stage == "request" {
			refreshErr = errors.Join(refreshErr, memoryProofWire(ctx, "release", false))
		} else {
			barriers.open(stage)
		}
	}
	refreshErr = errors.Join(refreshErr, <-refreshDone)
	restore()
	if refreshErr != nil {
		stop()
		<-done
		return read, refreshErr
	}
	memoryProofAccess.AfterDecode(store, nil)
	// The fault has no layout term. Sorting forces its >=96N bytes live;
	// aggregate heap and cross-population slope must detect it unaided.
	var snapshot [][96]byte
	if omitted {
		snapshot = make([][96]byte, count)
		for i := range snapshot {
			snapshot[i][0] = byte(i)
			snapshot[i][95] = byte(i >> 8)
		}
		sort.Slice(snapshot, func(i, j int) bool { return bytes.Compare(snapshot[i][:], snapshot[j][:]) < 0 })
		read.SnapshotBytes = uint64(len(snapshot)) * 96
	}
	read.Retained = memoryProofHeap() - read.Baseline
	read.Layout = memoryProofAccess.Layout(store, timer)
	runtime.KeepAlive(snapshot)
	runtime.KeepAlive(store)
	runtime.KeepAlive(timer)
	runtime.KeepAlive(registry)
	stop()
	if err := <-done; err != nil {
		return read, err
	}
	measured := memoryProofAccess.AllocationMeasurements(store)
	for _, term := range read.Layout.Terms {
		kind := "conservative fixed upper bound"
		if _, ok := measured[term.Name]; ok {
			kind = "measured actual-type allocation at observed capacity"
		}
		if term.Bytes == 0 {
			kind = "absent by layout; aggregate measurement checks omissions"
		}
		read.Terms = append(read.Terms, memoryProofTerm{Name: term.Name, Derived: term.Bytes, Measured: measured[term.Name], Kind: kind})
	}
	return read, nil
}

func (c *memoryProofComponent) boot(ctx context.Context) error {
	if c.p != nil {
		return errors.New("processor already running")
	}
	c.clock = c.newClock()
	c.refreshClock = newMaterializationRefreshClock(c.clock)
	c.refresh = nil
	c.reads, c.mapped, c.network = map[string]*memoryProofBarrier{}, map[string]*memoryProofBarrier{}, map[string]*memoryProofBarrier{}
	c.first = [2]string{}
	for point := range materializationLimits() {
		key := memoryProofPoint(point.route, point.stage)
		c.reads[key], c.mapped[key] = memoryProofNewBarrier(), memoryProofNewBarrier()
	}
	for _, route := range delivery.Routes() {
		c.network[string(route)] = memoryProofNewBarrier()
	}
	logger := logging.NewWithWriter("memory-proof", memoryProofStderr)
	c.registry = metrics.New()
	p, err := processor.New(processor.Config{Bus: c.client, Publisher: memoryProofPublisher{c, ghrename.Publishing(c.client, ghrename.Renames{}, logger)}, Hooks: proctest.HookList(), Holder: "memory-proof", Clock: c.refreshClock, Logger: logger, Metrics: c.registry})
	if err != nil {
		return err
	}
	c.p = p
	reads := &memoryProofLeaderReads{}
	c.leaderReads = reads
	c.restoreHooks = memoryProofAccess.ReadHooks(processor.HeldStoreForTest(c.p), func(ctx context.Context, read uint64, route delivery.Route, key, point string, encoded uint64) {
		reads.observe(route, point, encoded)
		c.orderMu.Lock()
		barriers := c.refresh
		c.orderMu.Unlock()
		if barriers != nil {
			barriers.observe(ctx, read, route, key, point, encoded)
		}
	})
	for lane, route := range delivery.Routes() {
		gate := processor.MaterializationAdmissionForTest(c.p).Gate(route, admission.Held)
		gate.Pause()
		gate.SetObservers(nil, func(key string, _ int) {
			c.orderMu.Lock()
			defer c.orderMu.Unlock()
			if c.first[lane] == "" {
				c.first[lane] = key
			}
		})
	}
	processor.SetMaterializationHooksForTest(c.p, func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
		c.reads[memoryProofPoint(d.Route, stage)].pass(ctx)
	}, func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
		c.mapped[memoryProofPoint(d.Route, stage)].pass(ctx)
	})
	c.admin = admin.NewServer("127.0.0.1:0", c.p)
	if err := c.admin.Open(); err != nil {
		return errors.Join(err, c.shutdown())
	}
	return c.start(ctx)
}

// start runs the processor c holds until shutdown, and returns once it has started. A processor
// that ends before it starts, or a ctx that ends first, is shut down here with what its boot opened,
// so a failed boot leaves nothing running and no processor for the next boot to refuse.
func (c *memoryProofComponent) start(ctx context.Context) error {
	running, stop := context.WithCancel(ctx)
	c.stop, c.done = stop, make(chan error, 1)
	go func() { c.done <- c.p.Run(running) }()
	select {
	case <-c.p.Started():
		return nil
	case err := <-c.done:
		stop()
		c.stop, c.done = nil, nil
		return errors.Join(fmt.Errorf("processor before start: %v", err), c.shutdown())
	case <-ctx.Done():
		return errors.Join(ctx.Err(), c.shutdown())
	}
}

// shutdown stops the processor c holds and frees what its boot opened, whatever of it fails: it
// releases the refresh barriers and the wire's held requests, cancels the processor's run and
// joins it, stops its admin server within bus.RequestTimeout, which waits for the admin requests
// the run's join leaves running, takes its held store off the read hook and closes the client a
// production boot opened. An admin server that does not stop leaves the hook on the store, since a
// request of it may still read through the hook, and its failure is returned. It returns every
// failure joined, and nil at once when no processor is held.
func (c *memoryProofComponent) shutdown() error {
	if c.p == nil {
		return nil
	}
	var err error
	if c.stop != nil {
		if c.refresh != nil {
			c.refresh.open("response")
			c.refresh.open("decoded")
			err = memoryProofWire(context.Background(), "release", false)
		}
		c.stop()
		err = errors.Join(err, <-c.done)
		c.stop, c.done = nil, nil
	}
	var adminErr error
	if c.admin != nil {
		stopping, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
		adminErr = c.admin.Stop(stopping)
		cancel()
	}
	if adminErr != nil {
		err = errors.Join(err, fmt.Errorf("stop the admin server: %w; its requests may still read the held store, which keeps the read hook", adminErr))
	} else if c.restoreHooks != nil {
		c.restoreHooks()
	}
	if c.clock != nil {
		c.keepClock(c.clock)
	} else {
		c.keepClock(clock.Real())
	}
	if c.own != nil {
		c.own.Close()
	}
	c.p, c.admin, c.own, c.cost, c.restoreHooks = nil, nil, nil, nil, nil
	return err
}

// status is the child's reading of its running processor and its barriers.
// detail adds each route's due held records (Due), a walk of the whole due
// heap under the store's lock that a polled reading leaves out.
func (c *memoryProofComponent) status(detail bool) memoryProofReading {
	r := memoryProofReading{Reads: map[string]int{}, Mapped: map[string]int{}, Network: map[string]int{}, Waiting: map[string]int{}, Processed: map[string]int64{}, Admitted: map[string]int{}}
	for key, gate := range c.reads {
		r.Reads[key] = gate.count()
	}
	for key, gate := range c.mapped {
		r.Mapped[key] = gate.count()
	}
	for key, gate := range c.network {
		r.Network[key] = gate.count()
	}
	if c.p != nil {
		r.Count = memoryProofAccess.Entries(processor.HeldStoreForTest(c.p))
		r.Layout = memoryProofAccess.Layout(processor.HeldStoreForTest(c.p), processor.HeldTimerForTest(c.p))
		for point := range materializationLimits() {
			gate := processor.MaterializationAdmissionForTest(c.p).Gate(point.route, point.stage)
			r.Waiting[memoryProofPoint(point.route, point.stage)] = gate.Waiting()
			r.Admitted[memoryProofPoint(point.route, point.stage)] = gate.Active()
		}
		if detail {
			r.Due = map[string]int{}
			for _, route := range delivery.Routes() {
				r.Due[string(route)] = len(processor.HeldTimerForTest(c.p).Waiting(route))
			}
		}
		if c.clock != nil {
			r.Clock = c.clock.Now()
			r.Armed = memoryProofArmed(r.Clock, c.clock.Armed())
		}
	}
	c.orderMu.Lock()
	r.FirstKeys = c.first
	c.orderMu.Unlock()
	if c.registry != nil {
		for _, route := range delivery.Routes() {
			r.Processed[string(route)] = intaketest.Count(c.registry, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed})
		}
		memoryProofMetrics(&r, c.registry)
	}
	r.LeaderReads = c.leaderReads.snapshot()
	memoryProofMemory(&r)
	return r
}

// memoryProofMetrics reads a processor's registry into r: every outcome it
// acknowledged deliveries with, its held index's records, the writes a full
// store refused and the CI lane's gaps.
func memoryProofMetrics(r *memoryProofReading, registry *metrics.Registry) {
	r.Outcomes = memoryProofSeries(registry, processor.ProcessedMetric)
	r.Indexed = memoryProofSeries(registry, held.HeldMetric)
	r.StoreFull = memoryProofSeries(registry, processor.StoreFullMetric)
	r.Gaps = memoryProofSeries(registry, pending.GapsMetric)
}

// memoryProofSeries is each series of the metric name in registry by its label
// values in order ("github/processed"), with its value.
func memoryProofSeries(registry *metrics.Registry, name string) map[string]int64 {
	out := map[string]int64{}
	for line := range strings.Lines(string(registry.Text(name))) {
		line = strings.TrimSpace(line)
		series, value, ok := strings.Cut(line, " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			continue
		}
		var labels []string
		if open := strings.IndexByte(series, '{'); open >= 0 {
			for _, pair := range strings.Split(strings.TrimSuffix(series[open+1:], "}"), ",") {
				_, quoted, _ := strings.Cut(pair, "=")
				label, err := strconv.Unquote(quoted)
				if err != nil {
					label = quoted
				}
				labels = append(labels, label)
			}
		}
		out[strings.Join(labels, "/")] += n
	}
	return out
}

// memoryProofArmed is the fake clock's pending deadlines, earliest first, each
// as its offset from now with how many wait there ("+1s x15").
func memoryProofArmed(now time.Time, armed []time.Time) []string {
	var out []string
	for i := 0; i < len(armed); {
		j := i
		for j < len(armed) && armed[j].Equal(armed[i]) {
			j++
		}
		offset := armed[i].Sub(now).String()
		if !armed[i].Before(now) {
			offset = "+" + offset
		}
		out = append(out, fmt.Sprintf("%s x%d", offset, j-i))
		i = j
	}
	return out
}

type memoryProofCheckpointKey struct{}

func (c *memoryProofComponent) decode(ctx context.Context, shape memoryProofShape) (memoryProofReading, error) {
	read := memoryProofReading{Shape: shape, Decode: map[string]uint64{}}
	// Unlike the running processors' lines, this one's stay out of stderr: a
	// line written inside the no-GC interval would add its encoding to the
	// TotalAlloc each decode peak is measured by. Its failures come back as
	// the operation's error.
	logger := logging.NewWithWriter("decode-memory-proof", io.Discard)
	p, err := processor.New(processor.Config{Bus: c.client, Publisher: ghrename.Publishing(c.client, ghrename.Renames{}, logger), Hooks: proctest.HookList(), Holder: "decode-memory-proof", Logger: logger, Metrics: metrics.New()})
	if err != nil {
		return read, err
	}
	processor.SetMaterializationHooksForTest(p, nil, func(ctx context.Context, _ admission.Stage, _ delivery.Delivery) {
		ctx.Value(memoryProofCheckpointKey{}).(func())()
	})
	limiter := processor.MaterializationAdmissionForTest(p)
	type stage struct {
		name    string
		gate    *admission.Gate
		code    admission.Stage
		pending bool
	}
	stages := []stage{
		{memoryProofPoint(shape.Route, admission.Incoming), limiter.Gate(shape.Route, admission.Incoming), admission.Incoming, false},
		{memoryProofPoint(shape.Route, admission.Held), limiter.Gate(shape.Route, admission.Held), admission.Held, false},
	}
	if shape.Route == delivery.GitHub && cilane.IsKind(shape.Event) {
		stages = append(stages, stage{"github/pending-ci", admission.NewGate(1), admission.Incoming, true})
	}
	for _, stage := range stages {
		// Fetch separate inputs before the no-GC interval, then charge their
		// complete retained backing arrays, including page rounding.
		raw := make([][]byte, stage.gate.Limit())
		rawBytes := uint64(0)
		for i := range raw {
			data, err := json.Marshal(shape)
			if err != nil {
				return read, err
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, os.Getenv("ENVOY_MEMORY_PROOF_GENERATOR"), bytes.NewReader(data))
			if err != nil {
				return read, err
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				return read, err
			}
			raw[i], err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return read, err
			}
			if response.StatusCode != http.StatusOK || len(raw[i]) != shape.Size {
				return read, fmt.Errorf("generator status=%d length=%d want=%d", response.StatusCode, len(raw[i]), shape.Size)
			}
			rawBytes += (uint64(cap(raw[i])) + 8191) &^ 8191
		}
		memoryProofHeap()
		oldGC := debug.SetGCPercent(-1)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		mapped, mapRelease := make(chan struct{}, len(raw)), make(chan struct{})
		finished, release := make(chan error, len(raw)), make(chan struct{})
		var workers sync.WaitGroup
		for i := range raw {
			workers.Go(func() {
				free, err := stage.gate.Acquire(ctx, time.Time{}, strconv.Itoa(i))
				if err != nil {
					mapped <- struct{}{}
					finished <- err
					return
				}
				defer free()
				processing, cancel := context.WithCancel(ctx)
				defer cancel()
				arrived := false
				checkpoint := func() {
					if arrived {
						return
					}
					arrived = true
					mapped <- struct{}{}
					<-mapRelease
					cancel() // stop real publication, never fake its acknowledgement
				}
				processing = context.WithValue(processing, memoryProofCheckpointKey{}, checkpoint)
				body := raw[i]
				var projected contracts.Envelope
				var encodedEnvelope []byte
				if stage.pending {
					projected, err = cilane.Envelope(shape.Event, memoryProofID(3, i), body)
					if errors.Is(err, cilane.ErrUnprojectable) {
						err = nil
					} else if err == nil {
						encodedEnvelope, err = json.Marshal(projected)
					}
				} else {
					d := intaketest.Delivery(shape.Route, memoryProofID(3, i), body)
					d.Event = shape.Event
					visited := 0
					joined, mapErr := processor.MapForMemoryProof(processing, p, d, stage.code, free, func(o contracts.CIObservation) error {
						visited++
						runtime.KeepAlive(o)
						return nil
					})
					// Once the actual mapping hook was reached, cancellation
					// deliberately prevents publication/validation succeeding.
					// A decoder failure before that hook remains a test error.
					if !arrived {
						err = mapErr
					}
					if shape.Kind == "PR array" {
						expected := bytes.Count(body, []byte(`{"number":0}`))
						if shape.Event == "workflow_run" && joined != 2*expected-1 {
							err = fmt.Errorf("joined %d bytes for %d workflow PR entries", joined, expected)
						}
						if shape.Event != "workflow_run" && visited != expected {
							err = fmt.Errorf("visited %d of %d required PR entries", visited, expected)
						}
					}
				}
				checkpoint() // a legitimate early mapper gate still retains decoded input
				finished <- err
				<-release
				runtime.KeepAlive(body)
				runtime.KeepAlive(projected)
				runtime.KeepAlive(encodedEnvelope)
			})
		}
		for range raw {
			<-mapped
		}
		active := stage.gate.Active()
		memoryProofMemory(&read)
		close(mapRelease)
		var decodeErr error
		for range raw {
			decodeErr = errors.Join(decodeErr, <-finished)
		}
		runtime.ReadMemStats(&after)
		memoryProofMemory(&read)
		close(release)
		workers.Wait()
		debug.SetGCPercent(oldGC)
		if active != stage.gate.Limit() {
			return read, fmt.Errorf("%s actual mapping-hook occupancy=%d want=%d", stage.name, active, stage.gate.Limit())
		}
		peak := rawBytes + after.TotalAlloc - before.TotalAlloc
		read.Decode[stage.name] = peak
		if shape.Kind == "unused" {
			bound := uint64(len(raw)) * (4*uint64(shape.Size) + (1 << 20))
			if peak > bound {
				return read, fmt.Errorf("unused-container raw+decode/map=%d exceeds 4B+1MiB per admitted slot=%d", peak, bound)
			}
		}
		if decodeErr != nil {
			return read, decodeErr
		}
	}
	return read, nil
}

func memoryProofVerifyListing(t *testing.T, rig *proctest.Rig, base string, want int) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/admin/held", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	decoder := json.NewDecoder(response.Body)
	token, err := decoder.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('['), token)
	count := 0
	for decoder.More() {
		var got held.Record
		require.NoError(t, decoder.Decode(&got))
		key := held.Key(intaketest.Identity(t, got.Delivery.Route, got.Delivery.SenderID, got.Delivery.Digest))
		entry, err := kv.Get(key)
		require.NoError(t, err)
		var stored held.Record
		require.NoError(t, gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&stored))
		require.Equal(t, stored.Reason, got.Reason, "reason at %s", key)
		require.Equal(t, stored.Tries, got.Tries, "tries at %s", key)
		require.True(t, stored.NextTry.Equal(got.NextTry), "next_try at %s", key)
		storedDelivery, listedDelivery := stored.Delivery, got.Delivery
		require.True(t, storedDelivery.Received.Equal(listedDelivery.Received), "received at %s", key)
		storedDelivery.Received, listedDelivery.Received = time.Time{}, time.Time{}
		require.True(t, reflect.DeepEqual(storedDelivery, listedDelivery), "every delivery field at %s: stored=%+v listed=%+v", key, storedDelivery, listedDelivery)
		count++
	}
	token, err = decoder.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim(']'), token)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	require.Equal(t, want, count, "complete streamed listing")
}

func memoryProofStoredCount(t *testing.T, rig *proctest.Rig) int {
	t.Helper()
	// STREAM state can include delete markers; independent live enumeration
	// uses the production streaming walker, never an in-process slice.
	count := 0
	client, err := bus.Connect([]string{rig.URL}, bus.WithName("memory proof driver count"), bus.WithStreamMessageReads())
	require.NoError(t, err)
	defer client.Close()
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	require.NoError(t, err)
	state, err := kv.ReadStreamState(t.Context())
	require.NoError(t, err)
	for _, route := range delivery.Routes() {
		require.NoError(t, kv.VisitStoredKeys(t.Context(), string(route)+".>", state.LastSeq, func(key string) error {
			_, err := kv.GetFromLeader(t.Context(), key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				return nil
			}
			if err == nil {
				count++
			}
			return err
		}))
	}
	return count
}

func memoryProofPut(t *testing.T, rig *proctest.Rig, r held.Record, body []byte) {
	t.Helper()
	if r.Delivery.Object != "" {
		objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
		require.NoError(t, err)
		_, err = objects.PutBytes(r.Delivery.Object, body)
		require.NoError(t, err)
	}
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	_, err = kv.Put(held.Key(intaketest.Identity(t, r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)), memoryProofEncode(t, r))
	require.NoError(t, err)
}

// These are the processor's existing mapped workload bodies: GitHub maps to
// two envelopes and the CI lane, Slack to one envelope, each padded by a field
// no mapper reads. Every generated byte is built here in the driver.
func memoryProofWorkBody(t *testing.T, route delivery.Route, id string, size int) (string, []byte) {
	t.Helper()
	if route == delivery.Slack {
		return "event_callback", materializationBody(t, route, id, size)
	}
	return twoEnvelopesEvent, materializationBody(t, route, id, size)
}

func memoryProofSend(t *testing.T, rig *proctest.Rig, route delivery.Route, id string, size int) {
	t.Helper()
	event, body := memoryProofWorkBody(t, route, id, size)
	d := memoryProofRecord(route, id, event, body, time.Time{}).Delivery
	// Message validates the full body even for object-backed deliveries.
	d.Body = body
	if d.Object != "" {
		objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
		require.NoError(t, err)
		_, err = objects.PutBytes(d.Object, body)
		require.NoError(t, err)
	}
	msg, err := d.Message()
	require.NoError(t, err)
	_, err = rig.JS.PublishMsg(msg, nats.Context(t.Context()))
	require.NoError(t, err)
}

// Each wait of the proof has a bound of its own, never past testwait's give-up
// moment, so a phase that stalls fails with its last reading and the driver's
// reading of the stores, and the later subtests keep their share of the test
// binary's timeout. The pace is testwait's.
const (
	memoryProofWaitBound = 10 * time.Minute
	memoryProofWaitPace  = 10 * time.Millisecond
	// memoryProofRefreshReach bounds a refresh sample's wait for both route
	// limits together, including listing before the first reads.
	memoryProofRefreshReach = 10 * time.Minute
)

// memoryProofUntil waits until read holds and returns what it read then. Once
// memoryProofWaitBound has passed it fails t with what it waited for, the last
// value read and child.diagnose. read takes the wait's end, the bound of a
// command it sends the child.
func memoryProofUntil[T any](t *testing.T, child *memoryProofChild, what string, read func(end time.Time) (T, bool)) T {
	t.Helper()
	began := time.Now()
	end := began.Add(memoryProofWaitBound)
	if giveUp, bounded := testwait.GiveUpAt(t); bounded && giveUp.Before(end) {
		end = giveUp
	}
	for {
		value, holds := read(end)
		if holds {
			return value
		}
		if !time.Now().Before(end) {
			t.Fatalf("memory proof: gave up waiting for %s after %s; last read: %s\n%s", what, time.Since(began).Round(time.Second), memoryProofJSON(value), child.diagnose(t))
		}
		time.Sleep(memoryProofWaitPace)
	}
}

// memoryProofAwait polls the child's status until ok holds (memoryProofUntil). Each status reply
// is due by the wait's end, and testwait.CleanupShare past it for a poll that began just before
// that end: a status a running child does not answer by then fails the wait as a hung child.
func memoryProofAwait(t *testing.T, child *memoryProofChild, what string, ok func(memoryProofReading) bool) memoryProofReading {
	t.Helper()
	return memoryProofUntil(t, child, what, func(end time.Time) (memoryProofReading, bool) {
		read := child.askBy(t, memoryProofCommand{Op: "status"}, end.Add(testwait.CleanupShare))
		return read, ok(read)
	})
}

// memoryProofHeldKey is one delivery a phase holds or sends, whose held record,
// if the bucket holds one, diagnose reads.
type memoryProofHeldKey struct {
	route delivery.Route
	id    string
}

// diagnose is what a wait that gave up reports beside its last reading: the
// child's detailed status (memoryProofComponent.status), due within
// testwait.CleanupShare, then the driver's own reading of the stores outside
// the measured child: each route durable's and the pending durable's state,
// each intake stream's size and limits, the held bucket's live keys by route,
// and each held record of the running phase's deliveries
// (memoryProofChild.phase) with its tries and its next try on the child's
// clock. A status the child does not give is reported in its place; the
// child's stderr is its watch's to print.
func (c *memoryProofChild) diagnose(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	var status, reply memoryProofReading
	if err := c.exchange(memoryProofCommand{Op: "status", Point: "detail"}, &reply, time.Now().Add(testwait.CleanupShare)); err != nil {
		fmt.Fprintf(&b, "child status: none: %v", err)
	} else {
		status = reply
		fmt.Fprintf(&b, "child status: %s", memoryProofJSON(status))
	}
	for _, durable := range []struct{ stream, name string }{
		{bus.IntakeDeliveriesStream, delivery.Durable(delivery.GitHub)},
		{bus.IntakeDeliveriesStream, delivery.Durable(delivery.Slack)},
		{bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable},
	} {
		info, err := c.rig.JS.ConsumerInfo(durable.stream, durable.name)
		if err != nil {
			fmt.Fprintf(&b, "\ndurable %s: %v", durable.name, err)
			continue
		}
		fmt.Fprintf(&b, "\ndurable %s: pending=%d ack_pending=%d redelivered=%d waiting=%d delivered=%d ack_floor=%d",
			durable.name, info.NumPending, info.NumAckPending, info.NumRedelivered, info.NumWaiting, info.Delivered.Stream, info.AckFloor.Stream)
	}
	for _, stream := range []string{bus.IntakeDeliveriesStream, bus.IntakeCIPendingStream, bus.CIEventsStream, bus.Stream, "KV_" + bus.IntakeHeldBucket} {
		info, err := c.rig.JS.StreamInfo(stream)
		if err != nil {
			fmt.Fprintf(&b, "\nstream %s: %v", stream, err)
			continue
		}
		fmt.Fprintf(&b, "\nstream %s: messages=%d bytes=%d max_msgs=%d max_bytes=%d", stream, info.State.Msgs, info.State.Bytes, info.Config.MaxMsgs, info.Config.MaxBytes)
	}
	kv, err := c.rig.JS.KeyValue(bus.IntakeHeldBucket)
	if err != nil {
		fmt.Fprintf(&b, "\nheld bucket: %v", err)
		return b.String()
	}
	fmt.Fprintf(&b, "\nheld bucket live keys by route: %s", memoryProofLiveKeys(t, kv))
	groups := map[string]int{}
	var named []string
	for _, key := range c.phase {
		entry, err := kv.Get(string(key.route) + "." + bus.SenderToken(key.id))
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		var r held.Record
		if err == nil {
			err = gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&r)
		}
		if err != nil {
			groups[fmt.Sprintf("%s round %s: %v", key.route, key.id[:8], err)]++
			continue
		}
		next := r.NextTry.UTC().Format(time.RFC3339Nano)
		if !status.Clock.IsZero() {
			next = r.NextTry.Sub(status.Clock).String() + " from the child's clock"
		}
		groups[fmt.Sprintf("%s round %s reason=%s tries=%d next try %s object=%t", key.route, key.id[:8], r.Reason, r.Tries, next, r.Delivery.Object != "")]++
		if len(named) < 20 {
			named = append(named, fmt.Sprintf("%s %s revision=%d", key.route, key.id, entry.Revision()))
		}
	}
	fmt.Fprintf(&b, "\nheld records of the phase's %d deliveries: %v; first held: %v", len(c.phase), groups, named)
	return b.String()
}

// memoryProofLiveKeys counts the held bucket's keys that hold a value, by route,
// from one watch of their headers, within a minute.
func memoryProofLiveKeys(t *testing.T, kv nats.KeyValue) string {
	t.Helper()
	listing, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	watcher, err := kv.WatchAll(nats.IgnoreDeletes(), nats.MetaOnly(), nats.Context(listing))
	if err != nil {
		return err.Error()
	}
	defer func() { _ = watcher.Stop() }()
	live := map[string]int{}
	for {
		select {
		case entry := <-watcher.Updates():
			if entry == nil {
				return fmt.Sprint(live)
			}
			route, _, _ := strings.Cut(entry.Key(), ".")
			live[route]++
		case <-listing.Done():
			return fmt.Sprintf("%v (cut short: %v)", live, listing.Err())
		}
	}
}

// memoryProofPeerWrites runs the held timer as production runs it (bootProduction) over the full
// bucket on the processor's CPUs. Once its startup scan has indexed every stored record, it waits
// for a periodic scan to read the GitHub route's last key, so the scan's listing has passed every
// other key. This driver, another process, then writes a new held record due now whose key sorts
// just before that last key, and moves the next try of the stored record whose key sorts second
// last to now: the scan that passed them misses both, and only a later scan finds them. The timer
// reads the set of held records again at least once a minute, so that such a record is in its
// queue within one minute of its due time: each must be started, and leave the bucket with its
// successful publication, within that minute while the workers are free. It also logs the boot,
// the startup scan, and the periodic scan's span from its first key to its last, and what the
// leader reads of each cost: their count, wire and decode time, and the CPU time spent
// (memoryProofCostReading).
func memoryProofPeerWrites(t *testing.T, rig *proctest.Rig, child *memoryProofChild, population int) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	// The full bucket holds no further record: three of the keys the occupancy purges later make
	// room for the other process's write.
	stored := population - 3
	for i := stored; i < population; i++ {
		require.NoError(t, kv.Purge("github."+bus.SenderToken(memoryProofID(0, i))))
	}
	first, moved, last := memoryProofScanKeys(stored)
	booting := time.Now()
	started := child.ask(t, memoryProofCommand{Op: "boot-production", Point: first + "," + last})
	boot := time.Since(booting)
	indexed := child.ask(t, memoryProofCommand{Op: "await-indexed", Count: stored})
	t.Logf("production boot: %s until the processor started, %s more until its startup scan indexed %d records; on %d CPUs (GOMAXPROCS %d), child CPU %s",
		boot, indexed.Waited, indexed.Count, indexed.CPUs, indexed.Processors, indexed.CPU-started.CPU)
	t.Logf("production startup cost, from the boot to the startup scan's last indexed record: %s", memoryProofJSON(indexed.Cost))
	memoryProofLogScanAttribution(t, "startup", indexed.Cost)
	if indexed.Error != "" {
		return
	}
	scan := child.ask(t, memoryProofCommand{Op: "await-scan-end"})
	t.Logf("production periodic scan: read the GitHub route's last key %s after the startup scan ended, %s after the same scan read its first key; child CPU %s since the startup scan ended",
		scan.Waited, scan.ScanSpan, scan.CPU-indexed.CPU)
	t.Logf("production serving scan cost, from the startup scan's end to the periodic scan's read of its last key: %s", memoryProofJSON(scan.Cost))
	memoryProofLogScanAttribution(t, "periodic", scan.Cost)
	if scan.Error != "" {
		return
	}
	event, body := memoryProofSmallest(t)
	due := time.Now()
	peer := memoryProofRecord(delivery.GitHub, memoryProofPeerID(last), event, body, due)
	peerKey := held.Key(intaketest.Identity(t, peer.Delivery.Route, peer.Delivery.SenderID, peer.Delivery.Digest))
	memoryProofPut(t, rig, peer, body)
	entry, err := kv.Get(moved)
	require.NoError(t, err)
	var record held.Record
	require.NoError(t, gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&record))
	record.NextTry = due
	_, err = kv.Update(moved, memoryProofEncode(t, record), entry.Revision())
	require.NoError(t, err)
	keys := []string{peerKey, moved}
	t.Cleanup(func() {
		// The later subtests count the fill's population without a record this one left.
		for _, key := range keys {
			if _, err := kv.Get(key); err == nil {
				require.NoError(t, kv.Purge(key))
			}
		}
	})
	gone := map[string]time.Duration{}
	for len(gone) < len(keys) && time.Since(due) < memoryProofWaitBound {
		for _, key := range keys {
			if _, ok := gone[key]; ok {
				continue
			}
			if _, err := kv.Get(key); errors.Is(err, nats.ErrKeyNotFound) {
				gone[key] = time.Since(due)
			} else {
				require.NoError(t, err)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	final := child.ask(t, memoryProofCommand{Op: "status"})
	t.Logf("production peer writes: written %s, published after due: %v; child CPU %s since the scan ended; leader reads %v",
		due.UTC().Format(time.RFC3339Nano), gone, final.CPU-scan.CPU, final.LeaderReads)
	for _, key := range keys {
		took, ok := gone[key]
		switch {
		case !ok:
			t.Errorf("%s, due at %s, was still held %s later: the timer did not queue it within the minute after its due time", key, due.UTC().Format(time.RFC3339Nano), memoryProofWaitBound)
		case took > time.Minute:
			t.Errorf("%s left the bucket %s after its due time, more than the minute within which the timer queues a record another process wrote", key, took)
		}
	}
}

// memoryProofPurgePhase removes what a failed phase left for the subtests after it: each held
// record of the phase that is still stored, and the deliveries, pending CI copies and bodies that
// the phase sent and no processor finished. Purging a record frees its bytes; an absent key is left
// alone, since a purge marker of its own would take room in the full bucket. The fill holds no
// delivery, pending copy or body, so the purged streams hold the phase's work alone.
func memoryProofPurgePhase(t *testing.T, rig *proctest.Rig, child *memoryProofChild) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	purged := 0
	for _, key := range child.phase {
		name := string(key.route) + "." + bus.SenderToken(key.id)
		if _, err := kv.Get(name); errors.Is(err, nats.ErrKeyNotFound) {
			continue
		} else {
			require.NoError(t, err)
		}
		require.NoError(t, kv.Purge(name))
		purged++
	}
	t.Logf("purged %d held records the failed phase left of its %d deliveries", purged, len(child.phase))
	for _, stream := range []string{bus.IntakeDeliveriesStream, bus.IntakeCIPendingStream, "OBJ_" + bus.IntakeBodiesBucket, "OBJ_" + bus.IntakeCIPendingBodiesBucket} {
		info, err := rig.JS.StreamInfo(stream)
		require.NoError(t, err)
		require.NoError(t, rig.JS.PurgeStream(stream))
		t.Logf("purged the %d messages (%d B) the failed phase left on %s", info.State.Msgs, info.State.Bytes, stream)
	}
}

// memoryProofPurgeHeld empties the held bucket's stream, for a failed all-due pass that left the
// fill's records stored. A purge of the whole stream writes no marker.
func memoryProofPurgeHeld(t *testing.T, rig *proctest.Rig) {
	t.Helper()
	stream := "KV_" + bus.IntakeHeldBucket
	info, err := rig.JS.StreamInfo(stream)
	require.NoError(t, err)
	require.NoError(t, rig.JS.PurgeStream(stream))
	t.Logf("purged the %d held records (%d B) the failed all-due pass left", info.State.Msgs, info.State.Bytes)
}

// memoryProofRoomBytes is the room the all-due and churn subtests make in the full bucket before
// they write: what the occupancy reserves, more than the largest record a rewrite replaces (a
// refused retry's inline record) and more than a churn's live records and purge markers.
const memoryProofRoomBytes = 16 << 20

// memoryProofRoom removes the fill's oldest GitHub records until the held bucket's stream holds
// need bytes under its limit, and logs what it removed. The rig runs one server, not a cluster, and
// the bucket keeps one message a key: its file store refuses, for a stream that discards new
// messages, each write that would take its stored bytes past its limit, unless the write replaces
// a key's message with one no larger (nats-server fileStore.StoreMsg, filestore.go). So a new key,
// a purge marker or a record rewritten larger needs its own size free. A purge of the stream
// filtered to the GitHub keys and bounded by sequence writes no marker, so each removal frees the
// whole record; no processor runs between subtests to miss it.
func memoryProofRoom(t *testing.T, rig *proctest.Rig, need uint64) {
	t.Helper()
	stream := "KV_" + bus.IntakeHeldBucket
	filter := "$KV." + bus.IntakeHeldBucket + "." + string(delivery.GitHub) + ".>"
	var through, removed uint64
	for {
		info, err := rig.JS.StreamInfo(stream)
		require.NoError(t, err)
		limit := uint64(info.Config.MaxBytes)
		free := limit - min(limit, info.State.Bytes)
		if free >= need {
			t.Logf("held bucket room: %d B free of %d B after removing the %d oldest GitHub records; %d records stored", free, limit, removed, info.State.Msgs)
			return
		}
		require.NotZero(t, info.State.Msgs, "an empty bucket holds less than %d B of room", need)
		if through == 0 {
			through = info.State.FirstSeq
		}
		// Each pass removes the GitHub records of the next sequences, as many as the average
		// stored record says the missing room needs.
		through += (need-free)/max(info.State.Bytes/info.State.Msgs, 1) + 1
		require.LessOrEqual(t, through, info.State.LastSeq+1, "the bucket's GitHub records free less than %d B", need)
		require.NoError(t, rig.JS.PurgeStream(stream, &nats.StreamPurgeRequest{Subject: filter, Sequence: through}))
		after, err := rig.JS.StreamInfo(stream)
		require.NoError(t, err)
		removed += info.State.Msgs - after.State.Msgs
	}
}

func memoryProofOccupancy(t *testing.T, rig *proctest.Rig, child *memoryProofChild, population int) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	first, err := kv.Get("github." + bus.SenderToken(memoryProofID(0, 0)))
	require.NoError(t, err)
	// Both complete fills were calibrated first. Reserve sixteen MiB for
	// current work, using the actual encoded length rather than an N guess.
	remove := (16<<20)/len(first.Value()) + 1
	require.Less(t, remove, population)
	for i := population - remove; i < population; i++ {
		require.NoError(t, kv.Purge("github."+bus.SenderToken(memoryProofID(0, i))))
	}
	for phase, inline := range []bool{false, true} {
		oldest := map[delivery.Route]string{}
		child.phase = nil
		for _, route := range delivery.Routes() {
			ids := make([]string, 500)
			for i := range ids {
				ids[i] = memoryProofID(2, int(route[0])*1000+i)
				child.phase = append(child.phase, memoryProofHeldKey{route, ids[i]})
			}
			slices.SortFunc(ids, func(a, b string) int { return strings.Compare(bus.SenderToken(a), bus.SenderToken(b)) })
			oldest[route] = ids[0]
			for ordinal, id := range ids {
				size := 1024
				if ordinal < held.ConcurrentTriesPerRoute {
					size = 25 << 20
					if route == delivery.Slack {
						size = 1 << 20
					}
					if inline {
						size = delivery.InlineLimit
					}
				}
				event, body := memoryProofWorkBody(t, route, id, size)
				memoryProofPut(t, rig, memoryProofRecord(route, id, event, body, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), body)
			}
		}
		booting := time.Now()
		child.ask(t, memoryProofCommand{Op: "boot"})
		var booted memoryProofReading
		for _, route := range delivery.Routes() {
			point := memoryProofPoint(route, admission.Held)
			booted = memoryProofAwait(t, child, "all eight held workers queued on "+string(route), func(r memoryProofReading) bool { return r.Waiting[point] == held.ConcurrentTriesPerRoute })
		}
		// The boot scan's live leader reads beside the index it built. A
		// record read live and not indexed waits for a later scan, and only
		// the refresh permits below start one.
		t.Logf("simultaneous occupancy phase=%d boot scan: %s from boot to all eight held workers queued on both routes, index count=%d, by route/reason=%v, leader reads=%v", phase, time.Since(booting), booted.Count, booted.Indexed, booted.LeaderReads)
		// Start the actual serving refreshers only after initial discovery and
		// admission queues exist. Future background keys alone are gated;
		// retry leader reads retain their separate admission limits.
		child.ask(t, memoryProofCommand{Op: "resume"})
		repair := fillCIEvents(t, rig)
		// A phase that fails before its repair below still gives the CI stream its room back.
		t.Cleanup(repair)
		for lane, route := range delivery.Routes() {
			bound := rig.Durable(t, route).Config.MaxAckPending
			for i := range bound + 1 {
				size := delivery.InlineLimit
				limit := admission.IncomingGitHubLimit
				if route == delivery.Slack {
					limit = admission.IncomingSlackLimit
				}
				if !inline && i < limit {
					size = 25 << 20
					if route == delivery.Slack {
						size = 1 << 20
					}
				}
				child.phase = append(child.phase, memoryProofHeldKey{route, memoryProofID(4+phase*10+lane, i)})
				memoryProofSend(t, rig, route, memoryProofID(4+phase*10+lane, i), size)
			}
		}
		for point, limit := range materializationLimits() {
			key := memoryProofPoint(point.route, point.stage)
			memoryProofAwait(t, child, "body-read occupancy "+key, func(r memoryProofReading) bool { return r.Reads[key] == limit })
		}
		child.ask(t, memoryProofCommand{Op: "refresh-start", Point: strings.Join(child.refreshKeys, ",")})
		wirePeak := child.ask(t, memoryProofCommand{Op: "refresh-sample", Point: "request"})
		child.ask(t, memoryProofCommand{Op: "refresh-open", Point: "request"})
		responsePeak := child.ask(t, memoryProofCommand{Op: "refresh-sample", Point: "response"})
		child.ask(t, memoryProofCommand{Op: "open-read"})
		for point, limit := range materializationLimits() {
			key := memoryProofPoint(point.route, point.stage)
			memoryProofAwait(t, child, "decode/map occupancy "+key, func(r memoryProofReading) bool { return r.Mapped[key] == limit })
		}
		child.ask(t, memoryProofCommand{Op: "refresh-open", Point: "response"})
		decodedPeak := child.ask(t, memoryProofCommand{Op: "refresh-sample", Point: "decoded"})
		stages := append(append(wirePeak.RefreshStages, responsePeak.RefreshStages...), decodedPeak.RefreshStages...)
		memoryProofCheckRefresh(t, stages)
		t.Logf("refresh pools overlap actual materialization phase=%d: %s", phase, memoryProofJSON(stages))
		for _, stage := range []admission.Stage{admission.Incoming, admission.Held} {
			child.ask(t, memoryProofCommand{Op: "open-mapped", Point: memoryProofPoint(delivery.Slack, stage)})
		}
		memoryProofAwait(t, child, "all eight maximum-size Slack held workers publishing", func(r memoryProofReading) bool {
			return r.Network[string(delivery.Slack)] == held.ConcurrentTriesPerRoute
		})
		child.ask(t, memoryProofCommand{Op: "open-network", Point: string(delivery.Slack)})
		slackTotal := int64(500 + rig.Durable(t, delivery.Slack).Config.MaxAckPending + 1)
		memoryProofAwait(t, child, "Slack initial work processed under saturated GitHub", func(r memoryProofReading) bool { return r.Processed["slack"] == slackTotal })
		start := time.Now()
		child.phase = append(child.phase, memoryProofHeldKey{delivery.Slack, memoryProofID(6+phase, 0)})
		memoryProofSend(t, rig, delivery.Slack, memoryProofID(6+phase, 0), delivery.InlineLimit)
		progress := memoryProofAwait(t, child, "new Slack delivery progresses under saturated GitHub", func(r memoryProofReading) bool { return r.Processed["slack"] == slackTotal+1 })
		require.LessOrEqual(t, time.Since(start), 5*time.Second)
		require.Equal(t, admission.IncomingGitHubLimit, progress.Mapped["github/incoming"])
		require.Equal(t, admission.HeldGitHubLimit, progress.Mapped["github/held"])
		child.ask(t, memoryProofCommand{Op: "open-mapped", Point: "github/held"})
		memoryProofAwait(t, child, "all eight maximum-size GitHub held workers publishing", func(r memoryProofReading) bool {
			return r.Network[string(delivery.GitHub)] == held.ConcurrentTriesPerRoute
		})
		child.ask(t, memoryProofCommand{Op: "open-network", Point: string(delivery.GitHub)})
		child.ask(t, memoryProofCommand{Op: "open-mapped", Point: "github/incoming"})
		githubTotal := int64(500 + rig.Durable(t, delivery.GitHub).Config.MaxAckPending + 1)
		memoryProofAwait(t, child, "one thousand due records and durable-bounded incoming work processed", func(r memoryProofReading) bool {
			return r.Processed["github"] == githubTotal && r.Processed["slack"] == slackTotal+1
		})
		child.ask(t, memoryProofCommand{Op: "refresh-open", Point: "decoded"})
		for _, route := range delivery.Routes() {
			for i := range 500 {
				_, err := kv.Get(string(route) + "." + bus.SenderToken(memoryProofID(2, int(route[0])*1000+i)))
				require.ErrorIs(t, err, nats.ErrKeyNotFound, "each maximum-size oldest-due record and every remaining retry must progress")
			}
		}
		memoryProofUntil(t, child, "pending-CI durable contains failed-lane copies", func(time.Time) (int, bool) {
			info, err := rig.JS.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)
			require.NoError(t, err)
			n := info.NumAckPending + int(info.NumPending)
			return n, n > 0
		})
		repair()
		child.ask(t, memoryProofCommand{Op: "advance", Count: int(pending.ProbeInterval/time.Second) + 1})
		memoryProofUntil(t, child, "pending-CI recovers and drains without stopping either route", func(time.Time) (int, bool) {
			info, err := rig.JS.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)
			require.NoError(t, err)
			n := info.NumAckPending + int(info.NumPending)
			return n, n == 0
		})
		read := child.ask(t, memoryProofCommand{Op: "status"})
		for lane, route := range delivery.Routes() {
			require.Equal(t, string(route)+"."+bus.SenderToken(oldest[route]), read.FirstKeys[lane], "the maximum-size oldest-due record must be admitted first")
		}
		t.Logf("simultaneous occupancy phase=%d: %s", phase, memoryProofJSON(read))
		child.ask(t, memoryProofCommand{Op: "stop"})
	}
}

// memoryProofAllDue makes every record the bucket still holds due at once, then has the child drain
// them in one pass of the held timer (memoryProofComponent.allDue). The driver rewrites each record
// with only its next try changed, through a plain put: an update fenced on the record's revision
// stores that fence as a header with the record, and on the full bucket a stored message larger
// than the one it replaces is refused (memoryProofRoom). A put without that fence is safe here
// alone, since this preparation is the bucket's one writer: no processor runs in the child, which
// its stop's reply confirms, and the stream's last sequence moving by exactly the driver's puts
// confirms no other write came between.
func memoryProofAllDue(t *testing.T, rig *proctest.Rig, child *memoryProofChild) {
	t.Helper()
	stopped := child.ask(t, memoryProofCommand{Op: "stop"})
	require.False(t, stopped.Running, "no processor may run while the driver rewrites the held records")
	memoryProofRoom(t, rig, memoryProofRoomBytes)
	client, err := bus.Connect([]string{rig.URL}, bus.WithName("memory proof external all-due generator"), bus.WithStreamMessageReads())
	require.NoError(t, err)
	defer client.Close()
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	require.NoError(t, err)
	state, err := kv.ReadStreamState(t.Context())
	require.NoError(t, err)
	count := 0
	updated := map[delivery.Route]int{}
	due := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var rewritten bytes.Buffer
	for _, route := range delivery.Routes() {
		require.NoError(t, kv.VisitStoredKeys(t.Context(), string(route)+".>", state.LastSeq, func(key string) error {
			entry, err := kv.GetFromLeader(t.Context(), key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			var record held.Record
			if err := gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&record); err != nil {
				return fmt.Errorf("decode held record %s: %w", key, err)
			}
			record.NextTry = due
			rewritten.Reset()
			if err := gob.NewEncoder(&rewritten).Encode(record); err != nil {
				return fmt.Errorf("encode held record %s: %w", key, err)
			}
			if rewritten.Len() > len(entry.Value()) {
				return fmt.Errorf("held record %s encodes to %d B once due, more than the %d B it replaces", key, rewritten.Len(), len(entry.Value()))
			}
			if _, err := kv.Put(key, rewritten.Bytes()); err != nil {
				return fmt.Errorf("rewrite held record %s: %w", key, err)
			}
			count++
			updated[route]++
			return nil
		}))
	}
	after, err := kv.ReadStreamState(t.Context())
	require.NoError(t, err)
	require.Equal(t, state.LastSeq+uint64(count), after.LastSeq, "the held stream took a write besides the driver's %d rewrites (by route %v) while no processor ran", count, updated)
	require.Positive(t, count, "all-due case must cover the remaining full population")
	read := child.ask(t, memoryProofCommand{Op: "all-due", Count: count})
	// The pass's own reading names a failure's cause: the records its scan
	// read live (LeaderReads) against those it tried and left indexed. The
	// driver's walk of the bucket stays last, as it reads every stored key.
	diagnosis := fmt.Sprintf("updated due by route=%v, pass reading: %s", updated, memoryProofJSON(read))
	require.Zero(t, read.Count, "complete all-records-due-together drain; %s", diagnosis)
	require.EqualValues(t, count, read.Processed["github"]+read.Processed["slack"], "%s", diagnosis)
	require.Empty(t, read.OrderErrors, "all-due scheduling must preserve oldest-due order without a full due window")
	require.LessOrEqual(t, read.Layout.UpperBound(), held.IndexMemoryUpperBound(count))
	require.Zero(t, memoryProofStoredCount(t, rig), "every due record must make durable progress; %s", diagnosis)
	t.Logf("all due together: initial=%d final=%s", count, memoryProofJSON(read))
}

func memoryProofFailedScanChurn(t *testing.T, rig *proctest.Rig, child *memoryProofChild) memoryProofReading {
	t.Helper()
	memoryProofRoom(t, rig, memoryProofRoomBytes)
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		round, err := strconv.Atoi(request.URL.Query().Get("round"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch request.URL.Query().Get("op") {
		case "record":
			i, err := strconv.Atoi(request.URL.Query().Get("i"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			route := delivery.GitHub
			if i%2 != 0 {
				route = delivery.Slack
			}
			id := memoryProofID(100+round, i)
			event, body := "ping", memoryProofSized(1024, `{"churn":"`, "x", `"}`)
			r := memoryProofRecord(route, id, event, body, time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC))
			if err := gob.NewEncoder(w).Encode(r); err != nil {
				t.Errorf("encode external churn record: %v", err)
			}
		case "remove", "remove-last":
			start, end := 1, 1000
			if request.URL.Query().Get("op") == "remove-last" {
				start, end = 0, 1
			}
			for i := start; i < end; i++ {
				route := delivery.GitHub
				if i%2 != 0 {
					route = delivery.Slack
				}
				if err := kv.Purge(string(route) + "." + bus.SenderToken(memoryProofID(100+round, i))); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			_, _ = io.WriteString(w, "ok")
		default:
			http.Error(w, "unknown churn operation", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	read := child.ask(t, memoryProofCommand{Op: "churn", Count: 20, Point: server.URL})
	for _, sample := range read.RefreshStages {
		t.Logf("failed-scan churn sample: %s", memoryProofJSON(sample))
	}
	for _, round := range read.Churn {
		require.True(t, round.ConcurrentFull, "churn requires both full route limits together across the overlap interval")
		for lane, route := range delivery.Routes() {
			require.LessOrEqual(t, round.RefreshPeak[lane], int64(held.RefreshReadsPerRoute), "churn round %d %s recorded refresh peak never exceeds limit", round.Round, route)
		}
		require.True(t, round.TimeToFirstReads.Observed)
		require.True(t, round.TimeToFullOccupancy.Observed)
		require.Equal(t, 1000, round.Changes)
		require.Zero(t, round.Live)
		if round.Retained > int64(round.Bound) {
			t.Errorf("failed-scan round %d retained=%d exceeds live=%d plus current-round changes=%d bound=%d (not lifetime writes)", round.Round, round.Retained, round.Live, round.Changes, round.Bound)
		}
	}
	require.Len(t, read.Churn, 20)
	return read
}

func (c *memoryProofComponent) churn(ctx context.Context, rounds int, base string) (memoryProofReading, error) {
	read := memoryProofReading{}
	kv, err := bus.OpenKeyValue(ctx, c.client.Connection(), c.client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		return read, err
	}
	if err := memoryProofAccess.Warm(ctx, kv); err != nil {
		return read, err
	}
	reports := newMemoryProofReportStorage(rounds, rounds)
	read.RefreshStages, read.Churn = reports.Stages[:0], reports.Churn[:0]
	defer func() { runtime.KeepAlive(reports) }()
	read.Baseline = memoryProofHeap()
	store, err := held.Open(kv, nil)
	if err != nil {
		return read, err
	}
	request := func(round int, op string, i int) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?round="+strconv.Itoa(round)+"&op="+op+"&i="+strconv.Itoa(i), nil)
		if err != nil {
			return nil, err
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			_ = response.Body.Close()
			return nil, fmt.Errorf("external churn %s: HTTP %d", op, response.StatusCode)
		}
		return response, nil
	}
	remove := func(round int, op string) error {
		response, err := request(round, op, 0)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, response.Body)
		return errors.Join(err, response.Body.Close())
	}
	for round := 1; round <= rounds; round++ {
		var survivor held.Record
		for i := range 1000 {
			response, err := request(round, "record", i)
			if err != nil {
				return read, err
			}
			var r held.Record
			err = gob.NewDecoder(response.Body).Decode(&r)
			err = errors.Join(err, response.Body.Close())
			if err != nil {
				return read, err
			}
			if i == 0 {
				survivor = r
			}
			created, err := store.Hold(ctx, r.Delivery, r.Reason)
			if err != nil || !created {
				return read, fmt.Errorf("round %d Hold %d: created=%t err=%v", round, i, created, err)
			}
		}
		// Both decoded cohorts are paused before any merge. Removal has one
		// owner in this goroutine, never one writer per concurrent callback.
		scan, cancel := context.WithCancel(ctx)
		barriers := newMemoryProofRefreshBarrier(nil)
		barriers.open("response")
		restore := memoryProofAccess.ReadHooks(store, barriers.observe)
		refreshDone := make(chan error, 1)
		go func() { refreshDone <- memoryProofAccess.Refresh(scan, store) }()
		cohort, removalErr := barriers.sample(ctx, "decoded", true)
		read.RefreshStages = append(read.RefreshStages, cohort)
		if removalErr == nil {
			removalErr = remove(round, "remove")
		}
		cancel()
		barriers.open("decoded")
		err := <-refreshDone
		restore()
		_, children := memoryProofRefreshGoroutines()
		childrenAfterJoin := children.total()
		if bound := 2 * held.RefreshReadsPerRoute; children.Unsubscribes > bound || children.Watchers > bound || children.Reads > bound {
			return read, fmt.Errorf("churn round %d accumulated request children after refresh join beyond %d of a kind: %+v (%d in all)", round, bound, children, childrenAfterJoin)
		}
		if removalErr != nil {
			return read, removalErr
		}
		if !errors.Is(err, context.Canceled) {
			return read, fmt.Errorf("failed-scan round %d did not cancel: %v", round, err)
		}
		// Recover the one durable survivor, field for field, without a
		// successful scan that would prune a planted stale-entry fault.
		identity, err := delivery.NewIdentity(survivor.Delivery.Route, survivor.Delivery.SenderID, survivor.Delivery.Digest)
		if err != nil {
			return read, err
		}
		if err := store.SetNextTry(ctx, identity, survivor.NextTry); err != nil {
			return read, err
		}
		visited := 0
		if err := store.Visit(ctx, func(got held.Record) error {
			visited++
			if !reflect.DeepEqual(got.Delivery, survivor.Delivery) || got.Reason != survivor.Reason || got.Tries != 0 || !got.NextTry.Equal(survivor.NextTry) {
				return errors.New("failed scan lost complete durable survivor")
			}
			return nil
		}); err != nil {
			return read, err
		}
		if visited != 1 {
			return read, fmt.Errorf("round %d: live=%d want=1 before final removal", round, visited)
		}
		if err := remove(round, "remove-last"); err != nil {
			return read, err
		}
		live := 0
		if err := store.Visit(ctx, func(held.Record) error { live++; return nil }); err != nil {
			return read, err
		}
		retained := memoryProofHeap() - read.Baseline
		read.Churn = append(read.Churn, memoryProofChurn{Round: round, Live: live, Changes: memoryProofChurnChanges, Indexed: memoryProofAccess.Entries(store), Retained: retained, Bound: held.IndexMemoryUpperBound(live + memoryProofChurnChanges), RefreshPeak: cohort.Peak, TimeToFirstReads: cohort.TimeToFirstReads, TimeToFullOccupancy: cohort.TimeToFullOccupancy, ConcurrentFull: cohort.ConcurrentFull, LeaderReads: cohort.LeaderReads, RequestChildrenAfterJoin: childrenAfterJoin})
	}
	runtime.KeepAlive(store)
	return read, nil
}

// Gob stores string and body contents without compression or sharing. Their total decoded
// length cannot exceed the stored value limit. Each separate allocation can round up by
// less than one 8 KiB heap page, including small size classes. A decoded time can additionally
// own a Location, a one-zone array and a one-transition array, each smaller than a page.
func memoryProofHeldRecordBounds(t testing.TB) (encoded, materialized uint64) {
	t.Helper()
	const page = uint64(8 << 10)
	record := reflect.TypeFor[held.Record]()
	require.LessOrEqual(t, uint64(record.Size()), page)
	encoded = stores.LargestMessage
	materialized = encoded + page
	for _, typ := range []reflect.Type{reflect.TypeFor[delivery.Delivery](), record} {
		for i := range typ.NumField() {
			field := typ.Field(i).Type
			switch {
			case field == reflect.TypeFor[delivery.Delivery]():
			case field == reflect.TypeFor[time.Time]():
				materialized += 3 * page
			case field.Kind() == reflect.String, field == reflect.TypeFor[[]byte]():
				materialized += page
			case field.Kind() == reflect.Int, field.Kind() == reflect.Int64:
			default:
				t.Fatalf("held record bound does not cover %s.%s (%s)", typ, typ.Field(i).Name, field)
			}
		}
	}
	return encoded, materialized
}

// memoryProofAdminElementBound is the longest JSON element json.Marshal writes for a held.Record
// the held bucket accepts, as the admin listing marshals each record it lists. The bucket stores a
// record's gob encoding, of at most stores.LargestMessage bytes, and gob writes each byte of each
// string and of the body once beside its length, so a record holds at most that many string and
// body bytes. A string byte writes at most six JSON bytes (\u003c for <, > and & under
// json.Marshal's HTML escaping, or \u00XX for another control byte); invalid UTF-8 writes
// the three-byte replacement character. A body byte writes 4/3 base64 bytes. The
// field names, quotes and zero values are the zero record's JSON; each of its two integers and
// two times can write more than its zero value does, up to the widest int64 and the widest
// RFC 3339 time with nanoseconds and an offset.
func memoryProofAdminElementBound(t testing.TB) uint64 {
	t.Helper()
	length := func(v any) uint64 {
		data, err := json.Marshal(v)
		require.NoError(t, err)
		return uint64(len(data))
	}
	widestTime := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60)))
	numbers := 2 * (length(int64(-1<<63)) - length(0))
	times := 2 * (length(widestTime) - length(time.Time{}))
	return 6*stores.LargestMessage + length(held.Record{}) + numbers + times
}

// One serial listing's json.Marshal ownership at the longest element L. Go 1.27.3 builds
// encoding/json on encoding/json/v2, so Marshal appends the element into a pooled
// jsontext.Encoder's Buf, returns bytes.Clone of it and returns the Encoder to the pool.
// The active call holds the old and grown Buf, or the final Buf beside the returned copy:
// each listing-grown Buf is at most 5/4 L + 192 bytes and the copy L, before page rounding.
// Beside them are the 320-byte Encoder and its two 16-byte state stacks, two Record copies,
// two 48-byte times and, if []byte(s) copies, one string of at most stores.LargestMessage
// bytes (less than L/6). This fits 29/12 L + 3 pages + 1,120 bytes, inside the active
// allowance below for L of at least 4,940; the actual largest-element bound exceeds 6 MiB.
// Each idle encoder the listing created keeps its rounded Buf and 352 bytes of state,
// inside 2L + page + 256 for L of at least 384. Get takes any shared entry before creating
// an encoder, so one serial listing creates at most 2P-1, charged as 2P idle beside the
// active one. The surplus also covers pool bookkeeping. Other JSON callers' encoders,
// borrowed excess capacity, concurrent listings and GC headroom remain separate terms;
// this allowance does not establish them.
func memoryProofAdminMarshalPeak(element uint64) uint64 {
	const page = 8 << 10
	active := (17*element+3)/4 + 2*page + 256
	idle := uint64(2*memoryProofCPUs) * (2*element + page + 256)
	return active + idle
}

func memoryProofAdminListingBound(t testing.TB) uint64 {
	t.Helper()
	const page = uint64(8 << 10)
	encoded, materialized := memoryProofHeldRecordBounds(t)
	reply := 4*((encoded+2)/3) + 4096
	reply = (reply + page - 1) &^ (page - 1)
	// Keep an extra page as conservative allocation slack beside the decoded value;
	// JSONv2's base64 decoder allocates for its unpadded length. Gob's readMessage also
	// copies the value before allocating the record's fields. Keep both beside the raw reply.
	// The fixed reserves cover read/decode bookkeeping and the HTTP writer separately.
	return held.StoredKeyPageMemoryBound(100000) + reply + (encoded + page) + encoded + materialized +
		memoryProofAdminMarshalPeak(memoryProofAdminElementBound(t)) + 2*(64<<10)
}

func memoryProofAccount(t *testing.T, fills []memoryProofReading, decode map[string]uint64, observed memoryProofReading) {
	t.Helper()
	inline, object := held.MinimumEncodedRecordBytes()
	storedInline, storedObject := held.MinimumStoredRecordBytes()
	population := held.MaximumHeldPopulation(memoryProofBucketBytes)
	if want := uint64(memoryProofBucketBytes) / min(storedInline, storedObject); population != want {
		t.Errorf("maximum population=%d want floor(bucket/stored-minimum)=%d", population, want)
	}
	encoded, materialized := memoryProofHeldRecordBounds(t)
	indexRecords := int(population) + memoryProofChurnChanges
	index := held.IndexMemoryUpperBound(indexRecords)
	// The at-rest allowance covers arbitrary shard skew, not old+new storage
	// during a shrink. Store.mu permits one resize at a time; the shared
	// transient bound derives its capacity ceiling from the same live count.
	resize := held.IndexResizeTransientUpperBound(indexRecords)
	empty := held.DeriveIndexMemory(nil, [2]int{}, true)
	refresh := empty.RefreshBound(encoded+(8<<10), materialized+encoded) - empty.UpperBound()
	decodeTotal := uint64(0)
	for _, point := range []string{"github/incoming", "github/held", "slack/incoming", "slack/held", "github/pending-ci"} {
		bytes, ok := decode[point]
		if !ok || bytes == 0 {
			t.Errorf("missing measured decode peak for production admission stage %s", point)
		}
		decodeTotal += bytes
	}
	type accountingTerm struct {
		Name, Kind string
		Bytes      uint64
	}
	terms := []accountingTerm{
		{"held index at conservative maximum population plus this round's 1,000 changes", "shared layout-derived upper bound; current-round changes, not lifetime writes", index},
		{"in-place refresh, page/record decode, request children and pending replies", "shared refresh derivation (32 live readers and late replies) at the stored-value maximum plus a reserved allocation page, rounded materialized-record bound and an additional gob readMessage copy per reader", refresh},
		{"one index resize's simultaneously live old/new arrays and allocator rounding", "shared capacity-rule-derived transient bound at maximum population plus this round's changes; arbitrary shard skew", resize},
		{"simultaneous raw bodies and worst-shape decode/map across all production gates", "sum of isolated no-GC measured stage maxima", decodeTotal},
		{"envoy_ci_state, 877,000 heads", "specification conservative cache bound, not a new measurement", memoryProofCIState},
		{"envoy_ci_evidence, 877,000 heads", "UNMEASURED (waits on INFRA-8376)", 0},
		{"production-only process state and caches outside calibration", "UNMEASURED; the warmed fill Baseline restores only excluded calibration heap, not production-only ownership", 0},
	}
	// Local prefetch before materialization admission is bounded by both PullMaxBytes and message
	// count independently of the server durable's MaxAckPending ceiling.
	durableBuffers := uint64(2*(processor.GitHubPrefetchBytes+processor.SlackPrefetchBytes)) + uint64(processor.GitHubPrefetchLimit+processor.SlackPrefetchLimit)*4096
	terms = append(terms, accountingTerm{"incoming durable prefetched messages, sender metadata and progress contexts", "twice GitHub and Slack PullMaxBytes local prefetch budgets for SDK frames and parsed headers, plus 4 KiB per prefetched delivery up to local count bounds", durableBuffers})
	clientBuffers := uint64(2*(8<<20) + (32 << 20))
	terms = append(terms, accountingTerm{"NATS client read/write/reconnect and subscription framing buffers", "conservative 48 MiB reservation, durable payloads charged separately", clientBuffers})
	pendingDrainSDK := uint64(2*pending.DrainBytes) + uint64(pending.DrainBatch)*4096
	terms = append(terms, accountingTerm{"pending CI drain batch queued SDK messages and inline raw bodies", "twice pending.DrainBytes pull byte budget for message buffers and parsed headers, plus 4 KiB per copy up to pending.DrainBatch", pendingDrainSDK})
	pendingDrainEnvelope := uint64(2 * stores.LargestMessage)
	terms = append(terms, accountingTerm{"pending CI drain in-hand encoded envelope and publish buffer", "conservative 2 * stores.LargestMessage envelope encoding bound beside the measured github/pending-ci raw-body, projection and JSON-encode peak in decodeTotal", pendingDrainEnvelope})
	pendingDrainWork := uint64(pending.DrainBatch)*4096 + (64 << 10)
	terms = append(terms, accountingTerm{"pending CI drain heartbeat and serial work state", "batchProgress state, per-copy slots up to pending.DrainBatch, delivery metadata and bounded contexts", pendingDrainWork})
	pendingDrainReplies := uint64(64 << 10)
	terms = append(terms, accountingTerm{"pending CI drain outstanding JetStream replies", "conservative 64 KiB bound for fetch control frames, publish ack, AckSync, consumer info and pending-body delete replies", pendingDrainReplies})
	terms = append(terms, accountingTerm{"admin streamed held listing transient", "one synchronous GET through EOF, not a production concurrency maximum: one 100,000-subject VisitStoredKeys page; maximum-sized base64 leader reply, encoded value, gob decoder copy and rounded decoded record; active Marshal plus both generations of two Ps' idle encoder buffers; separate 64 KiB read/decode and HTTP writer reserves", memoryProofAdminListingBound(t)})
	// Retained subtracts this calibration process's warmed heap. Adding it back restores
	// that excluded heap only; it cannot establish costs for a different production process.
	var baselineHeap uint64
	for _, read := range fills {
		baselineHeap = max(baselineHeap, uint64(max(read.Baseline, 0)))
	}
	terms = append(terms, accountingTerm{"calibration process heap excluded from Retained", "largest measured fill Baseline after WarmClient and two full Warm reads; restoration of measured calibration heap only, not a production state/cache bound", baselineHeap})
	var heap uint64
	for _, term := range terms {
		heap += term.Bytes
	}
	// Both selective.Decode and contracts.slackWalkPieces use explicit heap stacks for
	// arbitrary-depth subtrees, and held.Store.refreshRoute enumerates flat gob Records via
	// bounded-channel NextFromLeader, so no worker goroutine has unbounded call-stack recursion.
	// Reserve 256 KiB per active admission, refresh and pending-drain worker (16x Go's 16 KiB
	// small-stack cache class) above twice observed worst-stage stacks (minimum 32 MiB).
	const boundedWorkerStack = 256 << 10
	refreshStacks := uint64(2*held.RefreshReadsPerRoute) * boundedWorkerStack
	pendingDrainStacks := uint64(2) * boundedWorkerStack
	admissionStacks := uint64(admission.IncomingGitHubLimit+admission.HeldGitHubLimit+admission.IncomingSlackLimit+admission.HeldSlackLimit+1) * boundedWorkerStack
	stacks := max(uint64(32<<20), 2*observed.Stack) + admissionStacks + refreshStacks + pendingDrainStacks
	terms = append(terms, accountingTerm{"runtime stacks (bounded non-recursive workers)", "max(32 MiB, 2*observed worst-stage stack including decode peaks) plus 256 KiB per admission, refresh and pending-drain worker; selective decoding and Slack normalization walk are iterative", stacks})
	runtimeBytes := max(uint64(64<<20), 2*observed.Runtime)
	terms = append(terms, accountingTerm{"runtime spans, caches, GC metadata and other runtime allocations", "twice measured runtime system allocations, at least 64 MiB", runtimeBytes})
	nonHeap := max(uint64(64<<20), 2*observed.NonHeap)
	terms = append(terms, accountingTerm{"non-heap OS/runtime and code reserve", "twice observed non-heap runtime bytes, at least 64 MiB; overlaps stack/runtime terms conservatively", nonHeap})
	gc := heap
	terms = append(terms, accountingTerm{"GC headroom and allocator span slack (GOGC=100)", "100% of conservative live-heap subtotal, independent of GOMEMLIMIT", gc})
	total := uint64(0)
	for _, term := range terms {
		total += term.Bytes
	}
	report := struct {
		MinimumInline, MinimumObject             uint64
		MinimumStoredInline, MinimumStoredObject uint64
		MaximumPopulation                        uint64
		Terms                                    []accountingTerm
		DecodePeaks                              map[string]uint64
		MeasuredProcess                          memoryProofReading
		KnownConservativeTotal, Limit, Shortfall uint64
		Complete                                 bool
	}{inline, object, storedInline, storedObject, population, terms, decode, observed, total, memoryProofLimit, 0, false}
	if total > memoryProofLimit {
		report.Shortfall = total - memoryProofLimit
	}
	t.Logf("memory accounting (bytes): %s", memoryProofJSON(report))
	for _, term := range terms {
		t.Logf("%-76s %15d B  %s", term.Name, term.Bytes, term.Kind)
	}
	t.Logf("combined known conservative bound=%d B; 70%% of 2 GiB=%d B; exact shortfall before unmeasured evidence-cache and production-only state/cache terms=%d B; test-binary peak RSS=%d B (report-only, not compiled-processor cgroup evidence)", total, memoryProofLimit, report.Shortfall, observed.RSS)
	if total > memoryProofLimit {
		t.Errorf("conservative combined bound=%d B exceeds 70%% of 2 GiB=%d B by exactly %d B, before the unmeasured evidence-cache and production-only state/cache terms", total, memoryProofLimit, total-memoryProofLimit)
	}
}

func memoryProofRefusedRetries(t *testing.T, rig *proctest.Rig, child *memoryProofChild) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	want := make(map[string]held.Record)
	child.phase = nil
	for _, route := range delivery.Routes() {
		for i := range held.ConcurrentTriesPerRoute {
			id := memoryProofID(8, int(route[0])*1000+i)
			child.phase = append(child.phase, memoryProofHeldKey{route, id})
			event, body := memoryProofWorkBody(t, route, id, delivery.InlineLimit)
			r := memoryProofRecord(route, id, event, body, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			want[held.Key(intaketest.Identity(t, r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest))] = r
			memoryProofPut(t, rig, r, body)
		}
	}
	info, err := rig.JS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	config := info.Config
	config.MaxMsgs = int64(info.State.Msgs)
	require.Positive(t, config.MaxMsgs)
	_, err = rig.JS.UpdateStream(&config)
	require.NoError(t, err)
	defer func() { config.MaxMsgs = -1; _, err := rig.JS.UpdateStream(&config); require.NoError(t, err) }()
	child.ask(t, memoryProofCommand{Op: "boot"})
	child.ask(t, memoryProofCommand{Op: "open-read"})
	child.ask(t, memoryProofCommand{Op: "open-mapped"})
	child.ask(t, memoryProofCommand{Op: "open-network"})
	child.ask(t, memoryProofCommand{Op: "resume"})
	for key, original := range want {
		memoryProofUntil(t, child, "refused retry durably updated "+key, func(time.Time) (int, bool) {
			entry, err := kv.Get(key)
			require.NoError(t, err)
			var got held.Record
			require.NoError(t, gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&got))
			require.True(t, reflect.DeepEqual(original.Delivery, got.Delivery), "refusal must keep every delivery field")
			require.Equal(t, original.Reason, got.Reason)
			return got.Tries, got.Tries > 0
		})
	}
	child.ask(t, memoryProofCommand{Op: "stop"})
}

// The fold's CI-state cache is an accounting term of its own. Answering each
// observation new without storing it keeps 2,500 MiB of identical-head CI
// writes out of this case.
type memoryProofCI struct{}

func (memoryProofCI) Record(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}
func (memoryProofCI) RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}

func (c *memoryProofComponent) allDue(ctx context.Context, count int) (memoryProofReading, error) {
	read := memoryProofReading{Processed: map[string]int64{}}
	logger := logging.NewWithWriter("all-due-memory-proof", memoryProofStderr)
	registry := metrics.New()
	clk := c.newClock()
	defer c.keepClock(clk)
	p, err := processor.New(processor.Config{Bus: c.client, Publisher: ghrename.Publishing(c.client, ghrename.Renames{}, logger), CI: &memoryProofCI{}, Hooks: proctest.HookList(), Holder: "all-due-memory-proof", Clock: clk, Logger: logger, Metrics: registry})
	if err != nil {
		return read, err
	}
	var mu sync.Mutex
	var previous [2]string
	visited := 0
	processor.SetMaterializationHooksForTest(p, func(_ context.Context, _ admission.Stage, d delivery.Delivery) {
		identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
		if err != nil {
			panic(err)
		}
		key := held.Key(identity)
		lane := 0
		if d.Route == delivery.Slack {
			lane = 1
		}
		mu.Lock()
		defer mu.Unlock()
		if previous[lane] != "" && key < previous[lane] && len(read.OrderErrors) < 16 {
			read.OrderErrors = append(read.OrderErrors, fmt.Sprintf("%s read %s after %s", d.Route, key, previous[lane]))
		}
		previous[lane] = key
		visited++
		if visited%10000 == 0 {
			memoryProofMemory(&read)
		}
	}, nil)
	// The scan's leader reads beside what the pass tried: a record read live
	// that the pass never tried was left out of the index it drained.
	reads := &memoryProofLeaderReads{}
	restore := memoryProofAccess.ReadHooks(processor.HeldStoreForTest(p), func(_ context.Context, _ uint64, route delivery.Route, _, point string, encoded uint64) {
		reads.observe(route, point, encoded)
	})
	// Pass has one serial production dispatcher per route. It proves the
	// complete oldest-due order, retaining only a previous key per route;
	// the separate Run case proves all eight workers and admission overlap.
	report, err := processor.HeldTimerForTest(p).Pass(ctx)
	restore()
	read.Count = memoryProofAccess.Entries(processor.HeldStoreForTest(p))
	read.Layout = memoryProofAccess.Layout(processor.HeldStoreForTest(p), processor.HeldTimerForTest(p))
	for _, route := range delivery.Routes() {
		read.Processed[string(route)] = intaketest.Count(registry, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed})
	}
	memoryProofMetrics(&read, registry)
	read.LeaderReads = reads.snapshot()
	if err == nil && (!report.Leased || report.Tried != count || report.Published != count) {
		err = fmt.Errorf("all-due report=%+v want %d tried and published", report, count)
	}
	memoryProofMemory(&read)
	return read, err
}

func TestAMemoryProofListingObserverKeepsABoundedPageTail(t *testing.T) {
	t.Parallel()
	var ring bus.ProofStoredKeysPageRing
	began := time.Unix(0, 0)
	for i := range 3 * bus.ProofStoredKeysPageCapacity {
		at := began.Add(time.Duration(i) * time.Second)
		ring.Record(bus.ProofStoredKeysPage{
			Keys: "github.>", Offset: i, Total: 1000000, Subjects: 100000,
			Requested: at, Answered: at.Add(time.Millisecond), VisitsEnded: at.Add(2 * time.Millisecond),
			Error: strings.Repeat("x", 1024),
		})
	}
	pages := ring.ReadAndReset()
	require.EqualValues(t, 3*bus.ProofStoredKeysPageCapacity, pages.Recorded)
	require.EqualValues(t, 2*bus.ProofStoredKeysPageCapacity, pages.Dropped)
	require.Len(t, pages.Pages, bus.ProofStoredKeysPageCapacity)
	for i, page := range pages.Pages {
		require.Equal(t, 2*bus.ProofStoredKeysPageCapacity+i, page.Offset)
		require.Equal(t, "github.>", page.Keys)
		require.Equal(t, 1000000, page.Total)
		require.Equal(t, 100000, page.Subjects)
		require.Equal(t, time.Millisecond, page.Answered.Sub(page.Requested))
		require.Equal(t, time.Millisecond, page.VisitsEnded.Sub(page.Answered))
		require.Len(t, page.Error, 256)
	}
	require.Empty(t, ring.ReadAndReset().Pages)
	ring.Record(bus.ProofStoredKeysPage{Keys: "slack.>", Offset: 7})
	reset := ring.ReadAndReset()
	require.EqualValues(t, 1, reset.Recorded)
	require.Zero(t, reset.Dropped)
	require.Equal(t, []bus.ProofStoredKeysPage{{Keys: "slack.>", Offset: 7}}, reset.Pages)
}

func TestAMemoryProofProductionScanCostKeepsOneGlobalReadBound(t *testing.T) {
	t.Parallel()
	at := time.Unix(0, 0)
	cost := newMemoryProofProductionScanCost(at)
	var open, untimed int64
	for lane, meter := range cost.routes {
		require.Equal(t, memoryProofScanCostOpen/len(cost.routes), meter.limit)
		for read := 1; read <= meter.limit+1; read++ {
			meter.observe(uint64(read), "request", 0, at)
		}
		before := meter.snapshot()
		activity := meter.activityAt(at.Add(time.Millisecond))
		dropped := uint64(meter.limit + 1)
		meter.observe(dropped, "response", 100, at.Add(time.Millisecond))
		meter.observe(dropped, "decoded", 100, at.Add(time.Millisecond))
		meter.observe(dropped, "done", 100, at.Add(time.Millisecond))
		require.Equal(t, before, meter.snapshot(), "lane %d: an untimed completion changed retained reads", lane)
		require.Equal(t, activity, meter.activityAt(at.Add(time.Millisecond)), "lane %d: an untimed completion changed occupancy", lane)
		require.NotEmpty(t, before.attributionIncomplete())
		open += before.Open
		untimed += before.Untimed
	}
	require.EqualValues(t, memoryProofScanCostOpen, open)
	require.EqualValues(t, 2, untimed)
	require.Empty(t, (memoryProofScanCostReading{}).attributionIncomplete())
}

func TestAMemoryProofCostReadingPreservesObservationGaps(t *testing.T) {
	t.Parallel()
	incomplete := (memoryProofScanCostReading{Untimed: 1}).attributionIncomplete()
	before := memoryProofCostReading{
		Reads:       memoryProofScanCostReading{Untimed: 1},
		Routes:      map[string]memoryProofRouteCostReading{"github": {Reads: memoryProofScanCostReading{Untimed: 1}, AttributionIncomplete: incomplete}},
		CgroupError: "permission denied",
	}
	now := memoryProofCostReading{
		Reads:       memoryProofScanCostReading{Untimed: 1},
		Routes:      map[string]memoryProofRouteCostReading{"github": {Reads: memoryProofScanCostReading{Untimed: 1}, AttributionIncomplete: incomplete}},
		CgroupError: "invalid counter",
	}
	since := now.since(before)
	require.Zero(t, since.Routes["github"].Reads.Untimed, "this window added no untimed read")
	require.Equal(t, incomplete, since.Routes["github"].AttributionIncomplete, "an earlier untimed read can still overlap this window")
	require.Nil(t, since.Cgroup)
	require.Equal(t, "baseline cpu.stat: permission denied; current cpu.stat: invalid counter", since.CgroupError)
	now.Cgroup, now.CgroupError = map[string]uint64{"usage_usec": 13}, ""
	since = now.since(before)
	require.Nil(t, since.Cgroup)
	require.Equal(t, "baseline cpu.stat: permission denied", since.CgroupError)
	before.CgroupError = ""
	since = now.since(before)
	require.Nil(t, since.Cgroup)
	require.Equal(t, "baseline cpu.stat: no counters available", since.CgroupError)
}

func TestAMemoryProofReportStorageDoesNotAllocateWhileFilling(t *testing.T) {
	// Not parallel: testing.AllocsPerRun measures process allocations and sets GOMAXPROCS.
	for _, test := range []struct {
		name           string
		stages, rounds int
	}{
		{name: "calibration", stages: 3},
		{name: "churn", stages: 20, rounds: 20},
	} {
		t.Run(test.name, func(t *testing.T) {
			reports := newMemoryProofReportStorage(test.stages, test.rounds)
			var counts memoryProofLeaderReads
			counts.observe(delivery.GitHub, "request", 0)
			counts.observe(delivery.GitHub, "response", 100)
			counts.observe(delivery.GitHub, "decoded", 100)
			counts.observe(delivery.Slack, "request", 0)
			counts.observe(delivery.Slack, "response", 0)
			at := time.Unix(0, 0)
			occupancy := memoryProofConcurrentOccupancy{armed: at}
			occupancy.observe(at.Add(time.Millisecond), [2]int64{1, 1}, int64(held.RefreshReadsPerRoute))
			occupancy.observe(at.Add(2*time.Millisecond), [2]int64{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute}, int64(held.RefreshReadsPerRoute))
			require.True(t, occupancy.observe(at.Add(52*time.Millisecond), [2]int64{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute}, int64(held.RefreshReadsPerRoute)))
			var read memoryProofReading
			allocations := testing.AllocsPerRun(10, func() {
				read.RefreshStages, read.Churn = reports.Stages[:0], reports.Churn[:0]
				for range reports.Stages {
					first, full := occupancy.times()
					read.RefreshStages = append(read.RefreshStages, memoryProofRefreshStage{
						Stage: "decoded", Peak: [2]int64{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute},
						TimeToFirstReads: first, TimeToFullOccupancy: full, ConcurrentFull: true, LeaderReads: counts.fixedSnapshot(),
					})
				}
				for i := range reports.Churn {
					first, full := occupancy.times()
					read.Churn = append(read.Churn, memoryProofChurn{
						Round: i + 1, Changes: memoryProofChurnChanges, RefreshPeak: [2]int64{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute},
						TimeToFirstReads: first, TimeToFullOccupancy: full, ConcurrentFull: true, LeaderReads: counts.fixedSnapshot(),
					})
				}
			})
			require.Zero(t, allocations, "numeric timing/counter payloads and preallocated report arrays must not grow while measured")
			runtime.KeepAlive(read)
			runtime.KeepAlive(reports)
		})
	}
}

func TestAMemoryProofAdminMarshalPeakIncludesIdlePoolGenerations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		element, want uint64
	}{
		{1024, 62976},
		{1 << 20, 12895488},
	} {
		require.Equal(t, test.want, memoryProofAdminMarshalPeak(test.element), "active encoding must coexist with both generations of two Ps' idle buffers")
	}
}

// The admin element bound covers the longest records the held bucket accepts: an inline and a
// bodyless record whose sender's id, all '<', fills the stored value up to stores.LargestMessage.
func TestAMemoryProofAdminElementBoundCoversTheLargestAcceptedRecords(t *testing.T) {
	t.Parallel()
	bound := memoryProofAdminElementBound(t)
	encodedBound, materializedBound := memoryProofHeldRecordBounds(t)
	for _, shape := range []struct {
		name string
		body []byte
	}{
		{"short inline", []byte(`{}`)},
		{"maximum inline", bytes.Repeat([]byte("x"), delivery.InlineLimit)},
		{"bodyless", bytes.Repeat([]byte("x"), delivery.InlineLimit+1)},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			one := len(memoryProofEncode(t, memoryProofRecord(delivery.GitHub, "<", "push", shape.body, memoryProofReceived)))
			sender := strings.Repeat("<", stores.LargestMessage-one+1)
			var r held.Record
			var encoded int
			for {
				r = memoryProofRecord(delivery.GitHub, sender, "push", shape.body, memoryProofReceived)
				encoded = len(memoryProofEncode(t, r))
				if encoded <= stores.LargestMessage {
					break
				}
				sender = sender[encoded-stores.LargestMessage:]
			}
			require.Greater(t, encoded, stores.LargestMessage-8, "the sender's id does not fill the stored value")
			var decoded held.Record
			require.NoError(t, gob.NewDecoder(bytes.NewReader(memoryProofEncode(t, r))).Decode(&decoded))
			require.Equal(t, r, decoded)
			require.LessOrEqual(t, uint64(encoded), encodedBound, "sampled inline lengths cannot bound near-limit metadata")
			require.LessOrEqual(t, uint64(len(decoded.Delivery.SenderID)+len(decoded.Delivery.Body))+uint64(reflect.TypeFor[held.Record]().Size()), materializedBound, "decoded metadata and body do not share the encoded value")
			data, err := json.Marshal(decoded)
			require.NoError(t, err)
			require.LessOrEqual(t, uint64(len(data)), bound, "the record's JSON element is longer than the admin element bound")
		})
	}
}
