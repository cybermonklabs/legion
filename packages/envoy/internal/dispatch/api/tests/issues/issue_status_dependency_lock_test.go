//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdDeploymentDependencyLock begins a transaction of the test's own that holds the deployment's
// issue dependency lock, the last dependency lock every dependency write takes
// (lockIssueDependencyWrite), until the caller commits it or the test ends.
func holdDeploymentDependencyLock(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	gate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if err := core.LockDeploymentIssueDependenciesForTest(t.Context(), gate); err != nil {
		t.Fatal(err)
	}
	return gate
}

// serveBesideTheDependencyLock serves request on a connection of its own while gate holds the
// deployment's dependency lock, and answers whether the request queued behind gate (pg_locks). A
// request that queued is answered after this commits gate.
func serveBesideTheDependencyLock(t *testing.T, deps core.Deps, gate pgx.Tx, request *http.Request) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	handler, pid := testserver.OneConnectionHandler(t, deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, gate, pid, answered); early {
		return response, false
	}
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return apitest.AwaitResponse(t, answered), true
}

// TestAStatusWriteTakesTheDependencyLockOnlyWhenItCanOpenOrCloseAnIssue: a close, a reopen, a
// planned stop (a park into the backlog or the icebox from a status that is not parked) and an
// acceptance write take the dependency locks; a move between two open statuses, or between two
// parked ones, takes none. Such a move changes no blocker (issue_unmet_blockers meets a blocker by
// its done status), no stop's open descendants (stopFanoutOpenSQL) and stops nothing (stopCauseOf).
// Each write runs on a connection of its own beside a transaction that holds the deployment's
// dependency lock.
func TestAStatusWriteTakesTheDependencyLockOnlyWhenItCanOpenOrCloseAnIssue(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	rows := []struct {
		name, from, want string
		body             map[string]any
		waits            bool
	}{
		{"an ordinary retro write", "in_progress", "retro", map[string]any{"status": "retro"}, false},
		{"a move from triage to todo", "triage", "todo", map[string]any{"status": "todo"}, false},
		{"a move from todo to in_progress", "todo", "in_progress", map[string]any{"status": "in_progress"}, false},
		{"a close", "in_progress", "done", map[string]any{"status": "done"}, true},
		{"a reopen", "done", "in_progress", map[string]any{"status": "in_progress"}, true},
		{"an acceptance write", "in_progress", "retro", map[string]any{"status": "retro", "refuse_open_foreign_children": true}, true},
		{"a park into the backlog", "in_progress", "backlog", map[string]any{"status": "backlog"}, true},
		{"a park from todo into the icebox", "todo", "icebox", map[string]any{"status": "icebox"}, true},
		{"a move from backlog to icebox", "backlog", "icebox", map[string]any{"status": "icebox"}, false},
	}
	keys := apitest.CreateListedIssues(t, handler, "CORE", len(rows))
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			key := keys[index]
			apitest.SetIssueStatus(t, handler, key, row.from)
			gate := holdDeploymentDependencyLock(t, database)
			response, queued := serveBesideTheDependencyLock(t, deps, gate,
				apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key, row.body, "alice"))
			if queued != row.waits {
				t.Fatalf("%v on %s in %s queued behind the held dependency lock: %t, want %t (answer %d %s)",
					row.body, key, row.from, queued, row.waits, response.Code, response.Body.String())
			}
			if got := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "the write", response, http.StatusOK)).Status; got != row.want {
				t.Fatalf("%v left %s in %s, want %s", row.body, key, got, row.want)
			}
		})
	}
}

// TestAReopenOfAnIssueClosedAfterItsPlanIsRefusedAndItsRetryReopens: a status write plans its
// dependency locks from its issue as it reads it before any lock. A move to in_progress that reads
// its issue open plans none; if the issue closes before the write locks it, the write would reopen
// it holding no dependency lock, beside a checked admission that read it as a met blocker. It is
// refused with 409 PARENT_CONTENDED and changes nothing; its retry reads the issue closed, takes
// the locks and reopens it.
func TestAReopenOfAnIssueClosedAfterItsPlanIsRefusedAndItsRetryReopens(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	key := apitest.CreateListedIssues(t, handler, "CORE", 1)[0]
	apitest.SetIssueStatus(t, handler, key, "todo")
	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(key)); err != nil {
		t.Fatalf("hold the owner of %s: %v", key, err)
	}
	writer, pid := testserver.OneConnectionHandler(t, deps)
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		writer.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the write answered %d %s before it waited on the owner of %s", response.Code, response.Body.String(), key)
	}
	if _, err := holder.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, key); err != nil {
		t.Fatalf("close %s while the write waits: %v", key, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refused := apitest.AwaitResponse(t, answered)
	if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() ||
		!strings.Contains(refused.Body.String(), "so its reopen was not locked") {
		t.Fatalf("the unplanned reopen of %s: HTTP %d %s, want 409 PARENT_CONTENDED naming the unlocked reopen", key, refused.Code, refused.Body)
	}
	if got := apitest.ReadTestIssue(t, handler, key).Status; got != "done" {
		t.Fatalf("the refused reopen left %s in %s, want done", key, got)
	}
	apitest.SetIssueStatus(t, handler, key, "in_progress")
}

func readIssueSequence(t *testing.T, database *store.Store, key string) int64 {
	t.Helper()
	var sequence int64
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	return sequence
}

// checkedAdmissionRequest is the daemon's checked admission of key into in_progress at sequence.
func checkedAdmissionRequest(t *testing.T, rig testserver.TaskWorkflowRig, key string, sequence int64) *http.Request {
	t.Helper()
	return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + key}}),
		testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true, "status": "in_progress"}}, "")
}

