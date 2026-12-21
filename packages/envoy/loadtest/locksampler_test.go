package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"log"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/gosource"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSummarizeUngranted(t *testing.T) {
	commit := func(query, blocker string) lockWait {
		return lockWait{locktype: "advisory", target: "commit_order_lock", mode: "ExclusiveLock", query: query, blockerQuery: blocker}
	}
	notify := lockWait{locktype: "object", target: "notify_commit_lock", mode: "AccessExclusiveLock", query: "COMMIT", blockerQuery: "COMMIT"}
	row := lockWait{locktype: "transactionid", target: "row_wait", mode: "ShareLock", query: "update issues", blockerQuery: ""}
	samples := []ungrantedSample{
		{},
		{waits: []lockWait{commit("insert into events", "select pg_advisory_xact_lock"), commit("insert into events", "select pg_advisory_xact_lock"), notify}},
		{waits: []lockWait{commit("insert into events", "COMMIT")}},
		{waits: []lockWait{commit("select pg_advisory_xact_lock", "COMMIT"), commit("insert into events", "COMMIT"), commit("insert into events", "COMMIT"), row}},
	}

	got := summarizeUngranted(samples, 0)

	want := ungrantedSummary{
		Samples:      4,
		ShareWithAny: 0.75,
		IntervalS:    ungrantedLockInterval.Seconds(),
		Groups: []ungrantedGroup{
			{
				LockType: "advisory", Target: "commit_order_lock", Mode: "ExclusiveLock",
				// Waiters per sample: 0, 2, 1, 3.
				WaitersP50: 1, WaitersMax: 3, ShareWithWaiter: 0.75,
				TopPairs: []waitPair{
					{WaiterQuery: "insert into events", BlockerQuery: "COMMIT", Count: 3},
					{WaiterQuery: "insert into events", BlockerQuery: "select pg_advisory_xact_lock", Count: 2},
					{WaiterQuery: "select pg_advisory_xact_lock", BlockerQuery: "COMMIT", Count: 1},
				},
			},
			// One sample each: the tie orders by lock type.
			{
				LockType: "object", Target: "notify_commit_lock", Mode: "AccessExclusiveLock",
				WaitersP50: 0, WaitersMax: 1, ShareWithWaiter: 0.25,
				TopPairs: []waitPair{{WaiterQuery: "COMMIT", BlockerQuery: "COMMIT", Count: 1}},
			},
			{
				LockType: "transactionid", Target: "row_wait", Mode: "ShareLock",
				WaitersP50: 0, WaitersMax: 1, ShareWithWaiter: 0.25,
				TopPairs: []waitPair{{WaiterQuery: "update issues", BlockerQuery: "", Count: 1}},
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("summary\n got %+v\nwant %+v", got, want)
	}
}

func TestSummarizeUngrantedWithNoSamples(t *testing.T) {
	got := summarizeUngranted(nil, 0)
	if got.Samples != 0 || got.ShareWithAny != 0 || got.Groups == nil || len(got.Groups) != 0 {
		t.Fatalf("summary %+v, want 0 samples and an empty, non-nil group list", got)
	}
}

// TestLockSamplerCountsAFailedConnect: an ungranted-lock sampler that never connects has no sample
// and one failed read, and its table row shows "-" with the mark "(1 failed read)".
func TestLockSamplerCountsAFailedConnect(t *testing.T) {
	var logged logtest.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now()
	ls := &lockSampler{}
	ls.loop(ctx, unreachablePG, now, now, log.New(&logged, "", 0))
	ungranted := summarizeUngranted(ls.samples, ls.errors)
	if ungranted.Samples != 0 || ungranted.Errors != 1 {
		t.Fatalf("ungranted-lock sampler %d samples %d errors; want 0 and 1", ungranted.Samples, ungranted.Errors)
	}
	md := renderTables([]stepData{{name: "unreachable", sum: summary{Config: summaryConfig{Step: "unreachable"}, UngrantedLocks: ungranted}}})
	if cells := rowCells(section(md, "Ungranted locks"), "unreachable"); cells == nil || cells[0] != "unreachable (1 failed read)" || cells[1] != "-" {
		t.Errorf("the sampler that never connected reads %q, want '-' with the failed-read mark", cells)
	}
}

// TestResolveRelationsFallsBackToDatabaseAndOID: a relation in another database that
// resolveRelations cannot name keeps a visible target, <database>:<oid>, never an empty one.
func TestResolveRelationsFallsBackToDatabaseAndOID(t *testing.T) {
	ls := &lockSampler{samples: []ungrantedSample{{waits: []lockWait{
		{locktype: "relation", mode: "AccessShareLock", relDB: "otherdb", relOID: 16384},
		{locktype: "advisory", mode: "ExclusiveLock", target: "commit_order_lock"},
	}}}}
	ls.resolveRelations(unreachablePG)
	if got := ls.samples[0].waits[0].target; got != "otherdb:16384" {
		t.Fatalf("the relation that could not be named has target %q, want otherdb:16384", got)
	}
	if got := ls.samples[0].waits[1].target; got != "commit_order_lock" {
		t.Fatalf("a named target changed to %q", got)
	}
}

// A deploy write (delivery.RecordDeploy) waits on the lock of its repository and program, which a
// transaction of the test holds by the same statement. The sampler's own loop reads the locks over
// a window of 4 s on a clocktest.Fake (lockSampler.clock): read 0 at the window's start, and each
// later read at the slot the loop arms once the read before has stored its look, which the row
// checks is one second on and then moves the fake to. The holder lets go after read 2 and before
// read 3, so reads 0 to 2 name one backend as a waiter on deploy_lock and reads 3 and 4 none, the
// longest wait of one backend is 3 s, and deploy.lock_wait.max fails its limit of 2 s. A loop that
// reads at another pace arms another slot, and a summary that counts a read as another span gives
// another wait. The reads cover the whole server, so only the waits of the test's own database
// count.
func TestTheDeployLockIsLabelledAndItsLongestWaitIsTheLongestRunOfOneWaiter(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	name := database.Pool.Config().ConnConfig.Database
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, "acme/widgets", "renderer"); err != nil {
		t.Fatalf("hold the deploy lock: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	recorded := make(chan error, 1)
	go func() {
		_, _, err := delivery.RecordDeploy(ctx, database.Pool, displaymodel.Deploy{
			Repo: "acme/widgets", Program: "renderer", Commit: strings.Repeat("a", 40),
			DeployedAt: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), Source: "route",
			RecordedBy: model.Actor{Kind: "system", ID: "locksampler-test"},
		})
		recorded <- err
	}()
	ours := func(s ungrantedSample) ungrantedSample {
		var kept ungrantedSample
		for _, w := range s.waits {
			if w.relDB == name {
				kept.waits = append(kept.waits, w)
			}
		}
		return kept
	}
	deployWaiter := func(s ungrantedSample) (int32, bool) {
		for _, w := range s.waits {
			if w.target == deployLockTarget {
				return w.pid, true
			}
		}
		return 0, false
	}
	// The deploy write is the only backend of the test's database that can wait on a lock, so its
	// first wait there is on the deploy lock: a wait under another label, or a write that ends
	// without one while the holder keeps the lock, fails at once rather than at the wait's bound.
	probe := &lockSampler{}
	firstWait := testwait.Until(t, "the deploy write to wait on a lock (the waits of the test's database)", func() (ungrantedSample, bool) {
		select {
		case err := <-recorded:
			t.Fatalf("the deploy write ended (%v) while the holder kept the deploy lock, with no wait on it", err)
		default:
		}
		if err := probe.sample(ctx, conn); err != nil {
			t.Fatal(err)
		}
		last := ours(probe.samples[len(probe.samples)-1])
		return last, len(last.waits) > 0
	})
	if _, waiting := deployWaiter(firstWait); !waiting {
		t.Fatalf("the deploy write waits on %+v, none of it labelled %s", firstWait.waits, deployLockTarget)
	}

	url := database.Pool.Config().ConnString()
	var logged logtest.Buffer
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	sampler := &lockSampler{clock: fake}
	loopCtx, stopLoop := context.WithCancel(ctx)
	looped := make(chan struct{})
	go func() {
		defer close(looped)
		sampler.loop(loopCtx, url, start, start.Add(4*time.Second), log.New(&logged, "", 0))
	}()
	t.Cleanup(func() { stopLoop(); <-looped })
	for read := 1; read <= 4; read++ {
		slot := testwait.Until(t, fmt.Sprintf("the sampler's sleep before read %d, armed once read %d is stored", read, read-1), func() (time.Time, bool) {
			select {
			case <-looped:
				t.Fatalf("the sampler's loop ended before read %d, after %d reads, %d of them failed (%q)", read, len(sampler.samples), sampler.errors, logged.String())
			default:
			}
			armed := fake.Armed()
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], true
		})
		if want := start.Add(time.Duration(read) * time.Second); !slot.Equal(want) {
			t.Fatalf("the sampler armed read %d for %s, want %s, one second after read %d", read, slot.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano), read-1)
		}
		if read == 3 {
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the deploy write once the holder let go", recorded); err != nil {
				t.Fatalf("the deploy write: %v", err)
			}
		}
		fake.Set(slot)
	}
	testwait.Receive(t, "the sampler's loop to end after read 4, the window's last", looped)
	if sampler.errors != 0 || len(sampler.samples) != 5 {
		t.Fatalf("the sampler's loop over the 4 s window took %d reads, %d of them failed (%q), want 5 reads, none failed", len(sampler.samples), sampler.errors, logged.String())
	}
	samples := make([]ungrantedSample, len(sampler.samples))
	for i, s := range sampler.samples {
		samples[i] = ours(s)
	}
	first, waiting := deployWaiter(samples[0])
	for i, s := range samples[:3] {
		pid, ok := deployWaiter(s)
		if !ok || pid != first {
			t.Fatalf("sample %d names the deploy waiter %d (%t), want backend %d on deploy_lock: %+v", i, pid, ok, first, s.waits)
		}
	}
	if !waiting {
		t.Fatal("no sample named a waiter on deploy_lock")
	}
	for i, s := range samples[3:] {
		if pid, ok := deployWaiter(s); ok {
			t.Fatalf("read %d, after the holder let go, names backend %d on deploy_lock", i+3, pid)
		}
	}
	summary := summarizeUngranted(samples, 0)
	if summary.DeployLockLongestWaitS != 3 {
		t.Fatalf("the longest deploy lock wait is %g s, want 3 s, the three reads of one second each before the holder let go", summary.DeployLockLongestWaitS)
	}
	m := deployLockWaitMeasure(&deployLockReading{Samples: summary.Samples, Errors: summary.Errors, LongestS: summary.DeployLockLongestWaitS})
	if m.ID != measureDeployLockWait || !m.Gated || m.State != measureFail || m.Value == nil || *m.Value != 3 || m.Limit == nil || *m.Limit != 2 {
		t.Fatalf("deploy.lock_wait.max is %+v, want a gated fail of 3 s over the limit of 2 s", m)
	}
}

