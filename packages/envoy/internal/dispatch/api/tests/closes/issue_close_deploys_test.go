//go:build testhooks

package closes_test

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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	floorRouteInsert = `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
			values ($1, $2, $3, $4, 'route', $5, $6, null)`
	floorFanOutSelect = `select id from deploys
			where fanned_out_at is null order by id limit 1 for no key update skip locked`
)

func floorFanOut(ctx context.Context, database *store.Store, issue string, selected func()) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var deploy int64
		if err := tx.QueryRow(ctx, floorFanOutSelect).Scan(&deploy); err != nil {
			return fmt.Errorf("select the deploy that owes events: %w", err)
		}
		selected()
		broker := events.NewBroker()
		owner := model.Event{IssueKey: &issue}
		if err := broker.LockOwners(ctx, tx, owner); err != nil {
			return err
		}
		payload := model.DeployRecordedEventPayload{Repo: apitest.CloseRepo, Program: testserver.CloseDeployProgram}
		if _, err := broker.Append(ctx, tx, model.DeployRecorded.New(owner, model.Actor{Kind: "system", ID: "rollback-floor"}, payload)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy)
		return err
	})
}

func locksTheProgramSet(sql string) bool {
	return strings.Contains(sql, "deploy-program-set:")
}

type closeDeployRig struct {
	testserver.CloseDeployRig
}

func newCloseDeployRig(t *testing.T, program string, sampled, exact bool) closeDeployRig {
	t.Helper()
	return closeDeployRig{testserver.NewCloseDeployRig(t, program, sampled, exact)}
}

func (rig closeDeployRig) startClose(t *testing.T, ctx context.Context, handler http.Handler) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return apitest.StartJSONRequest(t, ctx, handler, http.MethodPost, "/api/v2/issues/"+rig.Key+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, rig.Database, rig.Key).LastSeq,
	})
}

func (rig closeDeployRig) pauseAtCommit(t *testing.T) (ctx context.Context, reached <-chan struct{}, release func()) {
	t.Helper()
	paused, resumed := make(chan struct{}), make(chan struct{})
	pause := sync.OnceFunc(func() { close(paused) })
	release = sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(release)
	return store.WithBeforeCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var closed bool
		if err := tx.QueryRow(ctx, `select exists (select from issue_close_requests where issue_key = $1)`, rig.Key).Scan(&closed); err != nil || !closed {
			return err
		}
		pause()
		<-resumed
		return nil
	}), paused, release
}

func (rig closeDeployRig) currentDeploy(t *testing.T) model.Deploy {
	t.Helper()
	deploys, err := delivery.CurrentDeploys(t.Context(), rig.Database.Pool, apitest.CloseRepo)
	if err != nil || len(deploys) != 1 {
		t.Fatalf("the current deploys are %+v, %v: want one", deploys, err)
	}
	return deploys[0]
}

const (
	workerProgram    = "worker"
	anotherCloseHead = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

func (rig closeDeployRig) sampleWorker(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "another sampled program", `insert into deploys
		(repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
		values ($1, $2, $3, clock_timestamp() - interval '1 minute', 'route', '', $4, null)`,
		apitest.CloseRepo, workerProgram, apitest.AfterMergeC1, testserver.CloseDeployActor)
}

func (rig closeDeployRig) addPassingIssue(t *testing.T, program string) string {
	t.Helper()
	key := rig.Issue(t, "Another close that reads a live deploy", testserver.LiveDeployCheck(program))
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 32, anotherCloseHead, key, "main", apitest.AfterMergeM)
	rig.Record(t, key, "live", "tester", "pass", apitest.AfterMergeC1)
	return key
}

type doneRoute struct{ name, method, path, field string }

var (
	patchToDone = doneRoute{"a PATCH", http.MethodPatch, "/api/v1/issues/%s", "status"}
	stateToDone = doneRoute{"a state write", http.MethodPut, "/api/v2/issues/%s/state", "state"}
)

func (route doneRoute) start(t *testing.T, handler http.Handler, key string, withChildren bool) <-chan *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{route.field: "done"}
	if withChildren {
		body["include_children"] = true
	}
	return apitest.StartJSONRequest(t, t.Context(), handler, route.method, fmt.Sprintf(route.path, key), body)
}

