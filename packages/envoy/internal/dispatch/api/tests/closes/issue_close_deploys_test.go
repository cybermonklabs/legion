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
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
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

const personalDoneDeployChecks = `:::check{#c-deploy-step when="after_merge" subject="production" program="dispatch" surface="cli" run="Read the deploy row written by the workflow." negative_control="Withhold the row."}
The workflow wrote the row for this deploy.
:::

:::check{#c-real-live when="after_merge" subject="production" program="dispatch" surface="cli" run="Read the live program's result." negative_control="Use a result at the old deploy."}
The live program answers at this deploy.
:::

:::check{#c-before when="before_merge"}
The merged pull request's head passed.
:::
`

func newPersonalDoneDeployRig(t *testing.T) (testserver.CloseRig, *apitest.AfterMergeGitHub) {
	t.Helper()
	return newPersonalDoneDeployRigForProgram(t, "dispatch")
}

func newPersonalDoneDeployRigForProgram(t *testing.T, program string) (testserver.CloseRig, *apitest.AfterMergeGitHub) {
	t.Helper()
	rig, github := testserver.NewAfterMergeCloseRig(t, "DONE")
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, strings.ReplaceAll(personalDoneDeployChecks, `program="dispatch"`, `program="`+program+`"`))
	rig.ProtectedMergeAt(t, 31, apitest.HeadCommit, apitest.AfterMergeM)
	github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	return rig, github
}

func recordPersonalDoneDeploy(t *testing.T, rig testserver.CloseRig, commit string, at time.Time) {
	t.Helper()
	recordPersonalDoneProgramDeploy(t, rig, "dispatch", commit, at)
}

func recordPersonalDoneProgramDeploy(t *testing.T, rig testserver.CloseRig, program, commit string, at time.Time) {
	t.Helper()
	_, wrote, err := delivery.RecordDeploy(t.Context(), rig.Database.Pool, events.NewBroker(), model.Deploy{
		Repo: apitest.CloseRepo, Program: program, Commit: commit, DeployedAt: at,
		RecordedBy: model.Actor{Kind: "system", ID: "fixture-deploy-workflow"},
	})
	if err != nil || !wrote {
		t.Fatalf("record deploy %s: wrote=%t, err=%v", commit, wrote, err)
	}
}

func patchPersonalDone(t *testing.T, rig testserver.CloseRig, caller testserver.TourCaller) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(personalDoneRequest(t, rig, caller))
}

func personalDoneRequest(t *testing.T, rig testserver.CloseRig, caller testserver.TourCaller) *http.Request {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/api/v1/issues/" + rig.Issue,
	}})
	return rig.Request(t, route, testserver.TourRequest{As: caller, Body: map[string]any{"status": "done"}}, "")
}

func requirePersonalDoneStanding(t *testing.T, rig testserver.CloseRig, check, commit, answer, reason string) {
	t.Helper()
	standing := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check).PassStands
	if standing.Answer != answer || standing.Reason != reason || standing.Deploy == nil || standing.Deploy.Commit != commit {
		t.Fatalf("%s stands %+v at deploy %+v; want %s/%s on %s", check, standing, standing.Deploy, answer, reason, commit)
	}
}

func requireOrdinaryPersonalDone(t *testing.T, rig testserver.CloseRig, response *httptest.ResponseRecorder) {
	t.Helper()
	apitest.WantStatus(t, "the signed-in person records ordinary Done", response, http.StatusOK)
	state := rig.CloseState(t, testserver.TourPerson("alice"))
	if rig.Status(t) != "done" || state.Disposition == nil || *state.Disposition != "ordinary" || state.CloseRequestID != nil {
		t.Fatalf("expected ordinary Done with no close request; status=%s state=%+v", rig.Status(t), state)
	}
	if closed := rig.Events(t, "issue.closed"); closed != 1 {
		t.Fatalf("got %d issue.closed events; want one", closed)
	}
	mark := rig.ClosedMark(t)
	if mark == nil || mark.Disposition != "ordinary" || mark.RequestID != nil || mark.Actor.Kind != "user" ||
		mark.Actor.ID != "alice" || !mark.Actor.Proven {
		t.Fatalf("issue.closed has mark %+v; want ordinary Done by proven user alice without a request", mark)
	}
}

func TestAPersonCanRecordOrdinaryDoneWhileBothNewDeployResultsAreMissing(t *testing.T) {
	t.Parallel()
	rig, _ := newPersonalDoneDeployRig(t)
	at := apitest.DatabaseClock(t, rig.Database)
	passPersonalDoneBeforeMerge(t, rig)
	recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC1, at.Add(-time.Minute))
	for _, check := range []string{"c-deploy-step", "c-real-live"} {
		testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.AfterMergeC1)
		requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC1, "yes", "")
	}
	recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database))
	for _, check := range []string{"c-deploy-step", "c-real-live"} {
		requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
	}
	path := "/api/v1/issues/" + rig.Issue + "/results"
	before := apitest.WantStatus(t, "read results before Done",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK).Body.String()
	revision := rig.Revision(t)
	requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, testserver.TourPerson("alice")))
	history := apitest.WantStatus(t, "read issue history after Done", apitest.DispatchRequest(t, rig.Handler,
		http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", rig.Issue, revision), nil, "alice"), http.StatusOK)
	events := apitest.DecodeBody[[]struct {
		Type    string                  `json:"type"`
		Actor   model.Actor             `json:"actor"`
		Payload model.IssueEventPayload `json:"payload"`
	}](t, history)
	if len(events) != 1 || events[0].Type != "issue.closed" || events[0].Actor.Kind != "user" ||
		events[0].Actor.ID != "alice" || !events[0].Actor.Proven || !events[0].Payload.ClosedByPerson || events[0].Payload.Status != "done" {
		t.Fatalf("the dashboard Done wrote unexpected issue history: %s", history.Body)
	}
	after := apitest.WantStatus(t, "read results after Done",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK).Body.String()
	if after != before {
		t.Fatal("ordinary Done changed the result read")
	}
	if requests := rig.CloseRecords(t); requests != 0 {
		t.Fatalf("ordinary Done stored %d close requests; want none", requests)
	}
}

func passPersonalDoneBeforeMerge(t *testing.T, rig testserver.CloseRig) {
	t.Helper()
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-before", "tester", "pass", apitest.HeadCommit)
	rig.PassStands(t, "c-before", "yes")
}

func recordPersonalDonePrevious(t *testing.T, rig testserver.CloseRig, step, live string) {
	t.Helper()
	recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC1, apitest.DatabaseClock(t, rig.Database))
	for _, result := range []struct{ check, verdict string }{{"c-deploy-step", step}, {"c-real-live", live}} {
		switch result.verdict {
		case "pass":
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, result.check, "tester", "pass", apitest.AfterMergeC1)
			requirePersonalDoneStanding(t, rig, result.check, apitest.AfterMergeC1, "yes", "")
		case "fail":
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, result.check, "tester", "fail", apitest.AfterMergeC1)
			requirePersonalDoneStanding(t, rig, result.check, apitest.AfterMergeC1, "no", "fail")
		case "":
			requirePersonalDoneStanding(t, rig, result.check, apitest.AfterMergeC1, "unknown", "no_result_from_deploy")
		}
	}
}

