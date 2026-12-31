//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lockBackOffTries is how many times a write that finds its lock held at each try tries it: its 100
// back-offs, the server's limit (lockBackOffs), and the try whose back-off the server refuses.
const lockBackOffTries = 101

// lockBackOffKeys is a statement tracer. While it is armed, it holds the board rank keys that a try
// names (boardrank.TryRankKeys) in a transaction of its own from the try's start to its end: the try
// finds a key held, so the write backs off, and the write's wait for that key finds it free at once.
// After passOne, it lets the next try go through without a hold. It counts the tries.
type lockBackOffKeys struct {
	t       *testing.T
	db      *store.Store
	mu      sync.Mutex
	armed   bool
	passing bool
	tries   int
	held    int
}

type lockBackOffKeysHeld struct{}

func newLockBackOffKeys(t *testing.T) *lockBackOffKeys {
	t.Helper()
	keys := &lockBackOffKeys{t: t}
	t.Cleanup(func() { keys.disarm() })
	return keys
}

func (k *lockBackOffKeys) arm() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.armed, k.passing, k.tries, k.held = true, false, 0, 0
}

func (k *lockBackOffKeys) passOne() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.passing = true
}

// disarm stops the holds and answers the tries the tracer saw and how many of them it held.
func (k *lockBackOffKeys) disarm() (tries, held int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.armed = false
	return k.tries, k.held
}

func (k *lockBackOffKeys) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "pg_try_advisory_xact_lock") || !strings.Contains(data.SQL, "'issue-rank:'") || len(data.Args) == 0 {
		return ctx
	}
	k.mu.Lock()
	if !k.armed {
		k.mu.Unlock()
		return ctx
	}
	k.tries++
	through := k.passing
	k.passing = false
	if !through {
		k.held++
	}
	k.mu.Unlock()
	if through {
		return ctx
	}
	holder, err := k.db.Pool.Begin(context.Background())
	if err != nil {
		k.t.Errorf("begin a hold of the board rank keys %v: %v", data.Args[0], err)
		return ctx
	}
	if _, err := holder.Exec(context.Background(),
		`select pg_advisory_xact_lock(hashtext('issue-rank:' || p)) from unnest($1::text[]) as p`, data.Args[0]); err != nil {
		k.t.Errorf("hold the board rank keys %v: %v", data.Args[0], err)
		_ = holder.Rollback(context.Background())
		return ctx
	}
	return context.WithValue(ctx, lockBackOffKeysHeld{}, holder)
}

func (k *lockBackOffKeys) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if holder, ok := ctx.Value(lockBackOffKeysHeld{}).(pgx.Tx); ok {
		if err := holder.Commit(context.Background()); err != nil {
			k.t.Errorf("let the board rank keys go: %v", err)
		}
	}
}

func requireLockBackOffRefusal(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s: %d with Retry-After %q, %s; want 503 WRITE_CONFLICT with Retry-After 1",
			what, answer.Code, answer.Header().Get("Retry-After"), answer.Body)
	}
	apitest.WantCode(t, answer, "WRITE_CONFLICT")
}

// requireLockBackOffRefusals reads the server's /metrics, as a scraper does, for the number of
// writes refused after their lock back-offs.
func requireLockBackOffRefusals(t *testing.T, registry *metrics.Registry, want int) {
	t.Helper()
	const series = "envoy_dispatch_lock_back_off_refusals_total"
	text := apitest.Scrape(t, registry)
	if line := fmt.Sprintf("%s %d", series, want); !strings.Contains(text, "\n"+line+"\n") {
		t.Errorf("/metrics has no line %q; it has:", line)
		for has := range strings.Lines(text) {
			if strings.HasPrefix(has, series) {
				t.Log(strings.TrimSpace(has))
			}
		}
	}
}

func lockBackOffNextNumber(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	var next int
	if err := database.Pool.QueryRow(context.Background(), `select next_number from projects where key = $1`, project).Scan(&next); err != nil {
		t.Fatal(err)
	}
	return next
}

// testLockBackOffRefusal drives a create and a move between equal neighbours, each of which finds
// the board rank key it tries held at every try, to the server's refusal: 503 WRITE_CONFLICT with
// Retry-After 1 at the try after its 100th back-off, nothing written, and one more refusal on
// /metrics for each write.
func testLockBackOffRefusal(t *testing.T) {
	keys := newLockBackOffKeys(t)
	registry := metrics.New()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: keys, Metrics: registry})
	keys.db = database
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
	requireLockBackOffRefusals(t, registry, 0)
	for index, write := range []struct {
		name, method, target string
		body                 any
	}{
		{"create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PP", "title": "New in P", "force": true}},
		{"equal move", http.MethodPatch, "/api/v1/issues/" + moved, apitest.CrossRankPlace(a, b)},
	} {
		before, next := r.Snapshot(), lockBackOffNextNumber(t, database, "PP")
		keys.arm()
		ctx, cancel := crossRankContext(t)
		answer := testwait.Receive(t, write.name, r.Send(ctx, write.name, write.method, write.target, write.body))
		cancel()
		tries, held := keys.disarm()
		requireLockBackOffRefusal(t, write.name, answer)
		if tries != lockBackOffTries || held != lockBackOffTries {
			t.Errorf("the %s tried the board rank keys %d times and found them held %d times, want %d and %d",
				write.name, tries, held, lockBackOffTries, lockBackOffTries)
		}
		requireLockBackOffRefusals(t, registry, index+1)
		after := r.Snapshot()
		if !slices.Equal(after.Cards, before.Cards) || after.Cursor != before.Cursor || lockBackOffNextNumber(t, database, "PP") != next {
			t.Errorf("the refused %s wrote: cards %v, last event %d, next number %d; before it %v, %d, %d",
				write.name, after.Cards, after.Cursor, lockBackOffNextNumber(t, database, "PP"), before.Cards, before.Cursor, next)
		}
	}
}

