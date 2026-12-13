//go:build unix

package sweep_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/logtest"
)

// recordProbe observes the GUID decisions, not the bytes a whole page transfers. Each fixture
// attempt in the page ledger has a distinct GUID, so these reads identify examined attempts.
// Faults use the existing bus.NewKeyValue seam, never a production-only test hook.
type recordProbe struct {
	nats.KeyValue
	mu     sync.Mutex
	reads  []string
	before func(op, key string) error
}

func (p *recordProbe) check(op, key string) error {
	p.mu.Lock()
	if op == "get" && strings.HasPrefix(key, "guid.") {
		p.reads = append(p.reads, strings.TrimPrefix(key, "guid."))
	}
	before := p.before
	p.mu.Unlock()
	if before != nil {
		return before(op, key)
	}
	return nil
}
func (p *recordProbe) Get(key string) (nats.KeyValueEntry, error) {
	if err := p.check("get", key); err != nil {
		return nil, err
	}
	return p.KeyValue.Get(key)
}
func (p *recordProbe) Put(key string, data []byte) (uint64, error) {
	if err := p.check("put", key); err != nil {
		return 0, err
	}
	return p.KeyValue.Put(key, data)
}
func (p *recordProbe) Create(key string, data []byte) (uint64, error) {
	if err := p.check("create", key); err != nil {
		return 0, err
	}
	return p.KeyValue.Create(key, data)
}
func (p *recordProbe) Update(key string, data []byte, last uint64) (uint64, error) {
	if err := p.check("update", key); err != nil {
		return 0, err
	}
	return p.KeyValue.Update(key, data, last)
}

// watching wraps inner, the records bucket's jetstream handle, so that the writes the sweep sends
// under its caller's context through it (bus.KeyValue.CreateWithin, UpdateWithin, PutWithin) take
// the probe's check as its legacy writes do: probedSweeper installs both.
func (p *recordProbe) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return recordProbeJS{KeyValue: inner, probe: p}
}

// recordProbeJS is recordProbe's jetstream twin.
type recordProbeJS struct {
	jetstream.KeyValue
	probe *recordProbe
}

func (j recordProbeJS) Put(ctx context.Context, key string, data []byte) (uint64, error) {
	if err := j.probe.check("put", key); err != nil {
		return 0, err
	}
	return j.KeyValue.Put(ctx, key, data)
}
func (j recordProbeJS) Create(ctx context.Context, key string, data []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := j.probe.check("create", key); err != nil {
		return 0, err
	}
	return j.KeyValue.Create(ctx, key, data, opts...)
}
func (j recordProbeJS) Update(ctx context.Context, key string, data []byte, last uint64) (uint64, error) {
	if err := j.probe.check("update", key); err != nil {
		return 0, err
	}
	return j.KeyValue.Update(ctx, key, data, last)
}
func (p *recordProbe) reset() { p.mu.Lock(); defer p.mu.Unlock(); p.reads = nil }
func (p *recordProbe) examined(attempts []logAttempt) []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := map[string]int64{}
	for _, d := range attempts {
		ids[d.GUID] = d.ID
	}
	seen := map[string]bool{}
	var result []int64
	for _, guid := range p.reads {
		if id, listed := ids[guid]; listed && !seen[guid] {
			result = append(result, id)
			seen[guid] = true
		}
	}
	return result
}

func probedSweeper(t *testing.T, rig *sweepRig, holder string, probe *recordProbe) *sweep.Sweeper {
	t.Helper()
	hook := rig.hook
	if len(hook.Installations) == 0 {
		hook.Installations = map[string]int64{"example-account": 123}
	}
	s, err := sweep.New(sweep.Config{Hook: hook, GitHub: rig.proxy, APIBase: rig.apiBase, Lease: rig.lease(t, holder), State: rig.state,
		Records: bus.NewKeyValue(probe, probe.watching(rig.records.WatchHandle()), rig.records.Streams()), Clock: rig.clock, Logger: slog.New(slog.NewJSONHandler(rig.logs, nil))})
	require.NoError(t, err)
	return s
}

