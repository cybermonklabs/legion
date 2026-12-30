//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type reportsRun struct {
	issue, run string
	body       report.Submission
}

func (r reportsRun) path(rest string) string {
	return "/api/v2/issues/" + r.issue + "/runs/" + r.run + rest
}

func (rig *fenceRig) reportsLaunched(t *testing.T, task bool) reportsRun {
	t.Helper()
	epoch := rig.fence(t, fenceTestProject).Epoch
	launched := reportsRun{
		issue: apitest.CreatedIssue(t, "file an issue whose worker reports", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": "The work a worker reports", "force": true,
		})).Key,
		run: uuid.NewString(),
		body: report.Submission{Launch: 1, BindingID: uuid.NewString(), Session: "ses-the-reporting-worker", Facts: report.Facts{
			Summary: "Ready for review", Commit: apitest.TaskWorkflowHead, Body: `{"summary":"Ready for review"}`,
		}},
	}
	prefix := "/api/v2/issues/" + launched.issue
	write := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.daemonWrite(t, method, path, epoch, body)
		if epoch == 0 {
			request.Header.Del(contracts.LegionEpochHeader)
		}
		return apitest.WantStatus(t, method+" "+path, rig.Serve(request), http.StatusOK)
	}
	binding := report.Binding{Session: launched.body.Session, BindingID: launched.body.BindingID}
	if task {
		revision := func() int64 {
			t.Helper()
			return apitest.DecodeBody[apitest.TaskWorkflowSnapshot](t, apitest.WantStatus(t, "read the workflow",
				rig.AsPerson(t, http.MethodGet, prefix+"/workflow", nil), http.StatusOK)).Tasks[0].ReadinessRevision
		}
		write(http.MethodPut, prefix+"/plans/"+uuid.NewString(), map[string]any{
			"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		})
		binding.TeamRun = uuid.NewString()
		launched.run = apitest.DecodeBody[apitest.TaskTakeResult](t, write(http.MethodPost, prefix+"/tasks/work/take",
			apitest.TakeTaskBody(binding.TeamRun, uuid.NewString(), revision()))).Attempt
		binding.ReadinessRevision = revision()
	} else {
		write(http.MethodPut, prefix+"/steps/"+launched.run, apitest.ImplementerStart(apitest.DaemonSessionOf(fenceTestProject)))
		binding.Start = 1
	}
	write(http.MethodPut, launched.path("/launches/1"+apitest.DurableReportBind), binding)
	return launched
}

func (rig *fenceRig) reportsForwarded(t *testing.T, launched reportsRun, epoch int64, key string) *http.Request {
	t.Helper()
	request := rig.daemonWrite(t, http.MethodPut, launched.path("/reports"), epoch, launched.body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func fenceReportRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	rig, memory := newFenceRowsRig(t, testserver.TestServerOptions{})
	var launched reportsRun
	var receipt string
	launch := func(task bool) func(t *testing.T) {
		return func(t *testing.T) { launched = rig.reportsLaunched(t, task) }
	}
	accept := func(t *testing.T) {
		launched = rig.reportsLaunched(t, false)
		receipt = apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the report accepted at fence 2",
			rig.Serve(rig.reportsForwarded(t, launched, 2, uuid.NewString())), http.StatusOK)).ID
	}
	cancel := func(t *testing.T) {
		t.Helper()
		apitest.WantStatus(t, "cancel the accepted report's launch at fence 2",
			rig.Serve(rig.daemonWrite(t, http.MethodDelete, launched.path("/launches/1?cancel=true"), 2, nil)), http.StatusOK)
	}
	const reportKey, taskReportKey = "a-deposed-daemons-forwarded-report", "a-deposed-daemons-forwarded-task-report"
	accepted := func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		receipt := apitest.DecodeBody[report.Receipt](t, response)
		if receipt.Status != report.Accepted || !receipt.ForLaunch(launched.issue, launched.run, 1, launched.body.Session) ||
			!receipt.Facts.SameAs(launched.body.Facts) {
			t.Errorf("the admitted report is not the submitted receipt: %s", response.Body.String())
		}
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, launched.issue); rows != 1 {
			t.Errorf("the admitted report stored %d receipts, want one", rows)
		}
	}
	state := func(want string) func(*testing.T, *httptest.ResponseRecorder) {
		return func(t *testing.T, response *httptest.ResponseRecorder) {
			t.Helper()
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where id = $1 and state = $2`, receipt, want); rows != 1 {
				t.Errorf("the admitted transition left %d receipts %s, want one: %s", rows, want, response.Body.String())
			}
		}
	}
	return rig, memory, []fenceRouteWrite{
		{route: "PUT /api/v2/issues/{key}/runs/{run}/reports", key: reportKey, before: launch(false), admitted: accepted,
			request: func(t *testing.T) *http.Request { return rig.reportsForwarded(t, launched, 2, reportKey) }},
		{route: "PUT /api/v2/issues/{key}/runs/{run}/reports", also: "of a task's attempt", key: taskReportKey, before: launch(true), admitted: accepted,
			request: func(t *testing.T) *http.Request { return rig.reportsForwarded(t, launched, 2, taskReportKey) }},
		{route: "PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}", before: accept, admitted: state(report.Applied),
			request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodPut, launched.path("/report-applications/"+receipt), 2, struct{}{})
			}},
		{route: "PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}", before: accept, admitted: state(report.Returned),
			request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodPut, launched.path("/report-returns/"+receipt), 2, map[string]any{"reason": "The commit is not on the branch."})
			}},
		{route: "DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}", also: "an accepted report retained by ordinary retirement", reads: true,
			before: accept, admitted: state(report.Accepted), request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodDelete, launched.path("/launches/1"), 2, nil)
			}},
		{route: "DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}", also: "an accepted report retained by downgrade", reads: true,
			before: accept, admitted: state(report.Accepted), request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodDelete, launched.path("/launches/1?downgrade=true"), 2, nil)
			}},
		{route: "DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}", also: "a cancel that retains an accepted report",
			before: accept, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				state(report.Accepted)(t, response)
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1 and retired`, launched.issue, launched.run); rows != 1 {
					t.Errorf("the admitted cancel retired %d launches, want one: %s", rows, response.Body.String())
				}
			}, request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodDelete, launched.path("/launches/1?cancel=true"), 2, nil)
			}},
		{route: "DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}", also: "a downgrade that returns a stranded report",
			before: func(t *testing.T) { accept(t); cancel(t) }, admitted: state(report.Returned), request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodDelete, launched.path("/launches/1?downgrade=true"), 2, nil)
			}},
		{route: "DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}", also: "a downgrade that returns an obsolete report", before: accept, admitted: state(report.Returned),
			request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodDelete, launched.path("/launches/1?downgrade=true&obsolete_receipt="+receipt), 2, nil)
			}},
	}
}