func (rig closeDeployRig) startBesideItsHeldIssue(
	t *testing.T, route doneRoute, key string, withChildren bool,
) (holder *lockstep.Hold, pid storetest.CurrentPID, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	read, resumed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(resume)
	gate := storetest.NewStatementGate()
	gate.Arm(func(statement pgx.TraceQueryStartData) bool { return strings.Contains(statement.SQL, "from deploys") },
		func(context.Context, *pgx.Conn) {
			close(read)
			<-resumed
		})
	config := rig.Database.Pool.Config()
	config.ConnConfig.Tracer = gate
	_, handler, pid := testserver.OneConnectionServerOn(t, rig.Served.Deps, config)
	answered = route.start(t, handler, key, withChildren)
	testwait.Receive(t, "the close to read its deploys", read)
	holder = apitest.HoldKeyOwner(t, rig.Database, rig.Key)
	resume()
	if response, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
		t.Fatalf("the close answered %d %s before it waited for its issue", response.Code, response.Body)
	}
	return holder, pid, answered
}

func TestACloseThatReadsDeploysWaitsForItsOwnerWithNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, program    string
		sampled, several bool
	}{
		{"it names its program", testserver.CloseDeployProgram, true, false},
		{"it names no program", "", true, false},
		{"no program is sampled", "", false, false},
		{"several programs are sampled", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, tc.program, tc.sampled, false)
			if tc.several {
				rig.sampleWorker(t)
			}
			_, handler, pid := rig.Serve(t, nil)
			holder := apitest.HoldKeyOwner(t, rig.Database, rig.Key)
			defer holder.Release()
			answered := rig.startClose(t, t.Context(), handler)
			if response, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
				t.Fatalf("the close answered %d %s before it waited for its owner", response.Code, response.Body)
			}
			if holds, err := storetest.HoldsTransactionID(t.Context(), rig.Database, pid()); err != nil || holds {
				t.Errorf("while the close waits for its owner, its backend holds a transaction id: %t, %v; want none", holds, err)
			}
			holder.Release()
			response := testwait.Receive(t, "the close once its owner is free", answered)
			if tc.sampled && !tc.several {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			} else {
				testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "live")
			}
		})
	}
}

func TestAnExactCloseThatReadsDeploysAsksForItsOwnerWithNoTransactionID(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, true)
	var pid storetest.CurrentPID
	var asks atomic.Int32
	deploysLocked := false
	asked := make(chan struct{})
	_, handler, backend := rig.Serve(t, func(sql string) {
		switch {
		case locksTheProgramSet(sql):
			deploysLocked = true
		case deploysLocked && sql == store.OwnerLockStatement:
			deploysLocked = false
			if holds, err := storetest.HoldsTransactionID(context.Background(), rig.Database, pid()); err != nil || holds {
				t.Errorf("as the exact close asks for its owner, its backend holds a transaction id: %t, %v; want none", holds, err)
			}
			if asks.Add(1) == 1 {
				close(asked)
			}
		}
	})
	pid = backend
	holder := apitest.HoldKeyOwner(t, rig.Database, rig.Key)
	defer holder.Release()
	answered := rig.startClose(t, t.Context(), handler)
	testwait.Receive(t, "the exact close to ask for its held owner", asked)
	holder.Release()
	testserver.WantClosed(t, testwait.Receive(t, "the exact close once its owner is free", answered), core.CloseOutcomeClosedForTest)
}

func (rig closeDeployRig) closeBehind(t *testing.T, held func() *lockstep.Hold, meanwhile func()) (response *httptest.ResponseRecorder, askedAgain bool) {
	t.Helper()
	timers := clocktest.New(time.Now())
	rig.Served.Deps.Clock = timers
	_, handler, pid := rig.Serve(t, nil)
	var asked atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() { asked.Add(1) }
	rig.Github.Mu.Unlock()
	holder := held()
	defer holder.Release()
	answered := rig.startClose(t, t.Context(), handler)
	if response, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
		t.Fatalf("the close answered %d %s before it waited for %s", response.Code, response.Body, holder.Name)
	}
	before := asked.Load()
	timers.Advance(time.Minute)
	meanwhile()
	holder.Release()
	response = testwait.Receive(t, "the close once "+holder.Name+" is free", answered)
	return response, asked.Load() > before
}

type acquireHook struct {
	testserver.BatchStatementHook
	asked func()
}

func (hook acquireHook) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	hook.asked()
	return ctx
}

func (acquireHook) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

