package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// transaction of the test holds by the same statement. Three samples taken while it waits name one
// backend as a waiter on deploy_lock, and one taken after the holder lets go names none; so the
// longest wait of one backend is the run of three samples, 3 s, and deploy.lock_wait.max fails its
// limit of 2 s. The samples read the whole server, so only the waits of the test's own database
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
	probe := &lockSampler{}
	testwait.Until(t, "the deploy write to wait on the deploy lock (the waits of the test's database)", func() (int, bool) {
		if err := probe.sample(ctx, conn); err != nil {
			t.Fatal(err)
		}
		last := ours(probe.samples[len(probe.samples)-1])
		_, waiting := deployWaiter(last)
		return len(last.waits), waiting
	})

	sampler := &lockSampler{}
	for range 3 {
		if err := sampler.sample(ctx, conn); err != nil {
			t.Fatal(err)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the deploy write once the holder let go", recorded); err != nil {
		t.Fatalf("the deploy write: %v", err)
	}
	if err := sampler.sample(ctx, conn); err != nil {
		t.Fatal(err)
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
	if pid, ok := deployWaiter(samples[3]); ok {
		t.Fatalf("the sample after the holder let go names backend %d on deploy_lock", pid)
	}
	summary := summarizeUngranted(samples, 0)
	if summary.DeployLockLongestWaitS != 3 {
		t.Fatalf("the longest deploy lock wait is %g s, want 3 s, the run of three samples", summary.DeployLockLongestWaitS)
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
	file, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.SkipObjectResolution)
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