type pageTransfer struct {
	URL    string
	IDs    []int64
	Status int
}
type cursorPages struct {
	mu        sync.Mutex
	attempts  []logAttempt
	pageSizes []int
	transfers []pageTransfer
	posts     []int64
	base      string
	failPage  int
	afterPage func(int)
}

func (f *cursorPages) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if id, post := redeliveryID(r); post {
		n, _ := strconv.ParseInt(id, 10, 64)
		f.posts = append(f.posts, n)
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if r.Method != http.MethodGet || r.URL.Path != listPath {
		f.mu.Unlock()
		githubtest.Unexpected(t, w, r)
		return
	}
	page, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Query().Get("cursor"), "c"))
	require.Equal(t, "100", r.URL.Query().Get("per_page"), "real maximum-size page requests")
	start := 0
	for i := range page {
		size := 100
		if i < len(f.pageSizes) {
			size = f.pageSizes[i]
		}
		start += size
	}
	size := 100
	if page < len(f.pageSizes) {
		size = f.pageSizes[page]
	}
	start = min(start, len(f.attempts))
	end := min(start+size, len(f.attempts))
	items := slices.Clone(f.attempts[start:end])
	status := http.StatusOK
	if f.failPage == page+1 {
		status = http.StatusServiceUnavailable
	}
	ids := make([]int64, 0, len(items))
	for _, d := range items {
		ids = append(ids, d.ID)
	}
	if status != http.StatusOK {
		ids = nil
	}
	f.transfers = append(f.transfers, pageTransfer{URL: f.base + r.URL.RequestURI(), IDs: ids, Status: status})
	if end < len(f.attempts) {
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=100&cursor=c%d>; rel="next"`, f.base, listPath, page+1))
	}
	after := f.afterPage
	f.mu.Unlock()
	w.WriteHeader(status)
	if status == http.StatusOK {
		require.NoError(t, json.NewEncoder(w).Encode(nonNilAttempts(items)))
	} else {
		_, _ = w.Write([]byte(`{"message":"listing unavailable"}`))
	}
	if after != nil {
		after(page)
	}
}
func serveCursorPages(t *testing.T, rig *sweepRig, attempts []logAttempt) *cursorPages {
	t.Helper()
	f := &cursorPages{attempts: attempts}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) }})
	f.base = server.URL
	rig.apiBase, rig.proxy = server.URL, newStandIn(server.Client().Transport, rig.clock)
	return f
}
func (f *cursorPages) reset() { f.mu.Lock(); defer f.mu.Unlock(); f.transfers, f.posts = nil, nil }
func (f *cursorPages) ledger(t *testing.T, examined []int64) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, err := json.Marshal(struct {
		Transfers []pageTransfer
		Examined  []int64
		POSTs     []int64
	}{f.transfers, examined, f.posts})
	require.NoError(t, err)
	t.Logf("request ledger: %s", raw)
}
func fixtureAttempt(id int, at time.Time, failed bool) logAttempt {
	status, code := "OK", http.StatusOK
	if failed {
		status, code = "Invalid HTTP Response: 503", http.StatusServiceUnavailable
	}
	return logAttempt{ID: int64(id), GUID: fmt.Sprintf("c0000000-0000-4000-8000-%012d", id), DeliveredAt: at, Status: status, StatusCode: code, Event: "push", RepositoryID: 456}
}
func rawCursor(t *testing.T, rig *sweepRig) []byte {
	t.Helper()
	entry, err := rig.records.Get("cursor")
	require.NoError(t, err)
	return slices.Clone(entry.Value())
}
func cursorAt(t *testing.T, rig *sweepRig) time.Time {
	t.Helper()
	var c struct {
		At time.Time `json:"at"`
	}
	require.NoError(t, json.Unmarshal(rawCursor(t, rig), &c))
	return c.At
}
func writeCursorAt(t *testing.T, rig *sweepRig, at time.Time, indexed bool) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"at": at, "indexed": indexed})
	require.NoError(t, err)
	_, err = rig.records.Put("cursor", raw)
	require.NoError(t, err)
}

func TestTheAppSweepListsOnlyItsCursorWindow(t *testing.T) {
	t.Parallel()
	t.Run("two scheduled complete passes over 66 minutes", func(t *testing.T) {
		t.Parallel()
		start := withinTheKeep
		rig := newSweepRig(t, proctest.FirstApp.Hook, start)
		var attempts []logAttempt
		for i := range 660 {
			attempts = append(attempts, fixtureAttempt(10000+i, start.Add(-time.Duration(i)*6*time.Second), i == 0))
		}
		f := serveCursorPages(t, rig, attempts)
		probe := &recordProbe{KeyValue: rig.records.Legacy()}
		s := probedSweeper(t, rig, "cursor-holder", probe)
		pass(t, s)
		want := make([]int64, len(attempts))
		for i, d := range attempts {
			want[i] = d.ID
		}
		require.Equal(t, want, probe.examined(attempts), "first scan examines all retained attempts")
		require.Len(t, f.transfers, 7)
		require.Len(t, f.transfers[6].IDs, 60)
		require.Equal(t, []int64{10000}, f.posts)
		require.Equal(t, start, cursorAt(t, rig))
		f.ledger(t, probe.examined(attempts))
		f.reset()
		probe.reset()
		rig.clock.Advance(sweep.Interval)
		pass(t, s)
		if len(f.transfers) != 1 {
			t.Errorf("the boundary page is the last actual GET: got %d listing requests, want 1", len(f.transfers))
		}
		require.Len(t, f.transfers[0].IDs, 100, "count the whole transferred page, not its eligible prefix")
		require.Equal(t, f.base+listPath+"?per_page=100", f.transfers[0].URL)
		require.Equal(t, want[:21], probe.examined(attempts), "include equality at cursor minus two minutes, exclude strictly older attempts")
		require.Equal(t, []int64{10000}, f.posts)
		f.ledger(t, probe.examined(attempts))
	})
	t.Run("sparse boundary page", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
		writeCursorAt(t, rig, withinTheKeep, true)
		var attempts []logAttempt
		for i := range 202 {
			at := withinTheKeep.Add(-time.Minute)
			if i >= 100 {
				at = withinTheKeep.Add(-3 * time.Minute)
			}
			attempts = append(attempts, fixtureAttempt(20000+i, at, false))
		}
		f := serveCursorPages(t, rig, attempts)
		f.pageSizes = []int{100, 1, 100, 1}
		probe := &recordProbe{KeyValue: rig.records.Legacy()}
		pass(t, probedSweeper(t, rig, "sparse", probe))
		require.Len(t, f.transfers, 2, "never fetch the page after a sparse boundary")
		require.Len(t, f.transfers[1].IDs, 1)
		require.Len(t, probe.examined(attempts), 100)
		require.Empty(t, f.posts)
		f.ledger(t, probe.examined(attempts))
	})
	t.Run("incomplete pass replays actual pages", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
		writeCursorAt(t, rig, withinTheKeep.Add(-time.Hour), true)
		old := rawCursor(t, rig)
		var attempts []logAttempt
		for i := range 201 {
			attempts = append(attempts, fixtureAttempt(30000+i, withinTheKeep.Add(-time.Minute), false))
		}
		f := serveCursorPages(t, rig, attempts)
		f.failPage = 2
		probe := &recordProbe{KeyValue: rig.records.Legacy()}
		s := probedSweeper(t, rig, "replay", probe)
		_, err := s.Pass(t.Context())
		require.ErrorContains(t, err, "status 503")
		require.Equal(t, old, rawCursor(t, rig))
		require.Len(t, f.transfers, 2)
		require.Empty(t, probe.examined(attempts))
		f.failPage = 0
		pass(t, s)
		require.Len(t, f.transfers, 5, "two failed-pass GETs plus all three retry GETs")
		require.Equal(t, f.transfers[0].URL, f.transfers[2].URL, "the replay transfers page one again")
		require.Len(t, probe.examined(attempts), 201)
		f.ledger(t, probe.examined(attempts))
	})
}

type durableResult struct {
	Attempts         int        `json:"attempts"`
	Refusals         int        `json:"refusals"`
	LastAttemptAt    time.Time  `json:"last_attempt_at"`
	NextAttemptAt    time.Time  `json:"next_attempt_at"`
	FirstDeliveredAt time.Time  `json:"first_delivered_at"`
	Delivered        bool       `json:"delivered"`
	Expired          bool       `json:"expired"`
	Delivery         logAttempt `json:"delivery"`
	Pending          string     `json:"pending"`
}

func resultOf(t *testing.T, rig *sweepRig, guid string) durableResult {
	t.Helper()
	entry, err := rig.records.Get(sweep.RecordKey(guid))
	require.NoError(t, err)
	var result durableResult
	require.NoError(t, json.Unmarshal(entry.Value(), &result))
	return result
}

func TestListedRedeliveryResultsSurviveTheCursorAndRestart(t *testing.T) {
	t.Parallel()
	for _, success := range []bool{true, false} {
		name := "repeated failure"
		if success {
			name = "successful later attempt before due"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := withinTheKeep
			rig := newSweepRig(t, proctest.FirstApp.Hook, start)
			original := fixtureAttempt(40000, start.Add(-time.Hour), true)
			f := serveCursorPages(t, rig, []logAttempt{original})
			pass(t, rig.sweeper(t, "first-holder"))
			initial := resultOf(t, rig, original.GUID)
			require.Equal(t, 1, initial.Attempts)
			require.False(t, initial.Delivered, "POST acceptance is not receiver success")
			// Reach a long existing backoff using ordinary accepted requests, without changing the
			// retry schedule, so the listed result arrives well before its next retry is due.
			for i := range 5 {
				rig.clock.Set(initial.NextAttemptAt)
				s := rig.sweeper(t, fmt.Sprintf("backoff-%d", initial.Attempts+initial.Refusals))
				pass(t, s)
				initial = resultOf(t, rig, original.GUID)
				require.Equal(t, i+2, initial.Attempts+initial.Refusals, "every due-index pass must make its next request")
			}
			listedAt := rig.clock.Now().Add(sweep.Interval)
			rig.clock.Set(listedAt)
			later := fixtureAttempt(40001, listedAt, !success)
			later.GUID, later.Redelivery = original.GUID, true
			f.attempts = []logAttempt{later, original}
			before := len(f.posts)
			pass(t, rig.sweeper(t, "outcome-holder"))
			stored := resultOf(t, rig, original.GUID)
			require.Equal(t, initial.Attempts, stored.Attempts)
			require.Equal(t, initial.Refusals, stored.Refusals)
			require.Equal(t, initial.NextAttemptAt, stored.NextAttemptAt, "observing a result does not reset backoff")
			require.Equal(t, original.DeliveredAt, stored.FirstDeliveredAt, "observing a redelivery does not reset the three-day lifetime")
			require.Equal(t, later.ID, stored.Delivery.ID, "the listed attempt, not merely the GUID's old status, is durable")
			require.Equal(t, success, stored.Delivered)
			require.Len(t, f.posts, before, "the result arrived before its next retry")
			require.Equal(t, listedAt, cursorAt(t, rig))
			// A new process, then complete passes move the listing window beyond this result.
			rig.clock.Advance(sweep.Interval)
			restarted := rig.sweeper(t, "replacement-holder")
			pass(t, restarted)
			rig.clock.Advance(sweep.Interval)
			pass(t, restarted)
			f.attempts = []logAttempt{original}
			rig.clock.Set(initial.NextAttemptAt)
			pass(t, restarted)
			if success {
				require.Len(t, f.posts, before, "a successful delivery survived restart and the cursor; no further POST")
				require.True(t, resultOf(t, rig, original.GUID).Delivered)
				// Force the old failure through an overlapping recovery listing, not just behind
				// the cutoff: even this cannot reopen the newer durable success.
				writeCursorAt(t, rig, original.DeliveredAt, true)
				pass(t, restarted)
				require.Len(t, f.posts, before, "an older overlapping failure cannot reopen success")
			} else {
				require.Len(t, f.posts, before+1, "due-index work is independent of the listing cutoff")
				require.Equal(t, later.ID, f.posts[len(f.posts)-1], "retry the newest retained failed attempt")
				require.Equal(t, original.DeliveredAt, resultOf(t, rig, original.GUID).FirstDeliveredAt)
				rig.clock.Set(original.DeliveredAt.Add(sweep.Keep))
				report := pass(t, restarted)
				require.Equal(t, 1, report.GaveUp, "a later failed attempt does not extend the original three-day lifetime")
				require.Len(t, f.posts, before+1)
			}
			f.ledger(t, nil)
		})
	}
	t.Run("durable transient POST refusal permits cursor commit", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
		d := fixtureAttempt(41000, withinTheKeep.Add(-time.Hour), true)
		f := serveCursorPages(t, rig, []logAttempt{d})
		rig.proxy.refuseRedelivery = func(string) bool { return true }
		pass(t, rig.sweeper(t, "refused"))
		stored := resultOf(t, rig, d.GUID)
		require.Equal(t, 1, stored.Refusals)
		require.False(t, stored.Delivered)
		require.False(t, stored.Expired)
		require.Equal(t, withinTheKeep, cursorAt(t, rig))
		require.Empty(t, f.posts, "the proxy refused before upstream")
		rig.clock.Set(stored.NextAttemptAt)
		rig.proxy.refuseRedelivery = nil
		f.attempts = nil
		pass(t, rig.sweeper(t, "refused-restarted"))
		require.Equal(t, []int64{d.ID}, f.posts, "the first due pass after restart retains the refused obligation")
		f.ledger(t, nil)
	})
}

func TestTheAppSweepKeepsItsRecoveryWindowAndCursor(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first scan", "gap recovery"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
			if name == "gap recovery" {
				writeCursorAt(t, rig, withinTheKeep.Add(-48*time.Hour), true)
			}
			var attempts []logAttempt
			for i := range 301 {
				attempts = append(attempts, fixtureAttempt(50000+i, withinTheKeep.Add(-time.Duration(i)*sweep.Keep/300), i == 290 && name == "first scan" || i == 190 && name == "gap recovery"))
			}
			f := serveCursorPages(t, rig, attempts)
			probe := &recordProbe{KeyValue: rig.records.Legacy()}
			pass(t, probedSweeper(t, rig, "recovery", probe))
			want := int64(50290)
			if name == "gap recovery" {
				want = 50190
			}
			require.Equal(t, []int64{want}, f.posts, "an old retained failure outside either short now-relative window must be retried")
			if name == "first scan" {
				require.Len(t, f.transfers, 4)
				require.Len(t, probe.examined(attempts), 301)
			} else {
				require.Len(t, f.transfers, 3)
				require.Len(t, probe.examined(attempts), 201)
			}
			f.ledger(t, probe.examined(attempts))
		})
	}
	for _, claimed := range []bool{false, true} {
		t.Run(fmt.Sprintf("complete legacy GUID recovery/claim=%t", claimed), func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
			writeCursorAt(t, rig, withinTheKeep.Add(-time.Minute), true)
			legacy := fixtureAttempt(52000, withinTheKeep.Add(-24*time.Hour), true)
			raw, err := json.Marshal(map[string]any{"attempts": 0, "refusals": 0, "delivery": legacy, "in_flight": claimed, "claimed_at": withinTheKeep})
			require.NoError(t, err)
			revision, err := rig.records.Put(sweep.RecordKey(legacy.GUID), raw)
			require.NoError(t, err)
			f := serveCursorPages(t, rig, nil)
			s := rig.sweeper(t, "legacy-recovery")
			pass(t, s)
			if claimed {
				entry, err := rig.records.Get(sweep.RecordKey(legacy.GUID))
				require.NoError(t, err)
				require.Equal(t, revision, entry.Revision(), "index recovery must not take a live claimant's revision")
				require.Equal(t, raw, entry.Value())
				_, err = rig.records.Get(sweep.PendingKey(withinTheKeep.Add(time.Minute), legacy.GUID))
				require.NoError(t, err)
				require.Empty(t, f.posts)
				rig.clock.Advance(time.Minute)
				pass(t, s)
			}
			require.Equal(t, []int64{legacy.ID}, f.posts, "recover an unindexed obligation omitted by the cursor and listing")
			require.Equal(t, legacy.DeliveredAt, resultOf(t, rig, legacy.GUID).FirstDeliveredAt)
			f.ledger(t, nil)
		})
	}
	// A corrupt GUID record keeps the pass incomplete without stopping valid work. Each row reaches
	// the record by one path alone: the due index of a sweeper whose recovery marker is fresh, or
	// the complete recovery of a newly started sweeper when the record has no index entry.
	for _, reached := range []string{"due index", "complete recovery"} {
		t.Run("corrupt GUID record beside valid due work/"+reached, func(t *testing.T) {
			t.Parallel()
			start := withinTheKeep
			rig := newSweepRig(t, proctest.FirstApp.Hook, start)
			valid := fixtureAttempt(53000, start.Add(-time.Hour), true)
			f := serveCursorPages(t, rig, []logAttempt{valid})
			first := rig.sweeper(t, "corrupt-first")
			pass(t, first)
			require.Equal(t, []int64{valid.ID}, f.posts)
			due := resultOf(t, rig, valid.GUID).NextAttemptAt
			old := rawCursor(t, rig)
			const corrupt = "c0000000-0000-4000-8000-00000000dead"
			_, err := rig.records.Put(sweep.RecordKey(corrupt), []byte("{"))
			require.NoError(t, err)
			corruptEntry := sweep.PendingKey(start.Add(time.Minute), corrupt)
			if reached == "due index" {
				_, err = rig.records.Put(corruptEntry, nil)
				require.NoError(t, err)
			}
			// The valid record's retry is due, and its attempt is older than the listing cutoff.
			rig.clock.Set(due)
			listedNew := fixtureAttempt(53001, due, true)
			f.attempts = []logAttempt{listedNew, valid}
			swept := first
			if reached == "complete recovery" {
				swept = rig.sweeper(t, "corrupt-replacement")
			}
			before := len(f.posts)
			report := rig.passAtPace(t, swept)
			require.Equal(t, 2, report.Asked)
			require.ElementsMatch(t, []int64{valid.ID, listedNew.ID}, f.posts[before:], "valid due and listed work continues beside a corrupt record")
			require.Equal(t, 2, resultOf(t, rig, valid.GUID).Attempts)
			require.Equal(t, 1, resultOf(t, rig, listedNew.GUID).Attempts)
			require.Equal(t, old, rawCursor(t, rig), "a corrupt record keeps the exact old cursor")
			lines := passLines(t, rig)
			require.Equal(t, false, lines[len(lines)-1]["complete"], "the pass beside a corrupt record is complete: %v", lines[len(lines)-1])
			stored, err := rig.records.Get(sweep.RecordKey(corrupt))
			require.NoError(t, err)
			require.Equal(t, []byte("{"), stored.Value(), "the sweep wrote over a record it could not read")
			if reached == "due index" {
				_, err = rig.records.Get(corruptEntry)
				require.NoError(t, err, "the corrupt record's entry was dropped as a stray")
			}
			_, logged := logtest.LineWhere(logtest.JSONLines(t, rig.logs.String()), func(line map[string]any) bool {
				return line["level"] == "ERROR" && line["guid"] == corrupt
			})
			require.True(t, logged, "no ERROR line names the corrupt record: %s", rig.logs.String())

			// Once the corrupt record is gone, the next complete pass moves the cursor again.
			require.NoError(t, rig.records.Delete(sweep.RecordKey(corrupt)))
			if reached == "due index" {
				require.NoError(t, rig.records.Delete(corruptEntry))
			}
			rig.clock.Advance(sweep.Interval)
			next := rig.clock.Now()
			rig.passAtPace(t, swept)
			require.Equal(t, next, cursorAt(t, rig), "the cursor stays stuck after the corrupt record is gone")
			f.ledger(t, nil)
		})
	}

	for _, fault := range []string{"failed listing", "cancellation", "lost lease", "index recovery failure", "partial index recovery scan", "required record-write failure", "required record-write CAS conflict", "required listed-result write failure", "cancellation between index and record", "complete empty pass", "cancellation just before empty commit"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
			earlier := fixtureAttempt(51000, withinTheKeep.Add(-time.Hour), true)
			f := serveCursorPages(t, rig, []logAttempt{earlier})
			probe := &recordProbe{KeyValue: rig.records.Legacy()}
			s := probedSweeper(t, rig, "fenced-holder", probe)
			pass(t, s)
			old := rawCursor(t, rig)
			saved, err := rig.records.Get(sweep.RecordKey(earlier.GUID))
			require.NoError(t, err)
			rig.clock.Advance(time.Minute)
			start := rig.clock.Now()
			a := fixtureAttempt(51001, start, true)
			b := fixtureAttempt(51002, start.Add(-time.Second), true)
			f.attempts = []logAttempt{a, b}
			f.reset()
			probe.reset()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch fault {
			case "failed listing":
				f.failPage = 1
			case "cancellation":
				probe.before = func(op, key string) error {
					if op == "get" && key == sweep.RecordKey(b.GUID) {
						cancel()
					}
					return nil
				}
			case "lost lease":
				probe.before = func(op, key string) error {
					if op == "get" && key == sweep.RecordKey(b.GUID) {
						rig.clock.Advance(sweep.LeaseTerm)
					}
					return nil
				}
			case "index recovery failure":
				legacy := durableResult{Delivery: fixtureAttempt(51003, start.Add(-24*time.Hour), true)}
				raw, err := json.Marshal(legacy)
				require.NoError(t, err)
				_, err = rig.records.Put(sweep.RecordKey(legacy.Delivery.GUID), raw)
				require.NoError(t, err)
				writeCursorAt(t, rig, cursorAt(t, rig), false)
				old = rawCursor(t, rig)
				probe.before = func(op, key string) error {
					if op == "put" && strings.HasSuffix(key, legacy.Delivery.GUID) {
						return errors.New("planted recovery index refusal")
					}
					return nil
				}
			case "required record-write failure", "required record-write CAS conflict":
				probe.before = func(op, key string) error {
					if op == "create" && key == sweep.RecordKey(b.GUID) {
						if fault == "required record-write CAS conflict" {
							return nats.ErrKeyExists
						}
						return errors.New("planted required outcome refusal")
					}
					return nil
				}
			case "required listed-result write failure":
				b.GUID, b.Status, b.StatusCode = earlier.GUID, "OK", http.StatusOK
				f.attempts = []logAttempt{a, b}
				probe.before = func(op, key string) error {
					if op == "update" && key == sweep.RecordKey(b.GUID) {
						return errors.New("planted listed success write refusal")
					}
					return nil
				}
			case "partial index recovery scan":
				_, err = rig.records.Put(sweep.RecordKey("unreadable-legacy"), []byte("{"))
				require.NoError(t, err)
				writeCursorAt(t, rig, cursorAt(t, rig), false)
				old = rawCursor(t, rig)
			case "cancellation between index and record":
				probe.before = func(op, key string) error {
					if op == "put" && strings.HasSuffix(key, a.GUID) {
						cancel()
					}
					return nil
				}
			case "complete empty pass":
				f.attempts = nil
			case "cancellation just before empty commit":
				f.attempts = nil
				writeCursorAt(t, rig, cursorAt(t, rig), false)
				old = rawCursor(t, rig)
				probe.before = func(op, key string) error {
					if op == "put" && key == "index" {
						cancel()
					}
					return nil
				}
			}
			outcome := rig.passMovingContext(t, s, ctx)
			if fault == "complete empty pass" {
				require.NoError(t, outcome.err)
				require.Equal(t, start, cursorAt(t, rig))
			} else {
				require.Equal(t, old, rawCursor(t, rig), "the exact old cursor survives %s", fault)
			}
			if fault == "failed listing" || fault == "cancellation" || fault == "lost lease" || fault == "cancellation just before empty commit" {
				require.Error(t, outcome.err)
			}
			retained, err := rig.records.Get(sweep.RecordKey(earlier.GUID))
			require.NoError(t, err)
			require.Equal(t, saved.Value(), retained.Value(), "earlier completed writes survive this failure")
			if strings.HasPrefix(fault, "required record-write") || fault == "required listed-result write failure" || fault == "index recovery failure" || fault == "partial index recovery scan" {
				require.Equal(t, 1, resultOf(t, rig, a.GUID).Attempts, "the pass preserves another completed outcome")
			}
			f.ledger(t, probe.examined(f.attempts))
		})
	}
}

func TestTheAppSweepCursorUsesPassStartWithMidPassArrivals(t *testing.T) {
	t.Parallel()
	start := withinTheKeep
	rig := newSweepRig(t, proctest.FirstApp.Hook, start)
	var initial []logAttempt
	for i := range 130 {
		initial = append(initial, fixtureAttempt(60000+i, start.Add(-10*time.Minute-time.Duration(i)*time.Second), true))
	}
	f := serveCursorPages(t, rig, initial)
	arrival := fixtureAttempt(61000, start.Add(time.Second), true)
	var once sync.Once
	var arrived []logAttempt
	f.afterPage = func(page int) {
		if page == 0 {
			once.Do(func() { rig.clock.Advance(time.Second); arrived = append(arrived, arrival) })
		}
	}
	probe := &recordProbe{KeyValue: rig.records.Legacy()}
	s := probedSweeper(t, rig, "long-pass", probe)
	report := rig.passAtPace(t, s)
	require.Equal(t, []logAttempt{arrival}, arrived, "the provider records the arrival just after the first page, but the remaining pages use their original snapshot")
	require.Equal(t, 130, report.Asked)
	require.Len(t, f.posts, 130)
	require.Equal(t, start, cursorAt(t, rig), "the cursor is pass START, not end")
	require.True(t, rig.clock.Now().After(arrival.DeliveredAt.Add(2*time.Minute)), "the paced pass must be long enough to expose a pass-end cursor")
	f.ledger(t, probe.examined(initial))
	f.mu.Lock()
	f.attempts = append(arrived, initial...)
	f.afterPage = nil
	f.mu.Unlock()
	f.reset()
	probe.reset()
	rig.clock.Advance(sweep.Interval)
	rig.passAtPace(t, s)
	require.Contains(t, f.posts, arrival.ID, "the next pass retries the arrival omitted from the first pass's remaining pages")
	require.Contains(t, probe.examined(f.attempts), arrival.ID)
	f.ledger(t, probe.examined(f.attempts))
	old := rawCursor(t, rig)
	f.reset()
	probe.reset()
	f.failPage = 1
	rig.clock.Advance(sweep.Interval)
	f.afterPage = func(int) { rig.clock.Advance(5 * time.Second) }
	failedStart := rig.clock.Now()
	outcome := rig.passMoving(t, s)
	require.Error(t, outcome.err)
	require.Equal(t, old, rawCursor(t, rig), "a failed long pass writes neither its start nor its end")
	require.NotEqual(t, failedStart, cursorAt(t, rig))
	require.NotEqual(t, rig.clock.Now(), cursorAt(t, rig))
	f.ledger(t, probe.examined(f.attempts))
}