func TestAnExactCloseWhoseReadsTookLongStillWaitsForAConnection(t *testing.T) {
	t.Parallel()
	const askedByAnAttempt = 2
	rig := newCloseDeployRig(t, "", true, true)
	timers := clocktest.New(time.Now())
	rig.Served.Deps.Clock = timers
	var taken atomic.Bool
	waits := make(chan struct{})
	waiting := sync.OnceFunc(func() { close(waits) })
	config := rig.Database.Pool.Config()
	config.ConnConfig.Tracer = acquireHook{func(string) {}, func() {
		if taken.Load() {
			waiting()
		}
	}}
	served, handler, _ := testserver.OneConnectionServerOn(t, rig.Served.Deps, config)
	release := func() {}
	var asked atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() {
		if asked.Add(1) != askedByAnAttempt {
			return
		}
		timers.Advance(core.CloseSampleAge + time.Second)
		only, err := (*api.ServerDepsForTest(served)).Store.Pool.Acquire(t.Context())
		if err != nil {
			t.Errorf("take the server's only connection: %v", err)
			return
		}
		release = only.Release
		taken.Store(true)
	}
	rig.Github.Mu.Unlock()
	answered := rig.startClose(t, t.Context(), handler)
	testwait.Receive(t, "the close to wait for a connection", waits)
	timers.Advance(core.CloseSampleAge)
	release()
	var response *httptest.ResponseRecorder
	testwait.Eventually(t, "the close to pause before its next try, or to answer", func() bool {
		select {
		case response = <-answered:
			return true
		default:
		}
		_, paused := timers.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			next := now.Add(core.CloseConnectionRetryDelay)
			return next, slices.ContainsFunc(armed, next.Equal)
		})
		return paused
	})
	if response == nil {
		response = testwait.Receive(t, "the close once the connection is free", answered)
	}
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
}

type starvedClose struct {
	closeDeployRig
	handler http.Handler
	timers  *clocktest.Fake
	waits   chan func()
}

func newStarvedClose(t *testing.T, attempts int32) starvedClose {
	t.Helper()
	const askedByAnAttempt = 2
	rig := newCloseDeployRig(t, "", true, true)
	starved := starvedClose{closeDeployRig: rig, timers: clocktest.New(time.Now()), waits: make(chan func(), 1)}
	rig.Served.Deps.Clock = starved.timers
	var only atomic.Pointer[pgxpool.Conn]
	config := rig.Database.Pool.Config()
	config.ConnConfig.Tracer = acquireHook{func(string) {}, func() {
		if held := only.Swap(nil); held != nil {
			starved.waits <- held.Release
		}
	}}
	served, handler, _ := testserver.OneConnectionServerOn(t, rig.Served.Deps, config)
	starved.handler = handler
	var asked atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() {
		if now := asked.Add(1); now%askedByAnAttempt != 0 || now > attempts*askedByAnAttempt {
			return
		}
		held, err := (*api.ServerDepsForTest(served)).Store.Pool.Acquire(t.Context())
		if err != nil {
			t.Errorf("take the server's only connection: %v", err)
			return
		}
		only.Store(held)
	}
	rig.Github.Mu.Unlock()
	return starved
}

func (c starvedClose) outwaitSample(t *testing.T) (release func()) {
	t.Helper()
	release = testwait.Receive(t, "a transaction of the close to wait for a connection", c.waits)
	t.Cleanup(release)
	c.timers.Advance(core.CloseSampleAge)
	return release
}

func (c starvedClose) tryAgain(t *testing.T, release func()) {
	t.Helper()
	testwait.Eventually(t, "the close to pause before its next try", func() bool {
		_, paused := c.timers.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			next := now.Add(core.CloseConnectionRetryDelay)
			if !slices.ContainsFunc(armed, next.Equal) {
				return next, false
			}
			release()
			return next, true
		})
		return paused
	})
}

func TestAnExactCloseThatFindsNoFreeConnectionIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	rig := newStarvedClose(t, 2)
	registry := metrics.New()
	answered := rig.startClose(t, accesslog.WithObserver(t.Context(), accesslog.NewObserver(registry, []accesslog.TimedRoute{{Method: http.MethodPost}})), rig.handler)
	rig.tryAgain(t, rig.outwaitSample(t))
	rig.outwaitSample(t)
	response := testwait.Receive(t, "the close while the server's connection is held", answered)
	apitest.RequireTryAgain(t, "the close that found no free connection", response.Result(), apicode.DatabaseBusy)
	counted := accesslog.OverloadRefusalsMetric + `{method="POST",route="/api/v2/issues/{key}/close",code="5xx",error="DATABASE_BUSY",wait="later"} 1` + "\n"
	if refusals := string(registry.Text(accesslog.OverloadRefusalsMetric)); !strings.Contains(refusals, counted) {
		t.Errorf("the refusals read\n%s\nwant the line %s", refusals, counted)
	}
}