func recordPersonalDoneCurrent(t *testing.T, rig testserver.CloseRig) {
	t.Helper()
	recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database))
	for _, check := range []string{"c-deploy-step", "c-real-live"} {
		requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
	}
}

func newPendingPersonalDoneRig(t *testing.T) (testserver.CloseRig, *apitest.AfterMergeGitHub) {
	t.Helper()
	rig, github := newPersonalDoneDeployRig(t)
	passPersonalDoneBeforeMerge(t, rig)
	recordPersonalDonePrevious(t, rig, "pass", "pass")
	recordPersonalDoneCurrent(t, rig)
	return rig, github
}

func requirePersonalDoneOpen(t *testing.T, rig testserver.CloseRig) {
	t.Helper()
	state := rig.CloseState(t, testserver.TourPerson("alice"))
	if rig.Status(t) != "triage" || state.State != "open" || state.Disposition != nil || state.CloseRequestID != nil {
		t.Fatalf("the refused Done changed the issue: status=%s close=%+v", rig.Status(t), state)
	}
	if count := rig.Events(t, "issue.closed"); count != 0 {
		t.Fatalf("the refused Done wrote %d issue.closed events; want none", count)
	}
}

func TestPersonalDoneDuringADeployChecksEachProductionResult(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		previousStep, priorLive string
		currentStep             string
		wantDone                bool
	}{
		{"current pass and one valid pending result", "", "pass", "pass", true},
		{"current failure and one valid pending result", "pass", "pass", "fail", false},
		{"one missing result never passed", "pass", "", "", false},
		{"one missing result failed on the preceding deploy", "pass", "fail", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newPersonalDoneDeployRig(t)
			passPersonalDoneBeforeMerge(t, rig)
			recordPersonalDonePrevious(t, rig, row.previousStep, row.priorLive)
			recordPersonalDoneCurrent(t, rig)
			if row.currentStep != "" {
				testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-deploy-step", "tester", row.currentStep, apitest.AfterMergeC2)
				if row.currentStep == "pass" {
					requirePersonalDoneStanding(t, rig, "c-deploy-step", apitest.AfterMergeC2, "yes", "")
				} else {
					requirePersonalDoneStanding(t, rig, "c-deploy-step", apitest.AfterMergeC2, "no", "fail")
				}
			}
			result := patchPersonalDone(t, rig, testserver.TourPerson("alice"))
			if row.wantDone {
				requireOrdinaryPersonalDone(t, rig, result)
				requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
				return
			}
			if row.currentStep == "fail" {
				apitest.RequireRefused(t, result, http.StatusConflict, apitest.CloseCheckNotPassing, "c-deploy-step (no, fail)")
			} else {
				testserver.WantCloseError(t, result, apicode.IssueChecksNotPassing)
			}
			requirePersonalDoneOpen(t, rig)
		})
	}
}

