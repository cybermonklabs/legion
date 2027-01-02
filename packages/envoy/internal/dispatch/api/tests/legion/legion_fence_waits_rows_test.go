//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fenceCloseAndWaitRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	rig, memory := newFenceRowsRig(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.fence", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.Serve}),
	})

	atFence2 := &testserver.RouteTour{Github: github, Database: rig.Database, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), fenceDaemonTokenOf(fenceTestProject)) {
			r.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/2")
		}
		rig.Handler.ServeHTTP(w, r)
	})}
	tasksOf := func(title string) testserver.TaskWorkflowRig {
		return testserver.TaskWorkflowRig{RouteTour: atFence2, Issue: apitest.TourIssue{Key: apitest.CreatedIssue(t, "file "+title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": title, "force": true,
		})).Key}, Daemon: testserver.TourCaller{Token: fenceDaemonTokenOf(fenceTestProject), Broker: rig.caller}}
	}
	write := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, method, "/api/v2/issues/"+path, 2, body) }
	}
	internal := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, method, core.InternalPrefix+"/issues/"+path, 2, body)
		}
	}

	waiting := tasksOf("the task whose worker waits")
	waiting.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	proof := report.TaskWaitProof{Task: "default/work", Launch: 1, Session: "ses-a-waiting-worker", TeamRun: uuid.NewString()}
	proof.Attempt = waiting.Take(t, "work", proof.TeamRun)
	proof.BindingID = waiting.Confirm(t, proof.Attempt, proof.TeamRun, testserver.TourBearer(proof.Session))
	wait := uuid.NewString()
	atOldAddress := waiting.Issue.Key + "/workflow/waits/" + wait
	declare := write(http.MethodPut, atOldAddress, map[string]any{"task_wait": report.TaskWaitDeclaration{
		TaskWaitProof: proof, WaitingOn: "the build", WakeAt: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond),
	}})

	prepared := tasksOf("the task whose pull request is prepared")
	servePreparedRepositoryRead(prepared)
	testserver.SetDefaultRepository(t, rig.Handler, fenceTestProject, apitest.PreparedFixtureRepo)
	plan := testserver.CreateIssueDocument(t, rig.Handler, prepared.Issue.Key, "plan.md", "A legacy plan.")
	apitest.WantStatus(t, "record the legacy plan", prepared.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), prepared.Daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"reviewer"}}},
	}), http.StatusOK)
	servePreparedPullGitHub(t, prepared, "legion/"+prepared.Issue.Key+".d", time.Now().UTC().Truncate(time.Second), preparedPullGitHubCase{})
	checkPull := write(http.MethodPost, prepared.Issue.Key+apitest.PreparedPullRoute, apitest.PreparedPullBody(prepared.Issue.Key))

	closing := testserver.CloseRig{RouteTour: atFence2, Issue: tasksOf("the issue whose merge is recorded").Issue.Key}
	closing.ProtectedMerge(t, 70)
	closeIt := func(t *testing.T) *http.Request {
		return rig.daemonWrite(t, http.MethodPost, "/api/v2/issues/"+closing.Issue+"/close", 2,
			map[string]any{"request_id": uuid.NewString(), "expected_revision": closing.Revision(t)})
	}

	return rig, memory, []fenceRouteWrite{
		{route: "POST /api/v2/issues/{key}/close", request: closeIt, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			if records := closing.CloseRecords(t); records != 1 {
				t.Errorf("the admitted close stored %d answers, want one", records)
			}
		}},
		{route: "POST /api/v2/issues/{key}/close", also: "a closed issue", request: closeIt, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			testserver.WantClosed(t, response, issuekit.CloseOutcomeAlreadyClosedForTest)
			if records := closing.CloseRecords(t); records != 2 {
				t.Errorf("the admitted already-closed request stored %d answers, want two", records)
			}
		}},
		{route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", also: "a task's wait", request: declare,
			admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is null`, waiting.Issue.Key); rows != 1 {
					t.Errorf("the admitted declaration left %d current waits, want one: %s", rows, response.Body.String())
				}
			}},
		{route: "POST /api/internal/issues/{key}/waits/{id}/end", also: "a task's wait", request: internal(http.MethodPost, waiting.Issue.Key+"/waits/"+wait+"/end",
			map[string]any{"task_wait": proof})},
		{route: "PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", also: "a task's wait", request: write(http.MethodPut, atOldAddress+"/acknowledgement",
			map[string]any{"task_wait": proof}), admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is not null`, waiting.Issue.Key); rows != 1 {
				t.Errorf("the admitted acknowledgement ended %d waits, want one: %s", rows, response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/workflow/prepared-pull-check", reads: true, request: checkPull, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if answer := apitest.DecodeBody[legion.PreparedPullCheckResultForTest](t, response); answer.Reason != "prepared" {
				t.Errorf("the admitted computation answered %q, want prepared", answer.Reason)
			}
		}},
	}
}