func TestAnExactCloseThatNoCallerWaitsForTriesUntilItHasAConnection(t *testing.T) {
	t.Parallel()
	rig := newStarvedClose(t, 2)
	answered := rig.startClose(t, accesslog.AsBackground(t.Context()), rig.handler)
	for range 2 {
		rig.tryAgain(t, rig.outwaitSample(t))
	}
	if response := testwait.Receive(t, "the close once the server's connection is free", answered); response.Code != http.StatusOK {
		t.Errorf("the close that no caller waits for: status %d %s, want it closed", response.Code, response.Body)
	}
}

func TestAnExactCloseKeepsAConnectionThatItWaitedFor(t *testing.T) {
	t.Parallel()
	const others = 4
	rig := newCloseDeployRig(t, "", true, true)
	served, handler, _ := testserver.OneConnectionServerOn(t, rig.Served.Deps, rig.Database.Pool.Config())
	pool := (*api.ServerDepsForTest(served)).Store.Pool
	var done atomic.Bool
	var running sync.WaitGroup
	defer running.Wait()
	defer done.Store(true)
	for range others {
		running.Go(func() {
			for !done.Load() {
				if _, err := pool.Exec(context.WithoutCancel(t.Context()), `select pg_sleep(0.002)`); err != nil {
					t.Errorf("keep the server's only connection in use: %v", err)
					return
				}
			}
		})
	}
	response := testwait.Receive(t, "the close while others always wait for the server's only connection", rig.startClose(t, t.Context(), handler))
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
}