func TestPersonalDoneDoesNotSkipThePrecedingDeployOrCheckVersion(t *testing.T) {
	t.Parallel()
	t.Run("a successful intermediate deployment was recorded late", func(t *testing.T) {
		t.Parallel()
		rig, github := newPersonalDoneDeployRigForProgram(t, delivery.TimelineProgram)
		passPersonalDoneBeforeMerge(t, rig)
		github.Carry("main", apitest.IntegrationCommit, apitest.AfterMergeC2)
		github.Hold(apitest.AfterMergeM, apitest.IntegrationCommit)
		recordPersonalDoneProgramDeploy(t, rig, delivery.TimelineProgram, apitest.AfterMergeC1, apitest.DatabaseClock(t, rig.Database))
		for _, check := range []string{"c-deploy-step", "c-real-live"} {
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.AfterMergeC1)
			requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC1, "yes", "")
		}
		intermediateAt := apitest.DatabaseClock(t, rig.Database)
		recordPersonalDoneProgramDeploy(t, rig, delivery.TimelineProgram, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database))
		apitest.SeedExec(t, rig.Database, "the successful intermediate timeline run reconciled after the latest deploy", `
			insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', 311, 1, '', $4, $3, now())`,
			apitest.CloseRepo, apitest.IntegrationCommit, intermediateAt, delivery.DeployedEventActor)
		for _, check := range []string{"c-deploy-step", "c-real-live"} {
			requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
		}
		testserver.WantCloseError(t, patchPersonalDone(t, rig, testserver.TourPerson("alice")), apicode.IssueChecksNotPassing)
		requirePersonalDoneOpen(t, rig)
	})
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, testserver.CloseRig, *apitest.AfterMergeGitHub)
	}{
		{"first deployment", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDoneCurrent(t, rig)
		}},
		{"only the deploy before the preceding one passed", func(t *testing.T, rig testserver.CloseRig, github *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "pass")
			recordPersonalDoneCurrent(t, rig)
			github.Carry("main", apitest.IntegrationCommit)
			github.Hold(apitest.AfterMergeM, apitest.IntegrationCommit)
			recordPersonalDoneDeploy(t, rig, apitest.IntegrationCommit, apitest.DatabaseClock(t, rig.Database))
			for _, check := range []string{"c-deploy-step", "c-real-live"} {
				requirePersonalDoneStanding(t, rig, check, apitest.IntegrationCommit, "unknown", "no_result_from_deploy")
			}
		}},
		{"a prior-window pass named an undeployed build", func(t *testing.T, rig testserver.CloseRig, github *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "")
			github.Hold(apitest.AfterMergeM, apitest.IntegrationCommit)
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "pass", apitest.IntegrationCommit)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "unknown", "no_result_from_deploy")
			recordPersonalDoneCurrent(t, rig)
		}},
		{"an unlabelled preceding result has a different repository identity", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "")
			id := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "pass", apitest.AfterMergeC1)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "yes", "")
			tag, err := rig.Database.Pool.Exec(t.Context(), `update check_results
				set commit_repo = null, commit_repository_id = $2 where id = $1`,
				id, apitest.TestRepositoryIDOf(apitest.InclusionRepo))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("record the prior result's original repository identity: %d rows, %v", tag.RowsAffected(), err)
			}
			recordPersonalDoneCurrent(t, rig)
		}},
		{"a pass on the preceding build was retracted", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "")
			id := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "pass", apitest.AfterMergeC1)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "yes", "")
			apitest.WantStatus(t, "the tester retracts the preceding pass", apitest.RetractAsSession(t, rig.Handler,
				id, "ses-tester", "The result was recorded against the wrong installation."), http.StatusCreated)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "unknown", "no_result_from_deploy")
			if pass := apitest.ResultRead(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "c-real-live", id); pass.Retracted == nil {
				t.Fatalf("the retracted pass is still reported as unretracted: %+v", pass)
			}
			recordPersonalDoneCurrent(t, rig)
		}},
		{"a later failure replaced standing of a preceding pass", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "pass")
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC1)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "no", "fail")
			recordPersonalDoneCurrent(t, rig)
		}},
		{"a later measurement superseded the preceding pass after deployment", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "")
			branch := map[string]any{"run_branch": "main"}
			pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Issue, "bob",
				apitest.ResultBody("c-real-live", "pass", apitest.AfterMergeC1, branch)).ID
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "yes", "")
			recordPersonalDoneCurrent(t, rig)
			later := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Issue, "bob",
				apitest.ResultBody("c-real-live", "pass", apitest.AfterMergeC1, branch)).ID
			annotated := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+later+"/supersession",
				apitest.SupersessionBody(pass, "A later independent measurement superseded this one."), "alice")
			apitest.WantStatus(t, "supersede the preceding build's pass", annotated, http.StatusOK)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
		}},
		{"a plausible later failure has no recorded repository identity", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "pass")
			recordPersonalDoneCurrent(t, rig)
			failure := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC1)
			tag, err := rig.Database.Pool.Exec(t.Context(), `update check_results
				set commit_repo = null, commit_repository_id = null where id = $1`, failure)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("restore a recorded result with ambiguous identity: %d rows, %v", tag.RowsAffected(), err)
			}
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
		}},
		{"one preceding pass was for older approved check text", func(t *testing.T, rig testserver.CloseRig, _ *apitest.AfterMergeGitHub) {
			recordPersonalDonePrevious(t, rig, "pass", "pass")
			verification := apitest.ReadResults(t, rig.Handler, rig.Issue).VerificationArtifactID
			apitest.ReviseDocument(t, rig.Handler, verification, "The live program answers at this deploy.",
				"The live program reports the version written by the workflow.", 2)
			apitest.ApproveVersion(t, rig.Handler, verification, "alice", 2)
			requirePersonalDoneStanding(t, rig, "c-deploy-step", apitest.AfterMergeC1, "yes", "")
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC1, "unknown", "no_result_from_deploy")
			recordPersonalDoneCurrent(t, rig)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, github := newPersonalDoneDeployRig(t)
			passPersonalDoneBeforeMerge(t, rig)
			row.prepare(t, rig, github)
			testserver.WantCloseError(t, patchPersonalDone(t, rig, testserver.TourPerson("alice")), apicode.IssueChecksNotPassing)
			requirePersonalDoneOpen(t, rig)
		})
	}
}

func TestPersonalDoneCountsDeploymentsSeparatelyWhenTheyRunTheSameCommit(t *testing.T) {
	t.Parallel()
	for _, earlier := range []string{"pass", "fail"} {
		t.Run(earlier, func(t *testing.T) {
			t.Parallel()
			rig, _ := newPersonalDoneDeployRig(t)
			passPersonalDoneBeforeMerge(t, rig)
			recordPersonalDonePrevious(t, rig, "pass", earlier)
			_, wrote, err := delivery.RecordDeploy(t.Context(), rig.Database.Pool, events.NewBroker(), model.Deploy{
				Repo: apitest.CloseRepo, Program: "dispatch", Commit: apitest.AfterMergeC1,
				DeployedAt: apitest.DatabaseClock(t, rig.Database), Generation: new(int64(2)),
				RecordedBy: model.Actor{Kind: "system", ID: "fixture-deploy-workflow"},
			})
			if err != nil || !wrote {
				t.Fatalf("record a distinct deployment of the same commit: wrote=%t, err=%v", wrote, err)
			}
			for _, check := range []string{"c-deploy-step", "c-real-live"} {
				requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC1, "unknown", "no_result_from_deploy")
			}
			response := patchPersonalDone(t, rig, testserver.TourPerson("alice"))
			if earlier == "pass" {
				requireOrdinaryPersonalDone(t, rig, response)
				return
			}
			testserver.WantCloseError(t, response, apicode.IssueChecksNotPassing)
			requirePersonalDoneOpen(t, rig)
		})
	}
	t.Run("an intervening deployment passed", func(t *testing.T) {
		t.Parallel()
		rig, _ := newPersonalDoneDeployRig(t)
		passPersonalDoneBeforeMerge(t, rig)
		recordPersonalDonePrevious(t, rig, "pass", "fail")
		recordPersonalDoneCurrent(t, rig)
		for _, check := range []string{"c-deploy-step", "c-real-live"} {
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.AfterMergeC2)
			requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC2, "yes", "")
		}
		recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC1, apitest.DatabaseClock(t, rig.Database))
		for _, check := range []string{"c-deploy-step", "c-real-live"} {
			requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC1, "unknown", "no_result_from_deploy")
		}
		requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, testserver.TourPerson("alice")))
	})
}