// TestARaiseBetweenAVerifiedClosesTransactionsKeepsOnlyItsSettlement: a verified close of an issue
// whose spec holds a live edit no version holds yet, sent by FENCEA's daemon at FENCEA/2, saves the
// edit in a transaction of its own (SettleIssueBeforeClose), which passes its step and commits. The
// close is held in its second transaction (AfterIssueLoad), which would record the refusal
// CLOSE_REVISION_STALE, since the saved version moved the issue's revision. FENCEA's fence is raised
// to 3; released, that transaction is refused at its step: the close answers 409 STALE_EPOCH, the
// saved version stays and no record names the request_id, so the same request at FENCEA/3 is judged
// anew and its refusal is recorded.
func TestARaiseBetweenAVerifiedClosesTransactionsKeepsOnlyItsSettlement(t *testing.T) {
	t.Parallel()
	rig := newFenceRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	issue := apitest.CreatedIssue(t, "file the issue a deposed daemon closes", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "An issue whose spec owes a settlement", "spec": "# Spec\n\nThe work.\n", "force": true,
	}))
	if err := apitest.InsertLiveBlocks(rig.Database, rig.Deps.Docs, issue.PrimaryArtifactID, "A line only the settlement saves.\n",
		model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
		t.Fatalf("edit the spec live: %v", err)
	}
	versions := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where artifact_id = $1`, issue.PrimaryArtifactID)
	}
	closing := testserver.CloseRig{RouteTour: &testserver.RouteTour{Database: rig.Database}, Issue: issue.Key}
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": closing.Revision(t)}
	path := "/api/v2/issues/" + issue.Key + "/close"
	saved := versions() + 1

	reached := make(chan struct{})
	released, release := apitest.HeldUntilReleased(t)
	var hold sync.Once
	rig.Served.Hooks.AfterIssueLoad = func(context.Context, string) {
		hold.Do(func() {
			close(reached)
			<-released
		})
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks := rig.checkCounts(t)
	answered := rig.sent(rig.daemonWrite(t, http.MethodPost, path, 2, body))
	testwait.Receive(t, "the close to reach its second transaction", reached)
	requireFenceAnswer(t, "the raise to 3 between the transactions", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	release()
	requireFenceRefusal(t, "the close once the fence stands at 3", testwait.Receive(t, "the close", answered), http.StatusConflict, contracts.StaleEpochCode, "")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.AssertUnchanged(t, "the close, after its settlement", before, apitest.DatabaseFingerprint(t, rig.Database))
	if got, records := versions(), closing.CloseRecords(t); got != saved || records != 0 {
		t.Errorf("the refused close left %d versions of the spec and %d close records, want %d and none", got, records, saved)
	}
	rig.requireChecksCounted(t, "the close", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 1})

	testserver.WantCloseRefused(t, rig.Serve(rig.daemonWrite(t, http.MethodPost, path, 3, body)), apicode.CloseRevisionStale)
	if records := closing.CloseRecords(t); records != 1 {
		t.Errorf("the same request at FENCEA/3 left %d close records, want its own one", records)
	}
}