func TestAnExactCloseWaitsForEachOfItsLocksPastTheAgeOfItsBranches(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(t *testing.T, rig closeDeployRig) *lockstep.Hold
	}{
		{"a deploy", func(t *testing.T, rig closeDeployRig) *lockstep.Hold {
			return lockstep.HoldRow(t, rig.Database, &lockstep.Hold{Name: "its repository's deploys"},
				`select pg_advisory_xact_lock(hashtextextended('deploy-program-set:' || $1, 0))`, apitest.CloseRepo)
		}},
		{"its tree", func(t *testing.T, rig closeDeployRig) *lockstep.Hold {
			return lockstep.HoldRow(t, rig.Database, &lockstep.Hold{Name: "its tree"},
				`select pg_advisory_xact_lock(x'54524545'::int, hashtext($1))`, rig.Key)
		}},
		{"its issue", func(t *testing.T, rig closeDeployRig) *lockstep.Hold {
			return apitest.HoldKeyOwner(t, rig.Database, rig.Key)
		}},
		{"its project", func(t *testing.T, rig closeDeployRig) *lockstep.Hold {
			project, _, _ := strings.Cut(rig.Key, "-")
			return lockstep.HoldOwner(t, rig.Database, &lockstep.Hold{Name: "its project"}, store.ProjectOwner(project))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, "", true, true)
			response, askedAgain := rig.closeBehind(t, func() *lockstep.Hold { return row.hold(t, rig) }, func() {})
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			if !askedAgain {
				t.Error("after its wait the close did not ask GitHub again for its branch")
			}
			var closes int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issue_close_requests where issue_key = $1`, rig.Key).Scan(&closes); err != nil || closes != 1 {
				t.Errorf("%d closes are stored, %v; want one", closes, err)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnExactCloseThatASchemaInstallRepeatsAsksAgainOnceItsBranchAnswerIsOld(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	rig := newCloseDeployRig(t, "", true, true)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.AwaitSettledDocuments(t, rig.Database)
	timers := clocktest.New(time.Now())
	rig.Served.Deps.Clock = timers
	_, handler, _ := rig.Serve(t, nil)
	var asked, askedBefore atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() { asked.Add(1) }
	rig.Github.Mu.Unlock()
	var install sync.Once
	docs.OnTransactionSchemaCheckForTest(func() {
		install.Do(func() {
			askedBefore.Store(asked.Load())
			if err := pmdoc.Install(installed); err != nil {
				t.Errorf("install a schema while the close writes: %v", err)
			}
			timers.Advance(time.Minute)
		})
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	response := testwait.Receive(t, "the close that the install repeats", rig.startClose(t, t.Context(), handler))
	docs.OnTransactionSchemaCheckForTest(nil)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	if before, after := askedBefore.Load(), asked.Load(); before == 0 || after == before {
		t.Errorf("the close asked GitHub for its branch %d times before the install and %d times in all, want a question before it and one after the answer grew old", before, after)
	}
}

func TestAnExactCloseWhoseBranchLosesItsCommitDuringTheWaitIsRefused(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, true)
	response, _ := rig.closeBehind(t, func() *lockstep.Hold { return apitest.HoldKeyOwner(t, rig.Database, rig.Key) }, func() {
		rig.Github.Mu.Lock()
		defer rig.Github.Mu.Unlock()
		rig.Github.Carries["main"] = []string{apitest.AfterMergeM}
	})
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "branch")
}

func TestACloseThatWaitedReadsTheDeployThatWasRecordedMeanwhile(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, false)
	held, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(rig.Key))
	})
	if err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	release := sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	answered := rig.startClose(t, t.Context(), rig.Handler)
	if response, early := storetest.AwaitWriterInMemory(t, rig.Database, "the close", answered); early {
		t.Fatalf("the close answered while its issue was busy: %d %s", response.Code, response.Body)
	}
	if err := testserver.FloorRecordRun(t.Context(), rig.Database, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database)); err != nil {
		t.Fatalf("record a deploy during the wait: %v", err)
	}
	release()
	testserver.WantCloseRefused(t, testwait.Receive(t, "the close once its issue is free", answered), apicode.CloseCheckPending, "live")
}

func TestTheRollbackFloorsRecorderWaitsForACloseThatSampledItsProgram(t *testing.T) {
	t.Parallel()
	t.Log("A program that no deploy was ever recorded for is no sampled program, and this test says nothing about its first deploy.")
	for _, tc := range []struct {
		name   string
		record func(ctx context.Context, database *store.Store, at time.Time) error
	}{
		{"it updates the sampled row", func(ctx context.Context, database *store.Store, at time.Time) error {
			return testserver.FloorRecordRun(ctx, database, apitest.AfterMergeC2, at)
		}},
		{"it inserts a newer row of the sampled program", func(ctx context.Context, database *store.Store, at time.Time) error {
			return testserver.FloorRecord(ctx, database, floorRouteInsert, apitest.CloseRepo, testserver.CloseDeployProgram, apitest.AfterMergeC2, at, "", testserver.CloseDeployActor)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, "", true, false)
			sampled := rig.currentDeploy(t)
			_, handler, closePID := rig.Serve(t, nil)
			ctx, atCommit, release := rig.pauseAtCommit(t)
			defer release()
			answered := rig.startClose(t, ctx, handler)
			testwait.Receive(t, "the close to compare its deploys and reach its commit", atCommit)
			recorder, recorderPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
			recorded := make(chan error, 1)
			at := apitest.DatabaseClock(t, rig.Database)
			go func() { recorded <- tc.record(context.Background(), recorder, at) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, closePID, recorderPID, recorded); early {
				t.Fatalf("the recorder wrote (%v) between the close's comparison and its commit: the current deploy is %+v, and the close compared %+v",
					err, rig.currentDeploy(t), sampled)
			}
			if held := rig.currentDeploy(t); held.ID != sampled.ID || held.Commit != sampled.Commit || !held.DeployedAt.Equal(sampled.DeployedAt) {
				t.Fatalf("the current deploy is %+v before the close commits, and the close compared %+v", held, sampled)
			}
			release()
			testserver.WantClosed(t, testwait.Receive(t, "the close", answered), core.CloseOutcomeClosedForTest)
			if err := testwait.Receive(t, "the recorder after the close", recorded); err != nil {
				t.Fatal(err)
			}
			if held := rig.currentDeploy(t); held.Commit != apitest.AfterMergeC2 {
				t.Fatalf("the current deploy is %+v after the recorder, want %s", held, apitest.AfterMergeC2)
			}
		})
	}
}

func TestACloseAndTheRollbackFloorsDeployFanOutBothFinish(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name  string
		exact bool
	}{{"an ordinary close", false}, {"an exact close", true}} {
		serve := func(t *testing.T) (rig closeDeployRig, handler http.Handler, closePID storetest.CurrentPID, tries *atomic.Int32) {
			t.Helper()
			rig = newCloseDeployRig(t, "", true, kind.exact)
			served, handler, closePID := rig.Serve(t, nil)
			tries = &atomic.Int32{}
			*api.ServerAfterIssueLoadForTest(served) = func(context.Context, string) { tries.Add(1) }
			return rig, handler, closePID, tries
		}
		finish := func(t *testing.T, rig closeDeployRig, response *httptest.ResponseRecorder, fanned <-chan error, tries *atomic.Int32) {
			t.Helper()
			if err := testwait.Receive(t, "the fan-out", fanned); err != nil {
				t.Errorf("the fan-out failed beside the close: %v", err)
			}
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			if got := tries.Load(); got != 1 {
				t.Errorf("the close took %d tries, want 1", got)
			}
			var announced int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'deploy.recorded'`,
				rig.Key).Scan(&announced); err != nil || announced != 1 {
				t.Errorf("the fan-out announced the deploy %d times, %v: want once", announced, err)
			}
		}
		t.Run(kind.name+" after the fan-out", func(t *testing.T) {
			t.Parallel()
			rig, handler, closePID, tries := serve(t)
			fanOut, fanOutPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
			selected, resumed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resumed) })
			t.Cleanup(release)
			fanned := make(chan error, 1)
			go func() {
				fanned <- floorFanOut(context.Background(), fanOut, rig.Key, func() {
					close(selected)
					<-resumed
				})
			}()
			testwait.Receive(t, "the fan-out to lock its deploy row", selected)
			answered := rig.startClose(t, t.Context(), handler)
			response, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, fanOutPID, closePID, answered)
			release()
			if !early {
				t.Error("the close waited for the deploy row that the fan-out holds")
				response = testwait.Receive(t, "the close once the fan-out goes on", answered)
			}
			finish(t, rig, response, fanned, tries)
		})
		t.Run(kind.name+" before the fan-out", func(t *testing.T) {
			t.Parallel()
			rig, handler, closePID, tries := serve(t)
			fanOut, fanOutPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
			ctx, atCommit, release := rig.pauseAtCommit(t)
			defer release()
			answered := rig.startClose(t, ctx, handler)
			testwait.Receive(t, "the close to hold its owner at its commit", atCommit)
			fanned := make(chan error, 1)
			go func() { fanned <- floorFanOut(context.Background(), fanOut, rig.Key, func() {}) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, closePID, fanOutPID, fanned); early {
				t.Fatalf("the fan-out ended (%v) before it waited for the owner that the close holds", err)
			}
			release()
			finish(t, rig, testwait.Receive(t, "the close", answered), fanned, tries)
		})
	}
}