func TestPersonalDoneKeepsALateFailureAtTheCommittedCloseAcrossRedeploys(t *testing.T) {
	t.Parallel()
	rig, _ := newPendingPersonalDoneRig(t)
	requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, testserver.TourPerson("alice")))
	var sequence int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'issue.closed'`, rig.Issue).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC1, apitest.DatabaseClock(t, rig.Database))
	recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database))
	failure := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC2)
	var marked int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce((payload->>'after_personal_done')::bigint, 0)
		from events where issue_key = $1 and type = 'result.recorded' and payload->>'result_id' = $2`, rig.Issue, failure).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked == 0 || marked != sequence || rig.CloseRecords(t) != 0 || rig.Events(t, "issue.closed") != 1 {
		t.Fatalf("redeploy changed the close or detached its exact failure: marked=%d, close_sequence=%d", marked, sequence)
	}
}

func TestPersonalDoneRefusesDeliveryFromADifferentPullWithTheSameCommits(t *testing.T) {
	t.Parallel()
	rig, _ := newPendingPersonalDoneRig(t)
	work := apitest.CloseTask("work", map[string]any{"merges": true})
	apitest.WantStatus(t, "register the delivery task", rig.PutPlan(t, uuid.NewString(),
		map[string]any{"tasks": []any{work}}), http.StatusOK)
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":31}`)
	other := apitest.CreatedIssue(t, "another issue takes the original pull's delivery credit",
		apitest.CreateIssueUnder(t, rig.Handler, rig.Project, "Another delivery", "", map[string]any{"spec": "A spec\n"}))
	apitest.SeedExec(t, rig.Database, "the original pull no longer delivers the accepted task",
		`update pull_request_heads set issue_key = $1 where repo = $2 and number = 31`, other.Key, apitest.CloseRepo)
	rig.ProtectedMergeAt(t, 32, apitest.HeadCommit, apitest.AfterMergeM)
	response := patchPersonalDone(t, rig, testserver.TourPerson("alice"))
	apitest.RequireRefused(t, response, http.StatusConflict, apicode.CloseDeliveryMissing.Name(), "work")
	requirePersonalDoneOpen(t, rig)
}

func TestPersonalDoneKeepsTheStandingPrecedingPassAfterALaterResult(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		adjust func(*testing.T, testserver.CloseRig)
	}{
		{"repeat pass", func(t *testing.T, rig testserver.CloseRig) {
			testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "pass", apitest.AfterMergeC1)
		}},
		{"repeat pass with no recorded repository", func(t *testing.T, rig testserver.CloseRig) {
			id := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "pass", apitest.AfterMergeC1)
			apitest.SeedExec(t, rig.Database, "restore a legacy repeat with no repository",
				`update check_results set commit_repo = null, commit_repository_id = null where id = $1`, id)
		}},
		{"later failure retracted", func(t *testing.T, rig testserver.CloseRig) {
			id := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC1)
			apitest.WantStatus(t, "retract the later failure",
				apitest.RetractAsPerson(t, rig.Handler, id, "The failure measured a different task."), http.StatusCreated)
		}},
		{"later failure independently superseded", func(t *testing.T, rig testserver.CloseRig) {
			failed := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Issue, "bob",
				apitest.ResultBody("c-real-live", "fail", apitest.AfterMergeC1, map[string]any{"failed": 1, "run_branch": "main"})).ID
			repeat := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Issue, "bob",
				apitest.ResultBody("c-real-live", "pass", apitest.AfterMergeC1, map[string]any{"run_branch": "main"})).ID
			apitest.WantStatus(t, "supersede only the later failure",
				apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+repeat+"/supersession",
					apitest.SupersessionBody(failed, "An independent measurement superseded the later failure."), "alice"), http.StatusOK)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newPendingPersonalDoneRig(t)
			row.adjust(t, rig)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC2, "unknown", "no_result_from_deploy")
			requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, testserver.TourPerson("alice")))
		})
	}
}

