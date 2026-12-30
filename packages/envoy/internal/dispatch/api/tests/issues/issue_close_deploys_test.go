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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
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
		owner.Type, owner.Actor = "deploy.recorded", model.Actor{Kind: "system", ID: "rollback-floor"}
		owner.Payload = map[string]any{"repo": apitest.CloseRepo, "program": testserver.CloseDeployProgram}
		if _, err := broker.Append(ctx, tx, owner); err != nil {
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

func (rig closeDeployRig) currentDeploy(t *testing.T) displaymodel.Deploy {
	t.Helper()
	deploys, err := delivery.CurrentDeploys(t.Context(), rig.Database.Pool, apitest.CloseRepo)
	if err != nil || len(deploys) != 1 {
		t.Fatalf("the current deploys are %+v, %v: want one", deploys, err)
	}
	return deploys[0]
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
				apitest.SeedExec(t, rig.Database, "another sampled program", `insert into deploys
					(repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
					values ($1, 'worker', $2, clock_timestamp() - interval '1 minute', 'route', '', $3, null)`,
					apitest.CloseRepo, apitest.AfterMergeC1, testserver.CloseDeployActor)
			}
			_, handler, pid := rig.Serve(t, nil)
			holder := apitest.HoldKeyOwner(t, rig.Database, rig.Key)
			defer holder.Release()
			answered := rig.startClose(t, t.Context(), handler)
			if response, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
				t.Fatalf("the close answered %d %s before it waited for its owner", response.Code, response.Body)
			}
			if holds, err := storetest.HoldsTransactionID(t.Context(), rig.Database, pid); err != nil || holds {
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
	var pid uint32
	var asks atomic.Int32
	deploysLocked := false
	askedAgain := make(chan struct{})
	_, handler, backend := rig.Serve(t, func(sql string) {
		switch {
		case locksTheProgramSet(sql):
			deploysLocked = true
		case deploysLocked && sql == store.OwnerLockStatement:
			deploysLocked = false
			if holds, err := storetest.HoldsTransactionID(context.Background(), rig.Database, pid); err != nil || holds {
				t.Errorf("as the exact close asks for its owner, its backend holds a transaction id: %t, %v; want none", holds, err)
			}
			if asks.Add(1) == 2 {
				close(askedAgain)
			}
		}
	})
	pid = backend
	holder := apitest.HoldKeyOwner(t, rig.Database, rig.Key)
	defer holder.Release()
	answered := rig.startClose(t, t.Context(), handler)
	testwait.Receive(t, "the exact close to ask for its held owner again", askedAgain)
	holder.Release()
	testserver.WantClosed(t, testwait.Receive(t, "the exact close once its owner is free", answered), core.CloseOutcomeClosedForTest)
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
		serve := func(t *testing.T) (rig closeDeployRig, handler http.Handler, closePID uint32, tries *atomic.Int32) {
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
			if got := tries.Load(); got != core.CloseCheckAttempts {
				t.Errorf("the close took %d tries, want %d", got, core.CloseCheckAttempts)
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

func (rig closeDeployRig) answerBehind(t *testing.T, deploy deployAhead, pid uint32, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response, early := storetest.WaitForQueuedBehind(t, deploy.project.Tx, pid, answered); early {
		t.Fatalf("the close answered %d %s before the deploy ahead of it was recorded", response.Code, response.Body)
	}
	if holds, err := storetest.HoldsTransactionID(t.Context(), rig.Database, pid); err != nil || holds {
		t.Errorf("while the close waits behind the deploy, its backend holds a transaction id: %t, %v; want none", holds, err)
	}
	deploy.project.Release()
	if err := testwait.Receive(t, "the recorder once its project is free", deploy.recorded); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "the close once the deploy ahead of it is recorded", answered)
}

func TestAPatchDoesNotCloseOnTheDeployBeforeOneThatIsBeingRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, program string }{
		{"its check names its program", testserver.CloseDeployProgram},
		{"its check names no program", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, tc.program, true, false)
			_, handler, pid := rig.Serve(t, nil)
			deploy := rig.holdDeployAhead(t)
			answered := apitest.StartJSONRequest(t, t.Context(), handler, http.MethodPatch, "/api/v1/issues/"+rig.Key, map[string]any{"status": "done"})
			response := rig.answerBehind(t, deploy, pid, answered)
			apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
			apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "live")

			rig.Record(t, rig.Key, "live", "tester", "pass", apitest.AfterMergeC2)
			apitest.RequireTaken(t, "close once the check passes at the new deploy", closeCheckPatch(t, handler, rig.Key, "done"), http.StatusOK)
			apitest.CloseCheckStatus(t, rig.Database, rig.Key, "done", true)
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
	apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "live")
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
	rig := newCloseDeployRig(t, "", false, false)
	read, err := rig.Served.ReadCloseChecks(t.Context(), rig.Key, nil, false)
	if err != nil || read == nil || read.Refusal == nil {
		t.Fatalf("the close read %+v, %v, want a check refusal", read, err)
	}
	_, handler, pid := rig.Serve(t, nil)
	recorder, recorderPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
	holder := apitest.HoldKeyOwner(t, rig.Database, rig.Key)
	defer holder.Release()
	answered := apitest.StartJSONRequest(t, t.Context(), handler, http.MethodPatch, "/api/v1/issues/"+rig.Key, map[string]any{"status": "done"})
	if response, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
		t.Fatalf("the close answered %d %s before it waited for its owner", response.Code, response.Body)
	}
	recorded := testserver.RecordNewerDeploy(t, recorder)
	if err, early := storetest.WaitForQueuedBehindBackend(t, rig.Database, pid, recorderPID, recorded); !early {
		t.Fatal("a deploy waits behind a close whose checks already refuse it")
	} else if err != nil {
		t.Fatal(err)
	}
	holder.Release()
	apitest.CloseCheckRefusal(t, testwait.Receive(t, "the refused close once its owner is free", answered), http.StatusConflict, apitest.CloseCheckNotPassing, "live")
	apitest.CloseCheckStatus(t, rig.Database, rig.Key, "triage", false)
}