// TestAReportRefusedOnAClosedIssueKeepsNoRefusalAcrossARaise: a refusal that a keyed report's own
// transaction decides is kept in workflow_run_report_refusals, and a repeat is answered from there
// before it claims the key. A report of FENCEA's daemon at FENCEA/2 on a closed issue, which its
// transaction would refuse, answers 409 STALE_EPOCH once the fence is raised and keeps no refusal, so
// the new leader's repeat under the same key, the issue open again, is accepted.
func TestAReportRefusedOnAClosedIssueKeepsNoRefusalAcrossARaise(t *testing.T) {
	t.Parallel()
	const key = "the-outbox-rows-report"
	rig, _ := newFenceRowsRig(t, testserver.TestServerOptions{})
	launched := rig.reportsLaunched(t, false)
	move := func(status string) {
		t.Helper()
		apitest.WantStatus(t, "a person moves the issue to "+status, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+launched.issue,
			map[string]any{"status": status}), http.StatusOK)
	}
	move("done")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	reached, release := rig.check.arm(t)
	written := rig.sent(rig.reportsForwarded(t, launched, 2, key))
	testwait.Receive(t, "the old leader's report to pass the first check", reached)
	requireFenceAnswer(t, "the new leader's raise", rig.Serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	release()
	requireFenceRefusal(t, "the old leader's report", testwait.Receive(t, "the old leader's report", written),
		http.StatusConflict, contracts.StaleEpochCode, "")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.AssertUnchanged(t, "the old leader's report", before, apitest.DatabaseFingerprint(t, rig.Database))
	move("in_progress")

	repeat := apitest.WantStatus(t, "the new leader's repeat", rig.Serve(rig.reportsForwarded(t, launched, 3, key)), http.StatusOK)
	if receipt := apitest.DecodeBody[report.Receipt](t, repeat); apitest.Replayed(repeat) || receipt.Status != report.Accepted {
		t.Errorf("the new leader's repeat answered %s (replayed %v), want it run and the report accepted", repeat.Body.String(), apitest.Replayed(repeat))
	}
}