func TestACloseWhoseDeployChangesAtEachTryStopsAfterThree(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name  string
		exact bool
	}{{"an ordinary close", false}, {"an exact close", true}} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, "", true, kind.exact)
			served, handler, _ := rig.Serve(t, func(sql string) {
				if !locksTheProgramSet(sql) {
					return
				}
				if err := testserver.FloorRecordRun(context.Background(), rig.Database, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database)); err != nil {
					t.Errorf("record a deploy before the close holds its program: %v", err)
				}
			})
			var tries atomic.Int32
			*api.ServerAfterIssueLoadForTest(served) = func(context.Context, string) { tries.Add(1) }
			response := testwait.Receive(t, "the close", rig.startClose(t, t.Context(), handler))
			testserver.WantCloseError(t, response, apicode.IssueChecksChanged)
			if got := tries.Load(); got != issuekit.CloseCheckAttempts {
				t.Errorf("the close took %d tries, want %d", got, issuekit.CloseCheckAttempts)
			}
		})
	}
}

type deployAhead struct {
	project  *lockstep.Hold
	recorded <-chan error
}

func (rig closeDeployRig) holdDeployAhead(t *testing.T) deployAhead {
	t.Helper()
	recorder, pid := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
	project := lockstep.HoldOwner(t, rig.Database, &lockstep.Hold{Name: apitest.AfterMergeProject + "'s owner lock"}, store.ProjectOwner(apitest.AfterMergeProject))
	recorded := testserver.RecordNewerDeploy(t, recorder)
	if err, early := storetest.WaitForQueuedBehind(t, project.Tx, pid, recorded); early {
		t.Fatalf("the recorder ended (%v) before it waited for its project's owner", err)
	}
	return deployAhead{project: project, recorded: recorded}
}

func (rig closeDeployRig) answerBehind(t *testing.T, deploy deployAhead, pid storetest.CurrentPID, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response, early := storetest.WaitForQueuedBehind(t, deploy.project.Tx, pid, answered); early {
		t.Fatalf("the close answered %d %s before the deploy ahead of it was recorded", response.Code, response.Body)
	}
	if holds, err := storetest.HoldsTransactionID(t.Context(), rig.Database, pid()); err != nil || holds {
		t.Errorf("while the close waits behind the deploy, its backend holds a transaction id: %t, %v; want none", holds, err)
	}
	deploy.project.Release()
	if err := testwait.Receive(t, "the recorder once its project is free", deploy.recorded); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "the close once the deploy ahead of it is recorded", answered)
}