// testLockBackOffOneCount: an ordinary close that moves its issue between equal neighbours backs off
// at each try but one. At that one its close checks changed since it read them, so the close writes
// again (ErrStaleCloseChecks) and backs off again. The server refuses it after 100 back-offs in all:
// the count goes on across the close's writes and does not start again.
func testLockBackOffOneCount(t *testing.T) {
	const staleAt = 50
	keys := newLockBackOffKeys(t)
	standIn := testserver.NewReadThroughStandIn(t, apitest.CloseCheckRepo)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.Pem}, GithubAPIBase: standIn.Upstream, Tracer: keys,
	})
	keys.db = database
	settlement := &closeCheckBeforeSettlementDocs{API: api.ServerDepsForTest(served).Docs, before: func(string) {}}
	api.ServerDepsForTest(served).Docs = settlement
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close that moves").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
	standIn.Fake.Answers(apitest.OpenPullAt(91, issue))
	testserver.ForgetCommitPullReads(t, served)
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2)
	apitest.SeedExec(t, database, "the closed issue outside the run", `update issues set rank = 'z' where key = $1`, issue)
	before := r.Snapshot()

	// Each attempt of the close reads its checks and then settles the issue's documents, before its
	// try of the keys. At the attempt that reads them for the 50th time, a new result changes them
	// after that read, and that attempt's try goes through, so it writes and finds them changed.
	var reads, changes atomic.Int32
	settlement.before = func(key string) {
		if key == issue && reads.Add(1) == staleAt {
			changes.Add(1)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
			keys.passOne()
		}
	}
	keys.arm()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answer := testwait.Receive(t, "the close", r.Send(ctx, "close and move", http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "done", "rank": map[string]string{"after": a, "before": b}}))
	tries, held := keys.disarm()
	settlement.before = func(string) {}
	requireLockBackOffRefusal(t, "the close", answer)
	if changes.Load() != 1 {
		t.Fatalf("the close checks changed %d times in %d reads, want once, at read %d", changes.Load(), reads.Load(), staleAt)
	}
	if held != lockBackOffTries || tries != lockBackOffTries+1 {
		t.Errorf("the close found the board rank keys held at %d of its %d tries, want %d of %d: 100 back-offs in all and the try that wrote and found its checks changed",
			held, tries, lockBackOffTries, lockBackOffTries+1)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	r.KeepsOthers(before)
}