// TestARateLimitedReportLeavesItsKeyForTheRetry: a GitHub rate-limit record is not the worker's
// report. Its transaction leaves the report's key uncommitted, so after the limit ends the same
// submission runs under the same key, stores one receipt and replays that acceptance on a third
// call. Raising the fence after the unavailable answer leaves that key for the new leader too.
func TestARateLimitedReportLeavesItsKeyForTheRetry(t *testing.T) {
	t.Parallel()
	for _, raised := range []bool{false, true} {
		name := "without a fence"
		if raised {
			name = "a new leader after the unavailable answer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const key = "the-rate-limited-report"
			github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
			testserver.TaskWorkflowRig{RouteTour: &testserver.RouteTour{Github: github}}.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull)
			rig := newFenceRigOn(t, testserver.TestServerOptions{Settle: time.Hour,
				App:           &auth.AppConfig{ClientID: "Iv1.fence", PEM: apitest.FixtureAppPEM(t)},
				GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.Serve}),
			})
			if raised {
				requireFenceAnswer(t, "the old leader's raise", rig.Serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
			}
			launched := rig.reportsLaunched(t, true)
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			launched.body.PullRequest = &report.ResultPullRequest{
				Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID, PullID: pullID,
			}
			github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", apitest.SettlementRepo, apitest.SettlementPull),
				func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
					core.WriteJSON(w, http.StatusForbidden, map[string]string{"message": "API rate limit exceeded"})
				})
			send := func(epoch int64) *httptest.ResponseRecorder {
				t.Helper()
				request := rig.reportsForwarded(t, launched, epoch, key)
				if !raised {
					request.Header.Del(contracts.LegionEpochHeader)
				}
				return rig.Serve(request)
			}
			first := send(2)
			t.Logf("the rate-limited report answered %d %s", first.Code, first.Body.String())
			requireFenceRefusal(t, "the rate-limited report", first, http.StatusServiceUnavailable,
				apicode.RunReportPullIdentityUnavailable.Name(), "")
			committed := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key)
			reports := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, launched.issue)
			limits := apitest.CountRows(t, rig.Database, `select count(*) from github_rate_limits`)
			t.Logf("after the unavailable answer: committed keys %d, reports %d, limits %d", committed, reports, limits)
			if committed != 0 || reports != 0 || limits != 1 {
				t.Errorf("the unavailable report left %d committed keys, %d reports and %d limits; want 0, 0 and 1", committed, reports, limits)
			}
			if raised {
				requireFenceAnswer(t, "the new leader's raise", rig.Serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
			}
			ratelimittest.PassLimits(t, rig.Database)
			testserver.TaskWorkflowRig{RouteTour: &testserver.RouteTour{Github: github}}.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull)
			repeat := send(3)
			t.Logf("the same submission under the same key answered %d (replayed %v) %s", repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
			apitest.WantStatus(t, "the report once the limit passed", repeat, http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, repeat)
			if apitest.Replayed(repeat) || receipt.Status != report.Accepted || !receipt.ForLaunch(launched.issue, launched.run, 1, launched.body.Session) ||
				!receipt.Facts.SameAs(launched.body.Facts) {
				t.Errorf("the retry answered %s (replayed %v), want the submitted report accepted", repeat.Body.String(), apitest.Replayed(repeat))
			}
			third := send(3)
			t.Logf("the third call answered %d (replayed %v) %s", third.Code, apitest.Replayed(third), third.Body.String())
			apitest.WantStatus(t, "the third call", third, http.StatusOK)
			if !apitest.Replayed(third) || third.Body.String() != repeat.Body.String() {
				t.Errorf("the third call answered %s (replayed %v), want the retry's answer %s replayed", third.Body.String(), apitest.Replayed(third), repeat.Body.String())
			}
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, launched.issue); stored != 1 {
				t.Errorf("the three calls stored %d reports, want one", stored)
			}
		})
	}
}