func requireNoCloseOnTheDeployBeforeOneThatIsBeingRecorded(t *testing.T, route doneRoute) {
	t.Helper()
	for _, tc := range []struct{ name, program string }{
		{"its check names its program", testserver.CloseDeployProgram},
		{"its check names no program", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, tc.program, true, false)
			_, handler, pid := rig.Serve(t, nil)
			deploy := rig.holdDeployAhead(t)
			response := rig.answerBehind(t, deploy, pid, route.start(t, handler, rig.Key, false))
			apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
			apitest.RequireRefused(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "live")

			rig.Record(t, rig.Key, "live", "tester", "pass", apitest.AfterMergeC2)
			again := testwait.Receive(t, "the close at the new deploy", route.start(t, handler, rig.Key, false))
			apitest.RequireTaken(t, "close once the check passes at the new deploy", again, http.StatusOK)
			apitest.CloseCheckStatus(t, rig.Database, rig.Key, "done", true)
		})
	}
}

func TestAPatchDoesNotCloseOnTheDeployBeforeOneThatIsBeingRecorded(t *testing.T) {
	t.Parallel()
	requireNoCloseOnTheDeployBeforeOneThatIsBeingRecorded(t, patchToDone)
}

func TestAStateWriteDoesNotCloseOnTheDeployBeforeOneThatIsBeingRecorded(t *testing.T) {
	t.Parallel()
	requireNoCloseOnTheDeployBeforeOneThatIsBeingRecorded(t, stateToDone)
}

func TestACloseThatWaitsForItsIssueHoldsItsDeployKeys(t *testing.T) {
	t.Parallel()
	programKey := "deploy:" + apitest.CloseRepo + ":"
	for _, tc := range []struct {
		name    string
		route   doneRoute
		program string
		several bool
		keys    []string
	}{
		{"a PATCH", patchToDone, "", false, []string{"deploy-program-set:" + apitest.CloseRepo, programKey + testserver.CloseDeployProgram}},
		{"a state write", stateToDone, "", false, []string{"deploy-program-set:" + apitest.CloseRepo, programKey + testserver.CloseDeployProgram}},
		{"a state write that closes several issues", stateToDone, testserver.CloseDeployProgram, true,
			[]string{programKey + testserver.CloseDeployProgram, programKey + workerProgram}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, tc.program, true, false)
			named, closed := rig.Key, []string{rig.Key}
			if tc.several {
				rig.sampleWorker(t)
				other := rig.addPassingIssue(t, workerProgram)
				named = apitest.IssueOfProject(t, rig.Handler, apitest.AfterMergeProject, "Closed with the issues under it", "No check.\n")
				apitest.ReparentFormIssue(t, rig.Handler, rig.Key, named)
				apitest.ReparentFormIssue(t, rig.Handler, other, named)
				closed = append(closed, other, named)
			}
			holder, pid, answered := rig.startBesideItsHeldIssue(t, tc.route, named, tc.several)
			defer holder.Release()
			for _, key := range tc.keys {
				if !slices.Contains(testserver.AdvisoryKeyHolders(t, rig.Database, key), pid()) {
					t.Errorf("while the close waits for its issue, its backend does not hold the key %s", key)
				}
			}
			holder.Release()
			apitest.RequireTaken(t, "the close once its issue is free", testwait.Receive(t, "the close once its issue is free", answered), http.StatusOK)
			for _, key := range closed {
				apitest.CloseCheckStatus(t, rig.Database, key, "done", true)
			}
		})
	}
}

func TestSeveralClosesTakeEachDeployKeyOnceInOneOrder(t *testing.T) {
	t.Parallel()
	const program, worker, first, last = testserver.CloseDeployProgram, workerProgram, "acme/first", "acme/last"
	named := func(programs ...string) core.CloseDeploySampleForTest {
		sample := core.CloseDeploySampleForTest{Held: true}
		for _, name := range programs {
			sample.Deploys = append(sample.Deploys, model.Deploy{Program: name})
		}
		return sample
	}
	unnamed := func(programs ...string) core.CloseDeploySampleForTest {
		sample := named(programs...)
		sample.Implicit = true
		return sample
	}
	type read = map[string]core.CloseDeploySampleForTest
	for _, tc := range []struct {
		name  string
		reads []read
		want  []string
	}{
		{"two programs", []read{{first: named(worker)}, {first: named(program)}, {first: named(worker)}},
			[]string{first + " " + program, first + " " + worker}},
		{"one program, which one check does not name", []read{{first: named(program)}, {first: unnamed(program)}},
			[]string{first + " program set", first + " " + program}},
		{"several programs, which one check does not name", []read{{first: named(worker)}, {first: unnamed(program, worker)}},
			[]string{first + " program set", first + " " + worker}},
		{"two repositories", []read{{last: named(program)}, {last: unnamed(worker), first: named(worker)}, {first: named(program)}},
			[]string{first + " " + program, first + " " + worker, last + " program set", last + " " + program, last + " " + worker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := make([]*core.CloseCheckRead, len(tc.reads))
			for i, deploys := range tc.reads {
				reads[i] = core.CloseReadOfDeploysForTest(deploys)
			}
			statements := &apitest.StatementCounter{}
			config := storetest.Open(t).Pool.Config()
			config.ConnConfig.Tracer = statements
			traced, _ := apitest.OneConnectionStoreOn(t, config)
			if err := pgx.BeginFunc(t.Context(), traced.Pool, func(tx pgx.Tx) error {
				return issuekit.LockCloseReads(t.Context(), tx, reads...)
			}); err != nil {
				t.Fatal(err)
			}
			var taken []string
			for _, sent := range statements.Sent {
				switch {
				case locksTheProgramSet(sent.Sql):
					taken = append(taken, fmt.Sprintf("%v program set", sent.Args[0]))
				case strings.Contains(sent.Sql, "'deploy:'"):
					taken = append(taken, fmt.Sprintf("%v %v", sent.Args[0], sent.Args[1]))
				}
			}
			if !slices.Equal(taken, tc.want) {
				t.Errorf("the closes took the deploy keys %q, want %q", taken, tc.want)
			}
		})
	}
}