// deployLockMarker is in a statement of internal/dispatch/delivery/deploys.go that takes an
// advisory lock: a string literal of the file, not a comment, so a change of the deploy lock's
// statement that drops the marker fails here rather than leave the sampler blind to the lock.
func TestTheDeployLockMarkerIsTheStatementOfTheDeliveryPackage(t *testing.T) {
	const source = "../internal/dispatch/delivery/deploys.go"
	file, err := gosource.ParseFile(token.NewFileSet(), source, nil)
	if err != nil {
		t.Fatalf("parse %s: %v", source, err)
	}
	var statements []string
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err == nil && strings.Contains(text, "pg_advisory_xact_lock") {
			statements = append(statements, text)
		}
		return true
	})
	for _, statement := range statements {
		if strings.Contains(statement, deployLockMarker) {
			return
		}
	}
	t.Fatalf("no advisory lock statement of %s holds the marker %q: %q", source, deployLockMarker, statements)
}

// A backend's wait is the run of consecutive samples that name it on deploy_lock: a run that
// another waiter interrupts goes on, a sample without it ends it, and a wait on another lock is
// none.
func TestTheLongestDeployLockRunCountsOneBackendAtATime(t *testing.T) {
	deploy := func(pid int32) lockWait { return lockWait{pid: pid, locktype: "advisory", target: deployLockTarget} }
	other := lockWait{pid: 9, locktype: "advisory", target: "commit_order_lock"}
	samples := []ungrantedSample{
		{waits: []lockWait{deploy(1), other}},
		{waits: []lockWait{deploy(1), deploy(2), other}},
		{waits: []lockWait{deploy(2), other}},
		{waits: []lockWait{deploy(1), deploy(2), other}},
		{waits: []lockWait{other}},
		{waits: []lockWait{deploy(1)}},
	}
	if got := longestDeployLockRun(samples); got != 3 {
		t.Fatalf("the longest run is %d samples, want 3 (backend 2's)", got)
	}
}