func TestPersonalDoneDuringADeployRefusesAProvenPersonScopedSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		currentPasses bool
	}{
		{"both fresh results absent", false},
		{"the same caller can close after both fresh passes", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newPendingPersonalDoneRig(t)
			caller := testserver.NewBrokerCaller(t)
			const token = "the-persons-session-token"
			rig.BrokerSays(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
			who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
			identity := apitest.DecodeBody[apitest.MeAnswer](t, apitest.WantStatus(t, "read the bearer session identity", who, http.StatusOK))
			if identity.Session == nil || *identity.Session != apitest.BrokerTestSession ||
				identity.Person == nil || *identity.Person != "alice" || identity.ProjectScope == nil || *identity.ProjectScope != "person" {
				t.Fatalf("broker admitted %+v, want a proven session with alice's person scope", identity)
			}
			if row.currentPasses {
				for _, check := range []string{"c-deploy-step", "c-real-live"} {
					testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.AfterMergeC2)
					requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC2, "yes", "")
				}
			}
			person := testserver.TourPerson("alice")
			revision := rig.Revision(t)
			var before string
			results := func() string {
				t.Helper()
				read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+rig.Issue+"/results", nil, "alice")
				return apitest.WantStatus(t, "read the person's current results", read, http.StatusOK).Body.String()
			}
			if !row.currentPasses {
				before = results()
			}
			response := patchPersonalDone(t, rig, testserver.TourCaller{Token: token, Broker: caller})
			if !row.currentPasses {
				testserver.WantCloseError(t, response, apicode.IssueChecksNotPassing)
				requirePersonalDoneOpen(t, rig)
				if got := rig.Revision(t); got != revision || results() != before {
					t.Fatalf("the refused session changed revision or results: revision %d -> %d", revision, got)
				}
				history := apitest.ReadFeed(t, rig.Handler, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", rig.Issue, revision))
				if len(history) != 0 || rig.CloseRecords(t) != 0 {
					t.Fatalf("the refused session changed issue history or created a close request: %+v", history)
				}
				requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, person))
				if results() != before {
					t.Fatal("the person closed the same issue but changed its result evidence")
				}
				return
			}
			apitest.WantStatus(t, "the same person-scoped session records Done after both passes", response, http.StatusOK)
			mark := rig.ClosedMark(t)
			if mark == nil || mark.Disposition != "ordinary" || mark.RequestID != nil || mark.Actor.Owner == nil || *mark.Actor.Owner != "alice" {
				t.Fatalf("expected the person's session to write ordinary Done, got %+v", mark)
			}
			apitest.RequireSessionProven(t, "the ordinary close actor", mark.Actor, true)
		})
	}
}