// testLockBackOffRenewsCloseWindow: a close by exact branches that moves its issue too backs off to
// wait for an owner lock that another transaction holds for longer than the close's window of 2 s
// (closeLockRetryWindow), which bounds the close's lock takes. The back-off waited outside that
// window, so the next try opens a new one: the close and the move apply. No route sends a close
// request (POST /api/v2/issues/{key}/close) with a rank, so the test calls WriteIssue itself.
func testLockBackOffRenewsCloseWindow(t *testing.T) {
	const branch = "main"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A close on checks that moves", ":::check{#k1 when=\"default_branch\"}\nThe trunk builds.\n:::\n")
	a := apitest.CreateOutcomeIssue(t, rig.Handler, apitest.AfterMergeProject, "Card A")
	b := apitest.CreateOutcomeIssue(t, rig.Handler, apitest.AfterMergeProject, "Card M")
	for key, rank := range map[string]string{a: "A", b: "M", issue: "z"} {
		apitest.SeedExec(t, rig.Database, "board rank fixture", `update issues set rank = $2 where key = $1`, key, rank)
	}
	rig.Github.Carry(branch, apitest.MergeCommit)
	rig.Github.SetPull(31, apitest.AfterMergePull(issue, 31, apitest.HeadCommit, "legion/work", branch, apitest.MergeCommit, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 31, apitest.HeadCommit, issue, branch, apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, "acme/widgets", 31)
	fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody("k1", "fail", apitest.MergeCommit, map[string]any{"failed": 1, "run_branch": branch}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": branch}))
	apitest.WantStatus(t, "say that the pass supersedes the fail",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The repaired environment passed."), "alice"), http.StatusOK)
	if _, err := api.ServerReadCloseChecksForTest(rig.Served, t.Context(), issue, nil, false); err != nil {
		t.Fatal(err)
	}
	testserver.SettledResultsCut(t, rig.Database, rig.Served)

	// The window bounds only a close that reads an exact branch; the test counts those reads.
	var exactReads atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() { exactReads.Add(1) }
	rig.Github.Mu.Unlock()
	ctx := testwait.Context(t)
	request := testserver.WithAdmittedCaller(t, rig.Served,
		apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/close", map[string]any{}, "alice").WithContext(ctx))
	writer, err := rig.Served.RequestWriter(request, nil)
	if err != nil {
		t.Fatal(err)
	}
	revision := int64(apitest.IssueLastSeq(t, rig.Database, issue))
	refused := httptest.NewRecorder()
	closing := rig.Served.PrepareIssueClose(refused, request, issue, core.IssueCloseInput{RequestID: uuid.NewString(), ExpectedRevision: &revision}, writer)
	if closing == nil {
		t.Fatalf("the close request was refused: %d %s", refused.Code, refused.Body)
	}
	done, after, before := "done", a, b
	call := *core.NewIssueWriteCallForTest(core.IssueWriteCallFieldsForTest{
		Key: issue, Writer: writer, Outliving: request.Context(), AdviceRoute: "POST /api/v2/issues/{key}/close",
		Fields: core.UpdateIssueInput{Status: &done, Rank: &core.RankInput{After: &after, Before: &before}},
	})
	call.Close = closing

	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwners(ctx, holder, store.ProjectOwner(apitest.AfterMergeProject)); err != nil {
		t.Fatal(err)
	}
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := api.ServerWriteIssueForTest(rig.Served, request.Context(), call)
		written <- err
	}()
	waiter := testwait.Until(t, "the close to wait for the project's owner lock", func() (int32, bool) {
		select {
		case err := <-written:
			t.Fatalf("the close answered %v before it waited for the project's owner lock", err)
		default:
		}
		var pid int32
		if err := rig.Database.Pool.QueryRow(ctx, `select coalesce((select pid from pg_locks
			where not granted and $1::int = any(pg_blocking_pids(pid)) limit 1), 0)`, holderPID).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	queued := time.Now()
	var holds int
	if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and granted and locktype = 'advisory'`, waiter).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Fatalf("the close waits for the project's owner lock holding %d advisory locks, want none: a back-off lets go of everything", holds)
	}
	// The close's window opened before its first try, so it ends before this wait has lasted 2 s.
	testwait.Eventually(t, "the wait to outlast the close's window", func() bool { return time.Since(queued) >= 3*time.Second })
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive[error](t, "the close", written); err != nil {
		t.Fatalf("the close whose back-off waited past its window answered %v, want the close and the move applied", err)
	}
	if exactReads.Load() == 0 {
		t.Fatal("the close read no exact branch, so no window bounded it")
	}
	apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
	(&apitest.CrossRankRig{T: t, H: rig.Handler, Db: rig.Database}).Between(issue, a, b, false)
}

// testLockBackOffWaitsForOneOwner: a board move finds the owner locks of two projects held, each by
// a transaction of its own, and waits for one of them alone, holding nothing. Once that one is let
// go, the move waits for the other one, and another transaction can take the first at once.
func testLockBackOffWaitsForOneOwner(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b := r.Issue("TT", "A", 1), r.Issue("TT", "M", 2)
	moved, blocker := r.Issue("PP", "z", 3), r.Issue("QQ", "y", 4)
	apitest.WantStatus(t, "make the moved issue wait on an issue of another project",
		apitest.DispatchRequest(t, r.H, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"needs_add": []string{blocker}}, "alice"), http.StatusOK)
	holders := map[string]pgx.Tx{"PP": r.HoldProjectOwners("PP"), "QQ": r.HoldProjectOwners("QQ")}
	ctx, cancel := crossRankContext(t)
	defer cancel()
	move := r.Send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	first := testwait.Until(t, "the move to wait for one of the two owner locks", func() (string, bool) {
		select {
		case early := <-move:
			t.Fatalf("the move answered %d %s before it waited for an owner lock", early.Code, early.Body)
		default:
		}
		pid := r.Trace.TxBackend("move")
		if pid == 0 {
			return "", false
		}
		for project, holder := range holders {
			queued, err := storetest.QueuedBehind(context.Background(), holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return project, true
			}
		}
		return "", false
	})
	second := map[string]string{"PP": "QQ", "QQ": "PP"}[first]
	if err := holders[first].Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.AwaitBehind(holders[second], "move", move)
	probe, err := r.Db.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	taken, err := store.TryLockOwners(context.Background(), probe, store.ProjectOwner(first))
	if rollbackErr := probe.Rollback(context.Background()); err == nil {
		err = rollbackErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(taken) != 1 {
		t.Errorf("while the move waits for the owner lock of %s, another transaction cannot take that of %s, which was let go: the move holds it while it waits",
			second, first)
	}
	if err := holders[second].Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move", move, http.StatusOK)
	r.Between(moved, a, b, false)
}