func TestAStatusChangeStepDoesNotCloseOnADeployReadBeforeAnEarlierStep(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, false)
	parent := apitest.IssueOfProject(t, rig.Handler, apitest.AfterMergeProject, "Closed with the issues under it", "No check.\n")
	child := apitest.IssueOfProject(t, rig.Handler, apitest.AfterMergeProject, "Closed before the deploy", "No check.\n")
	apitest.ReparentFormIssue(t, rig.Handler, rig.Key, parent)
	apitest.ReparentFormIssue(t, rig.Handler, child, rig.Key)
	served, handler, pid := rig.Serve(t, nil)
	stepped, resumed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(resume)
	*api.ServerStatusChangeAfterStepForTest(served) = func(_ context.Context, step int) {
		if step == 0 {
			close(stepped)
			<-resumed
		}
	}
	path, body := "/api/v1/issues/"+parent+"/status-change", map[string]any{"status": "done", "include_children": true}
	answered := apitest.StartJSONRequest(t, t.Context(), handler, http.MethodPost, path, body)
	testwait.Receive(t, "the first step to commit", stepped)
	deploy := rig.holdDeployAhead(t)
	resume()
	response := rig.answerBehind(t, deploy, pid, answered)
	apitest.CloseCheckStatus(t, rig.Database, child, "done", true)
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
	apitest.CloseCheckStatus(t, rig.Database, parent, "triage", false)
	apitest.RequireRefused(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "live")
	if got, want := testserver.ChangedOf(t, response), []string{child + " done under " + rig.Key}; !slices.Equal(got, want) {
		t.Errorf("the refusal names the changes %v, want %v", got, want)
	}

	*api.ServerStatusChangeAfterStepForTest(served) = nil
	rig.Record(t, rig.Key, "live", "tester", "pass", apitest.AfterMergeC2)
	repeated := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	apitest.RequireTaken(t, "repeat the status change once the check passes at the new deploy", repeated, http.StatusOK)
	if got, want := testserver.ChangedOf(t, repeated), []string{rig.Key + " done under " + parent, parent + " done under "}; !slices.Equal(got, want) {
		t.Errorf("the repeat changed %v, want %v", got, want)
	}
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "done", true)
	apitest.CloseCheckStatus(t, rig.Database, parent, "done", true)
}

func TestARefusedCloseWaitsForItsOwnerWithoutHoldingOffDeploys(t *testing.T) {
	t.Parallel()
	for _, route := range []doneRoute{patchToDone, stateToDone} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, "", false, false)
			read, err := issuekit.Of(rig.Served.Server).ReadCloseChecks(t.Context(), rig.Key, nil, false)
			if err != nil || read == nil || read.Refusal == nil {
				t.Fatalf("the close read %+v, %v, want a check refusal", read, err)
			}
			recorder, recorderPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
			holder, pid, answered := rig.startBesideItsHeldIssue(t, route, rig.Key, false)
			defer holder.Release()
			recorded := testserver.RecordNewerDeploy(t, recorder)
			if err, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, pid, recorderPID, recorded); !early {
				t.Fatal("a deploy waits behind a close whose checks already refuse it")
			} else if err != nil {
				t.Fatal(err)
			}
			holder.Release()
			apitest.RequireRefused(t, testwait.Receive(t, "the refused close once its owner is free", answered), http.StatusConflict, apitest.CloseCheckNotPassing, "live")
			apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
		})
	}
}