func TestPersonalDoneRefusesCommandBarGrantsThatCanCloseOrdinarily(t *testing.T) {
	t.Parallel()
	for _, grantKind := range []string{core.GoingGrantSignIn, core.GoingGrantToken} {
		t.Run(grantKind, func(t *testing.T) {
			t.Parallel()
			rig, _ := newPendingPersonalDoneRig(t)
			options, github := testserver.AfterMergeGitHubOptions(t, nil)
			github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
			github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
			options.Store = rig.Database
			witness := testserver.NewCookieCommandWitnessOn(t, options)
			input := map[string]string{"words": "Close the issue"}
			var created *httptest.ResponseRecorder
			if grantKind == core.GoingGrantSignIn {
				created = apitest.DispatchRequest(t, witness.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
			} else {
				token := apitest.MintPersonalToken(t, witness.Alice, "", "fixture close authority", []string{model.ScopePerson})
				created = apitest.AgentRequest(t, witness.Handler, http.MethodPost, apitest.CommandBarRuns, input, token.Token)
			}
			run := apitest.DecodeBody[struct{ ID string }](t, apitest.WantStatus(t, "create the command-bar run", created, http.StatusCreated)).ID
			var storedKind string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select kind from going_run_grants where run_id = $1`, run).Scan(&storedKind); err != nil || storedKind != grantKind {
				t.Fatalf("the run kept grant kind %q, %v; want %s", storedKind, err, grantKind)
			}
			server := going.Of(witness.Server.Server)
			caller, err := server.GoingGrantCallerOn(t.Context(), rig.Database.Pool, run, time.Time{}, false)
			if err != nil {
				t.Fatalf("resolve the granted command-bar caller: %v", err)
			}
			if acting := caller.Actor.Act; acting == nil || acting.Run != run || caller.Actor.ID != apitest.CommandWitnessAlice || !caller.Actor.Credential.IsPerson() {
				t.Fatalf("the command bar did not resolve to the person's acting grant")
			}
			patch := goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/issues/" + rig.Issue, Body: []byte(`{"status":"done"}`)}
			revision := rig.Revision(t)
			var kept core.GoingKept
			mutation := &core.GoingRouteMutation{Item: rig.Issue, Fields: []string{"status"}, Sequence: &revision,
				Keep: func(_ context.Context, _ pgx.Tx, effect core.GoingKept) error {
					kept = effect
					return nil
				}}
			answer, _, _ := server.ServeGoingWrite(t.Context(), caller, patch, mutation)
			if answer.Status != http.StatusConflict || !strings.Contains(string(answer.Body), apicode.IssueChecksNotPassing.Name()) ||
				!strings.Contains(string(answer.Body), "c-real-live") {
				t.Fatalf("the command bar must be refused for missing production results: %d %s", answer.Status, answer.Body)
			}
			requirePersonalDoneOpen(t, rig)
			if rig.Revision(t) != revision || rig.CloseRecords(t) != 0 || kept.Effect != nil {
				t.Fatal("a refused command bar close wrote history or a close request")
			}
			for _, check := range []string{"c-deploy-step", "c-real-live"} {
				testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.AfterMergeC2)
				requirePersonalDoneStanding(t, rig, check, apitest.AfterMergeC2, "yes", "")
			}
			revision = rig.Revision(t)
			answer, _, _ = server.ServeGoingWrite(t.Context(), caller, patch, mutation)
			if answer.Status != http.StatusOK {
				t.Fatalf("the same acting grant must close once the new checks pass: %d %s", answer.Status, answer.Body)
			}
			if kept.Effect == nil || kept.Effect.Item != rig.Issue || string(kept.Effect.After["status"]) != `"done"` {
				t.Fatalf("the command did not land a Done change for %s: %+v", rig.Issue, kept.Effect)
			}
			mark := rig.ClosedMark(t)
			if mark == nil || mark.Disposition != "ordinary" || mark.ProductionResultsPending || mark.Actor.Act == nil || mark.Actor.Act.Run != run {
				t.Fatalf("the close must be ordinary and name the acting command: %+v", mark)
			}
		})
	}
}

func TestPersonalDoneReadsAnApprovedCheckChangedDuringItsWrite(t *testing.T) {
	t.Parallel()
	rig, _ := newPendingPersonalDoneRig(t)
	verification := apitest.ReadResults(t, rig.Handler, rig.Issue).VerificationArtifactID
	read, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var held atomic.Bool
	rig.Served.Hooks.AfterCloseSettlement = func(_ context.Context, key string) {
		if key == rig.Issue && held.CompareAndSwap(false, true) {
			close(read)
			<-resume
		}
	}
	caller := testserver.TourPerson("alice")
	response := apitest.StartResultRequest(rig.Handler, personalDoneRequest(t, rig, caller))
	select {
	case <-read:
	case early := <-response:
		t.Fatalf("Done answered before checking the approved document: %d %s", early.Code, early.Body)
	case <-testwait.Context(t).Done():
		t.Fatal("Done did not settle its sampled document")
	}
	apitest.ReviseDocument(t, rig.Handler, verification, "The live program answers at this deploy.",
		"The live program reports the version written by the workflow.", 2)
	apitest.ApproveVersion(t, rig.Handler, verification, "alice", 2)
	release()
	apitest.RequireRefused(t, testwait.Receive(t, "Done after the approved check changed", response),
		http.StatusConflict, apitest.CloseCheckNotPassing, "c-real-live")
	requirePersonalDoneOpen(t, rig)
}

func TestVerifiedCloseStillWaitsForEachResultDuringAPersonalDoneWindow(t *testing.T) {
	t.Parallel()
	rig, _ := newPendingPersonalDoneRig(t)
	person := testserver.TourPerson("alice")
	testserver.WantCloseRefused(t, rig.Close(t, person, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "c-deploy-step", "c-real-live")
	requirePersonalDoneOpen(t, rig)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-deploy-step", "tester", "pass", apitest.AfterMergeC2)
	refusal := testserver.WantCloseRefused(t, rig.Close(t, person, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "c-real-live")
	if strings.Contains(refusal.Reason, "c-deploy-step") {
		t.Fatalf("the verified close still reports the passing check: %s", refusal.Reason)
	}
	requirePersonalDoneOpen(t, rig)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "pass", apitest.AfterMergeC2)
	request := uuid.NewString()
	testserver.WantClosed(t, rig.Close(t, person, request, rig.Revision(t)), core.CloseOutcomeClosedForTest)
	mark := rig.ClosedMark(t)
	if mark == nil || mark.Disposition != "verified" || mark.RequestID == nil || *mark.RequestID != request {
		t.Fatalf("explicit Close with current passes recorded %+v, want verified with request %s", mark, request)
	}
}

func TestPersonalDoneDoesNotExposeAnEligiblePrivateIssue(t *testing.T) {
	t.Parallel()
	rig, _ := newPendingPersonalDoneRig(t)
	testserver.SeedMember(t, rig.Database, rig.Served.Deps, apitest.UnlistedPerson, "full", "")
	apitest.SeedExec(t, rig.Database, "make the otherwise eligible project private",
		`update projects set owner = 'alice', visibility = 'private' where key = $1`, rig.Project)
	apitest.WantStatus(t, "the other person is signed in", apitest.DispatchRequest(t, rig.Handler,
		http.MethodGet, "/api/v1/whoami", nil, apitest.UnlistedPerson), http.StatusOK)
	apitest.WantStatus(t, "the eligible private issue remains hidden", patchPersonalDone(t, rig,
		testserver.TourPerson(apitest.UnlistedPerson)), http.StatusNotFound)
	requirePersonalDoneOpen(t, rig)
	requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, testserver.TourPerson("alice")))
}

func TestPersonalDoneRefusesAVisibleIssueToAReadOnlyPersonCredential(t *testing.T) {
	t.Parallel()
	rig, _ := newPendingPersonalDoneRig(t)
	token := apitest.MintPersonalToken(t, rig.Handler, "alice", "read the applicable issue", []string{model.ScopeRead, model.ScopePerson})
	before := rig.Revision(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + rig.Issue
		apitest.WantStatus(t, "the read-only credential sees the otherwise eligible issue",
			apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token.Token), http.StatusOK)
		apitest.RequireRefused(t, apitest.AgentRequest(t, rig.Handler, http.MethodPatch, path,
			map[string]string{"status": "done"}, token.Token), http.StatusForbidden, apicode.ReadOnlyToken.Name())
	}
	requirePersonalDoneOpen(t, rig)
	if rig.Revision(t) != before || rig.CloseRecords(t) != 0 {
		t.Fatal("refusing a reader changed the issue or recorded a close request")
	}
	requireOrdinaryPersonalDone(t, rig, patchPersonalDone(t, rig, testserver.TourPerson("alice")))
}

func TestPersonalDoneDuringADeployWaitsForOtherBlockers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		rule  apicode.Code
		block func(*testing.T, testserver.CloseRig) string
	}{
		{"an open child", apicode.CloseChildOpen, func(t *testing.T, rig testserver.CloseRig) string {
			return apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "An outstanding child.\n").Key
		}},
		{"an open pull request", apicode.ClosePullRequestOpen, func(t *testing.T, rig testserver.CloseRig) string {
			apitest.WriteHead(t, rig.Database, apitest.CloseRepo, 32, apitest.HeadCommit, "open", rig.Issue)
			rig.PassStands(t, "c-before", "yes")
			return apitest.CloseRepo + "#32"
		}},
		{"an unanswered ask", apicode.CloseAskOpen, func(t *testing.T, rig testserver.CloseRig) string {
			return apitest.CreateIssueAsk(t, rig.Handler, rig.Issue, "What should the next deploy contain?")
		}},
		{"an undelivered task", apicode.CloseDeliveryMissing, func(t *testing.T, rig testserver.CloseRig) string {
			apitest.WantStatus(t, "register a plan with work not delivered", rig.PutPlan(t, uuid.NewString(),
				map[string]any{"tasks": []any{apitest.CloseTask("work", nil)}}), http.StatusOK)
			return "work"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newPendingPersonalDoneRig(t)
			key := row.block(t, rig)
			close := rig.CloseState(t, testserver.TourPerson("alice"))
			if !slices.ContainsFunc(close.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
				return blocker.Rule == row.rule.Name() && slices.Contains(blocker.Keys, key)
			}) {
				t.Fatalf("the otherwise eligible issue has blockers %+v, want %s for %s", close.Blockers, row.rule.Name(), key)
			}
			apitest.RequireRefused(t, patchPersonalDone(t, rig, testserver.TourPerson("alice")),
				http.StatusConflict, row.rule.Name(), key)
			requirePersonalDoneOpen(t, rig)
		})
	}
}

func TestPersonalDoneDuringADeployDoesNotDeferAnUnrelatedRequiredCheck(t *testing.T) {
	t.Parallel()
	rig, _ := newPersonalDoneDeployRig(t)
	recordPersonalDonePrevious(t, rig, "pass", "pass")
	recordPersonalDoneCurrent(t, rig)
	rig.PassStands(t, "c-before", "no")
	apitest.RequireRefused(t, patchPersonalDone(t, rig, testserver.TourPerson("alice")),
		http.StatusConflict, apitest.CloseCheckNotPassing, "c-before")
	requirePersonalDoneOpen(t, rig)
}

func TestPersonalDoneDuringADeployNeedsReadableMergeCoverage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		why   string
		code  apicode.Code
		block func(*apitest.AfterMergeGitHub)
	}{
		{"the deployment lacks the merge", "deploy_not_merged", apicode.IssueChecksNotPassing, func(github *apitest.AfterMergeGitHub) {}},
		{"the deployment comparison is unreadable", "read_failed", apicode.IssueChecksUnreadable, func(github *apitest.AfterMergeGitHub) {
			github.Fail(apitest.StrayCommit)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, github := newPersonalDoneDeployRig(t)
			passPersonalDoneBeforeMerge(t, rig)
			recordPersonalDonePrevious(t, rig, "pass", "pass")
			row.block(github)
			recordPersonalDoneDeploy(t, rig, apitest.StrayCommit, apitest.DatabaseClock(t, rig.Database))
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.StrayCommit, "unknown", row.why)
			testserver.WantCloseError(t, patchPersonalDone(t, rig, testserver.TourPerson("alice")), row.code)
			requirePersonalDoneOpen(t, rig)
		})
	}
}

func TestPersonalDoneDuringADeployKeepsTheEarlierFailureAndItsRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		repaired bool
	}{
		{"unresolved failure", false},
		{"the fix is delivered", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, github := newPersonalDoneDeployRig(t)
			passPersonalDoneBeforeMerge(t, rig)
			work := apitest.CloseTask("work", nil)
			apitest.WantStatus(t, "register the work's plan", rig.PutPlan(t, uuid.NewString(),
				map[string]any{"tasks": []any{work}}), http.StatusOK)
			rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":31}`)
			github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC0, apitest.AfterMergeC1, apitest.AfterMergeC2)
			github.Hold(apitest.AfterMergeM, apitest.AfterMergeC0)
			recordPersonalDoneDeploy(t, rig, apitest.AfterMergeC0, apitest.DatabaseClock(t, rig.Database))
			failed := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC0)
			requirePersonalDoneStanding(t, rig, "c-real-live", apitest.AfterMergeC0, "no", "fail")
			fix := apitest.CloseTask("fix", map[string]any{"fixes_defect": failed, "merges": row.repaired})
			apitest.WantStatus(t, "register the fix for the recorded check failure", rig.PutPlan(t, uuid.NewString(),
				map[string]any{"tasks": []any{work, fix}}), http.StatusOK)
			if row.repaired {
				rig.ProtectedMergeAt(t, 32, anotherCloseHead, apitest.MergeCommit)
				rig.SeedAttemptAt(t, "fix", uuid.NewString(), uuid.NewString(),
					`{"repository":"`+apitest.CloseRepo+`","number":32}`, anotherCloseHead)
				github.Carry("main", apitest.MergeCommit, apitest.AfterMergeC1, apitest.AfterMergeC2)
				github.Hold(apitest.MergeCommit, apitest.AfterMergeC1, apitest.AfterMergeC2)
				testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "c-before", "tester", "pass", anotherCloseHead)
			}
			recordPersonalDonePrevious(t, rig, "pass", "pass")
			recordPersonalDoneCurrent(t, rig)
			state := rig.CloseState(t, testserver.TourPerson("alice"))
			defectOpen := slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
				return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Contains(blocker.Keys, failed)
			})
			if defectOpen == row.repaired {
				t.Fatalf("the old failure is reported open=%t after repaired=%t; blockers=%+v", defectOpen, row.repaired, state.Blockers)
			}
			response := patchPersonalDone(t, rig, testserver.TourPerson("alice"))
			if row.repaired {
				requireOrdinaryPersonalDone(t, rig, response)
			} else {
				apitest.RequireRefused(t, response, http.StatusConflict, apicode.CloseDefectOpen.Name(), failed)
				responseV2 := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+rig.Issue,
					map[string]string{"status": "done"}, "alice")
				apitest.RequireRefused(t, responseV2, http.StatusConflict, apicode.CloseDefectOpen.Name(), failed)
				requirePersonalDoneOpen(t, rig)
			}
			read := apitest.ResultRead(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "c-real-live", failed)
			if read.Verdict != "fail" || read.CommitSHA != apitest.AfterMergeC0 || read.Retracted != nil {
				t.Fatalf("the earlier failing result did not survive the attempted close: %+v", read)
			}
			var linked bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select exists(
				select from workflow_task_slots where issue_key = $1 and task_id = 'fix' and fixes_defect = $2
			)`, rig.Issue, failed).Scan(&linked); err != nil || !linked {
				t.Fatalf("the plan no longer links the fix to prior result %s: linked=%t, err=%v", failed, linked, err)
			}
		})
	}
}

func TestPersonalDoneDuringADeployRechecksBeforeCommitting(t *testing.T) {
	t.Parallel()
	testPersonalDoneDeployWriteOrders(t, newPendingPersonalDoneRig)
}

func TestPersonalDoneChildChecksBothOrdersOfCompetingWrites(t *testing.T) {
	t.Parallel()
	testPersonalDoneDeployWriteOrders(t, func(t *testing.T) (testserver.CloseRig, *apitest.AfterMergeGitHub) {
		t.Helper()
		child, github, land := childDeliveredByParent(t, "PDRC", parentProductionChecks)
		land()
		recordPersonalDonePrevious(t, child, "pass", "pass")
		recordPersonalDoneCurrent(t, child)
		return child, github
	}, apitest.CloseTask("work", map[string]any{"merges": false}))
}

func testPersonalDoneDeployWriteOrders(t *testing.T, pending func(*testing.T) (testserver.CloseRig, *apitest.AfterMergeGitHub), earlierTasks ...any) {
	t.Helper()
	for _, row := range []struct {
		name    string
		request func(*testing.T, testserver.CloseRig) *http.Request
		commit  string
		answer  string
		reason  string
	}{
		{"a newer deploy loses merge coverage", func(t *testing.T, _ testserver.CloseRig) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/deploys",
				apitest.DeployBody("dispatch", apitest.StrayCommit), "alice")
		}, apitest.StrayCommit, "unknown", "deploy_not_merged"},
		{"a failure is recorded on the current deploy", func(t *testing.T, rig testserver.CloseRig) *http.Request {
			body := apitest.ResultBody("c-real-live", "fail", apitest.AfterMergeC2, map[string]any{"failed": 1})
			body["actor"] = map[string]any{"kind": "session", "id": "ses-tester"}
			return apitest.NewAgentRequest(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/results", body, "agent-token")
		}, apitest.AfterMergeC2, "no", "fail"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := pending(t)
			read, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(release)
			var held atomic.Bool
			rig.Served.Hooks.AfterCloseSettlement = func(_ context.Context, key string) {
				if key == rig.Issue && held.CompareAndSwap(false, true) {
					close(read)
					<-resume
				}
			}
			response := apitest.StartResultRequest(rig.Handler, personalDoneRequest(t, rig, testserver.TourPerson("alice")))
			select {
			case <-read:
			case early := <-response:
				t.Fatalf("personal Done answered before settling its sampled checks: %d %s", early.Code, early.Body)
			case <-testwait.Context(t).Done():
				t.Fatal("personal Done did not settle after sampling its checks")
			}
			written := rig.Serve(row.request(t, rig))
			apitest.WantStatus(t, row.name, written, http.StatusCreated)
			requirePersonalDoneStanding(t, rig, "c-real-live", row.commit, row.answer, row.reason)
			release()
			apitest.RequireRefused(t, testwait.Receive(t, "the Done attempt after competing write", response),
				http.StatusConflict, apitest.CloseCheckNotPassing, fmt.Sprintf("c-real-live (%s, %s)", row.answer, row.reason))
			requirePersonalDoneOpen(t, rig)
		})
		t.Run("Done commits before "+row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := pending(t)
			atCommit, resume := make(chan uint32, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			ctx := store.WithBeforeCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
				var pid uint32
				var closed bool
				err := tx.QueryRow(ctx, `select pg_backend_pid(), exists (
					select from issues where key = $1 and status = 'done')`, rig.Issue).Scan(&pid, &closed)
				if err != nil || !closed {
					return err
				}
				atCommit <- pid
				<-resume
				return nil
			})
			request := personalDoneRequest(t, rig, testserver.TourPerson("alice")).WithContext(ctx)
			closed := apitest.StartResultRequest(rig.Handler, request)
			var pid uint32
			select {
			case pid = <-atCommit:
			case early := <-closed:
				t.Fatalf("personal Done answered before its transaction held the issue: %d %s", early.Code, early.Body)
			case <-testwait.Context(t).Done():
				t.Fatal("personal Done did not reach its commit")
			}
			written := apitest.StartResultRequest(rig.Handler, row.request(t, rig))
			testwait.Eventually(t, "the competing write waits for Done", func() bool {
				select {
				case early := <-written:
					t.Fatalf("the competing write answered before Done committed: %d %s", early.Code, early.Body)
				default:
				}
				if storetest.WritersInMemory(t, rig.Database.Pool) > 0 {
					return true
				}
				var waiting bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (
					select from pg_locks where not granted and $1 = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			release()
			requireOrdinaryPersonalDone(t, rig, testwait.Receive(t, "the committed Done", closed))
			result := apitest.WantStatus(t, row.name, testwait.Receive(t, "the competing write after Done", written), http.StatusCreated)
			requirePersonalDoneStanding(t, rig, "c-real-live", row.commit, row.answer, row.reason)
			if rig.Status(t) != "done" || rig.Events(t, "issue.closed") != 1 || rig.CloseRecords(t) != 0 {
				t.Fatal("the competing write changed the recorded ordinary Done")
			}
			if row.answer == "no" {
				failure := apitest.DecodeBody[apitest.RecordedResult](t, result).Result
				apitest.WantStatus(t, "the person explicitly starts the next change",
					apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
						map[string]any{"status": "in_progress"}, "alice"), http.StatusOK)
				tasks := slices.Concat(earlierTasks, []any{apitest.CloseTask("repair", map[string]any{"fixes_defect": failure.ID})})
				plan := rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": tasks})
				kept := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "bind the retained production defect", plan, http.StatusOK))
				if len(kept.Tasks) != len(tasks) || kept.Tasks[len(tasks)-1].FixesDefect != failure.ID || failure.ID == "" {
					t.Fatalf("the plan did not keep the production defect %q: %+v", failure.ID, kept.Tasks)
				}
			}
		})
	}
}