// TestACheckedAdmissionTakesTheDependencyLock: the daemon's checked admission reads the issue's
// blockers (checkIssueAdmission) under the dependency locks, so it queues behind a transaction that
// holds the deployment's dependency lock and is admitted once that commits.
func TestACheckedAdmissionTakesTheDependencyLock(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	key := rig.Issue.Key
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}})
	sequence := readIssueSequence(t, rig.Database, key)
	gate := holdDeploymentDependencyLock(t, rig.Database)
	response, queued := serveBesideTheDependencyLock(t, (*api.ServerDepsForTest(rig.Served)), gate, checkedAdmissionRequest(t, rig, key, sequence))
	if !queued {
		t.Fatalf("the checked admission of %s answered %d %s without waiting on the held dependency lock", key, response.Code, response.Body.String())
	}
	apitest.RequireAdmitted(t, "the checked admission after the lock's release", response, sequence)
}

// TestABlockerReopenedDuringACheckedAdmissionWaitsForTheAdmission is the race the dependency lock of
// a reopen guards. The checked admission of X reads its blocker B as done (checkIssueAdmission);
// before the admission commits, B's reopen is sent. Nothing else orders the two under READ
// COMMITTED: each locks its own issue's owner and row. A reopen that took no dependency lock would
// commit first, and the admission would then commit X in_progress on a blocker no longer met.
// Taking the dependency locks the admission holds, the reopen queues behind the admission's backend
// (pg_locks) and lands after it.
func TestABlockerReopenedDuringACheckedAdmissionWaitsForTheAdmission(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	key := rig.Issue.Key
	blocker := testserver.NewRule7Issue(t, rig, "A blocker reopened during the admission")
	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "done"})
	// A person's done records an ordinary close, which meets no waiter (issue_unmet_blockers, R22,
	// R40); the blocker is met by the verified close a close request records.
	recordCloseDisposition(t, rig.Database, blocker, model.IssueCloseVerified)
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{blocker}})
	sequence := readIssueSequence(t, rig.Database, key)
	admitter, admitterPID := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	reopener, reopenerPID := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	reopen := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "in_progress"}, "alice")
	reopened := make(chan *httptest.ResponseRecorder, 1)
	var read, sent, early bool
	var earlyAnswer *httptest.ResponseRecorder
	// The hook runs on the admission's connection: it sends the reopen at the first statement after
	// the admission's read of its blockers, and holds the admission until the reopen queues or answers.
	hook := func(query pgx.TraceQueryStartData) {
		switch {
		case sent:
		case !read:
			read = strings.Contains(query.SQL, "select "+store.RequestUnmetBlockersOf("$1")) && len(query.Args) == 1 && query.Args[0] == key
		default:
			sent = true
			go func() {
				response := httptest.NewRecorder()
				reopener.ServeHTTP(response, reopen)
				reopened <- response
			}()
			earlyAnswer, early = storetest.WaitForQueuedBehindBackend(t, rig.Database, admitterPID, reopenerPID, reopened)
		}
	}
	request := checkedAdmissionRequest(t, rig, key, sequence)
	admitted := httptest.NewRecorder()
	admitter.ServeHTTP(admitted, request.WithContext(context.WithValue(request.Context(), apitest.StatementCounterHookKey{}, hook)))
	if !sent {
		t.Fatalf("the admission of %s answered %d %s and ran no statement after a read of its blockers (read %t)",
			key, admitted.Code, admitted.Body.String(), read)
	}
	if early {
		t.Fatalf("the reopen of %s answered %d %s while the admission of %s held its read of it as done; the admission then answered %d %s",
			blocker, earlyAnswer.Code, earlyAnswer.Body.String(), key, admitted.Code, admitted.Body.String())
	}
	apitest.RequireAdmitted(t, "the admission that read its blocker as done", admitted, sequence)
	apitest.WantStatus(t, "the reopen after the admission", apitest.AwaitResponse(t, reopened), http.StatusOK)
	if got := apitest.ReadTestIssue(t, rig.Handler, blocker).Status; got != "in_progress" {
		t.Fatalf("the reopen left %s in %s, want in_progress", blocker, got)
	}
}

func TestAnOpenPullRequestOfAMetBlockerStoredDuringACheckedAdmissionWaitsForTheAdmission(t *testing.T) {
	for _, tc := range []struct {
		name    string
		control bool
	}{
		{name: "unlocked head write control", control: true},
		{name: "delivery head write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, worker := newDeliveryRig(t)
			blocker := rig.Issue.Key
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			reportTaskPull(t, rig, "work", uuid.NewString(), worker, 40)
			storeDeliveryHead(t, rig, blocker, 40, "main", "merged")
			apitest.SeedExec(t, rig.Database, "leave the delivered blocker open", `update issues set status = 'in_progress' where key = $1`, blocker)
			requireDeliveryCounts(t, rig.Database, "with the planned merge protected", blocker, 1, 1, 0)
			waiter := newDeliveryWaiter(t, rig, blocker)
			testserver.RequireListedEligibility(t, rig.Handler, "before another pull request opens", waiter, true, []string{})
			sequence := readIssueSequence(t, rig.Database, waiter)
			admitter, admitterPID := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
			writer, writerPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
			head := apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: apitest.ProtectedDeliveryRepo, Number: 41, HeadSHA: apitest.DeliveryHeadSHA(41), HeadRef: "legion/more",
				BaseRef: "main", State: "open", IssueKey: &blocker, AttributionSource: "title", AttributionComplete: true,
			})
			stored := make(chan error, 1)
			var read, sent, early bool
			var writeErr error
			hook := func(query pgx.TraceQueryStartData) {
				switch {
				case sent:
				case !read:
					read = strings.Contains(query.SQL, "select "+store.RequestUnmetBlockersOf("$1")) && len(query.Args) == 1 && query.Args[0] == waiter
				default:
					sent = true
					go func() {
						if tc.control {
							_, err := writer.Pool.Exec(t.Context(), `
								insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
									issue_key, attribution_source, attribution_complete, pull_repository_id, pull_request_id)
								values ($1, $2, $3, $4, $5, $6, $7, $8, true, $9, $10)`,
								head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
								head.IssueKey, head.AttributionSource, head.PullRepositoryID, head.PullRequestID)
							stored <- err
							return
						}
						stored <- delivery.UpsertPullRequestHead(t.Context(), writer.Pool, nil, head)
					}()
					writeErr, early = storetest.WaitForQueuedBehindBackend(t, rig.Database, admitterPID, writerPID, stored)
					if !early {
						var waitsForDependency bool
						if err := rig.Database.Pool.QueryRow(t.Context(), `
							select exists (
								select from pg_locks where pid = $1 and not granted and locktype = 'advisory'
								  and mode = 'ShareLock' and objsubid = 2 and objid = 0
								  and classid = hashtext('dispatch-delivery-evidence-deployment')::oid
								  and $2 = any(pg_blocking_pids(pid))
							)`, writerPID, admitterPID).Scan(&waitsForDependency); err != nil || !waitsForDependency {
							t.Fatalf("writer backend %d waits for admission backend %d on the shared dependency lock: %t (%v)",
								writerPID, admitterPID, waitsForDependency, err)
						}
					}
				}
			}
			request := checkedAdmissionRequest(t, rig, waiter, sequence)
			admitted := httptest.NewRecorder()
			admitter.ServeHTTP(admitted, request.WithContext(context.WithValue(request.Context(), apitest.StatementCounterHookKey{}, hook)))
			if !sent {
				t.Fatalf("admission answered %d %s before the write was sent; read blockers: %t",
					admitted.Code, admitted.Body.String(), read)
			}
			if early != tc.control {
				t.Fatalf("write committed before admission: %t (error %v), want %t", early, writeErr, tc.control)
			}
			apitest.RequireAdmitted(t, "the admission that read the open blocker as delivered", admitted, sequence)
			if !early {
				writeErr = testwait.Receive(t, "the head write after admission committed", stored)
			}
			if writeErr != nil {
				t.Fatalf("write the open pull request of %s: %v", blocker, writeErr)
			}
			requireDeliveryCounts(t, rig.Database, "after the open, unbound pull request was stored", blocker, 1, 1, 1)
			testserver.RequireListedEligibility(t, rig.Handler, "after the new pull request holds the wait", waiter, false, []string{blocker})
		})
	}
}
