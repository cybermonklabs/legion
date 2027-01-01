//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueCallers struct {
	tour                                          *testserver.RouteTour
	daemon, otherDaemon, worker, person, stranger testserver.TourCaller
	hidden                                        string
}

func newIssueCallers(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, daemon testserver.TourCaller) issueCallers {
	t.Helper()
	hidden := tour.Issue(t).Key
	makeSightProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
	return issueCallers{
		tour: tour, daemon: daemon, hidden: hidden,
		otherDaemon: testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As,
		worker:      testserver.PeopleSession(t, tour, issue, "session-without-the-right"),
		person:      testserver.TourPerson("alice"),
		stranger:    testserver.TourPerson("mallory"),
	}
}

func (callers issueCallers) send(t *testing.T, public, internal string, caller testserver.TourCaller, body any, key string) func(string) *http.Request {
	return func(path string) *http.Request {
		t.Helper()
		method := public
		if strings.HasPrefix(path, core.InternalPrefix+"/") {
			method = internal
		}
		return callers.tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}),
			testserver.TourRequest{As: caller, Body: body}, key)
	}
}

type issueTarget struct {
	issue, public, internal string
	requests                []addressedRequest
}

func (callers issueCallers) requireSame(t *testing.T, targets ...issueTarget) {
	t.Helper()
	for _, target := range targets {
		requireSameAnswers(t, callers.tour.Serve, "/api/v2/issues/"+target.issue+target.public, "/api/internal/issues/"+target.issue+target.internal, target.requests)
	}
}

func (callers issueCallers) requireRepeated(t *testing.T, what string, first *httptest.ResponseRecorder, repeat *http.Request) {
	t.Helper()
	answer := callers.tour.Serve(repeat)
	if answer.Code != first.Code || !apitest.Replayed(answer) || answer.Body.String() != first.Body.String() {
		t.Errorf("%s answered %d %s (replayed: %t), want the first answer again: %d %s",
			what, answer.Code, answer.Body.String(), apitest.Replayed(answer), first.Code, first.Body.String())
	}
}

func (callers issueCallers) requireWrittenOnce(t *testing.T, what, first, other string, at func(string) *http.Request) {
	t.Helper()
	wrote := apitest.WantStatus(t, what, callers.tour.Serve(at(first)), http.StatusOK)
	repeat := apitest.WantStatus(t, "the repeat of "+what+" at the other address", callers.tour.Serve(at(other)), http.StatusOK)
	again := apitest.WantStatus(t, "the repeat of "+what, callers.tour.Serve(at(first)), http.StatusOK)
	if stored, sent := withoutRecipients(t, repeat), withoutRecipients(t, wrote); stored != sent {
		t.Errorf("the repeat of %s answered %s at %s, want what the write answered at %s: %s", what, stored, other, first, sent)
	}
	if repeat.Body.String() != again.Body.String() {
		t.Errorf("the repeat of %s answered %s at %s, want its answer at %s: %s", what, repeat.Body.String(), other, first, again.Body.String())
	}
}

func withoutRecipients(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	fields := apitest.DecodeBody[map[string]any](t, response)
	delete(fields, "write_recipients")
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the answer without its recipients: %v", err)
	}
	return string(encoded)
}

func missingIssueBeside(issue string) string { return core.LegionProjectOfForTest(issue) + "-9999" }

func TestTheTakeAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "implementer"})
	callers := newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)
	team := uuid.NewString()
	take := func(caller testserver.TourCaller, task string) func(string) *http.Request {
		return callers.send(t, http.MethodPost, http.MethodPost, caller, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task)), "")
	}
	const one = "/tasks/one/take"
	callers.requireSame(t,
		issueTarget{rig.Issue.Key, one, one, []addressedRequest{
			{"another project's daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), take(callers.otherDaemon, "one")},
			{"a person", http.StatusForbidden, apicode.RunReportForbidden.Name(), take(callers.person, "one")},
			{"a session that is no daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), take(callers.worker, "one")},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), take(testserver.TourCaller{}, "one")},
		}},
		issueTarget{rig.Issue.Key, "/tasks/absent/take", "/tasks/absent/take", []addressedRequest{
			{"the issue's daemon, of a task that does not exist", http.StatusNotFound, apicode.RunReportMissing.Name(), take(callers.daemon, "two")},
		}},
		issueTarget{callers.hidden, one, one, []addressedRequest{
			{"a daemon, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), take(callers.daemon, "two")},
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), take(callers.stranger, "two")},
		}},
		issueTarget{missingIssueBeside(rig.Issue.Key), one, one, []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), take(callers.daemon, "two")},
		}},
	)
	const two = "/tasks/two/take"
	public, internal := "/api/v2/issues/"+rig.Issue.Key, "/api/internal/issues/"+rig.Issue.Key
	callers.requireWrittenOnce(t, "the take at the public address", public+one, internal+one, take(callers.daemon, "one"))
	callers.requireWrittenOnce(t, "the take at the internal address", internal+two, public+two, take(callers.daemon, "two"))
}

func TestTheLaunchIsConfirmedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "implementer"})
	callers := newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)
	team := uuid.NewString()
	first, second := rig.Take(t, "one", team), rig.Take(t, "two", team)
	confirm := func(caller testserver.TourCaller, attempt, session string) func(string) *http.Request {
		return callers.send(t, http.MethodPut, http.MethodPut, caller, map[string]any{
			"team_run": team, "session": session, "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, attempt),
		}, "")
	}
	at := func(attempt string) string { return "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind }
	absent := uuid.NewString()
	callers.requireSame(t,
		issueTarget{rig.Issue.Key, at(first), at(first), []addressedRequest{
			{"another project's daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), confirm(callers.otherDaemon, first, "session-one")},
			{"a person", http.StatusForbidden, apicode.RunReportForbidden.Name(), confirm(callers.person, first, "session-one")},
			{"a session that is no daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), confirm(callers.worker, first, "session-one")},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), confirm(testserver.TourCaller{}, first, "session-one")},
			{"the issue's daemon, and its repeat", http.StatusOK, "", confirm(callers.daemon, first, "session-one")},
		}},
		issueTarget{rig.Issue.Key, at(absent), at(absent), []addressedRequest{
			{"the daemon, of a run that does not exist", http.StatusNotFound, apicode.RunReportMissing.Name(), confirm(callers.daemon, second, "session-two")},
		}},
		issueTarget{callers.hidden, at(absent), at(absent), []addressedRequest{
			{"a daemon, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), confirm(callers.daemon, second, "session-two")},
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), confirm(callers.stranger, second, "session-two")},
		}},
		issueTarget{missingIssueBeside(rig.Issue.Key), at(absent), at(absent), []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), confirm(callers.daemon, second, "session-two")},
		}},
	)
	requireSameAnswers(t, rig.Serve, "/api/internal/issues/"+rig.Issue.Key+at(second), "/api/v2/issues/"+rig.Issue.Key+at(second), []addressedRequest{
		{"the launch at the internal address first", http.StatusOK, "", confirm(callers.daemon, second, "session-two")},
	})
}

func TestTheMapReadsTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	callers := newIssueCallers(t, tour, issue, testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As)
	get := func(caller testserver.TourCaller) func(string) *http.Request {
		return callers.send(t, http.MethodGet, http.MethodGet, caller, nil, "")
	}
	callers.requireSame(t,
		issueTarget{issue.Key, "/map", "/map", []addressedRequest{
			{"a person", http.StatusOK, "", get(callers.person)},
			{"the issue's daemon", http.StatusOK, "", get(callers.daemon)},
			{"another project's daemon", http.StatusOK, "", get(callers.otherDaemon)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), get(testserver.TourCaller{})},
		}},
		issueTarget{callers.hidden, "/map", "/map", []addressedRequest{
			{"the owner of the hidden project", http.StatusOK, "", get(callers.person)},
			{"a person who does not see the issue", http.StatusNotFound, apicode.IssueNotFound.Name(), get(callers.stranger)},
		}},
		issueTarget{missingIssueBeside(issue.Key), "/map", "/map", []addressedRequest{
			{"a person, of an issue that does not exist", http.StatusNotFound, apicode.IssueNotFound.Name(), get(callers.person)},
		}},
	)
}

func TestAWaitIsDeclaredTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	f := newPeopleReviewFixture(t)
	callers := newIssueCallers(t, f.Tour, f.Issue, f.Daemon)
	ask := f.Open(t)
	body := map[string]any{"ask_id": ask.ID, "ask_revision": testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened").Seq}
	declare := func(caller testserver.TourCaller, body map[string]any, key string) func(string) *http.Request {
		return callers.send(t, http.MethodPut, http.MethodPut, caller, body, key)
	}
	public := func(id string) string { return "/workflow/waits/" + id }
	internal := func(id string) string { return "/waits/" + id }
	stored := uuid.NewString()
	noAsk := apitest.WithFields(body, map[string]any{"ask_id": uuid.NewString()})
	callers.requireSame(t,
		issueTarget{f.Issue.Key, public(stored), internal(stored), []addressedRequest{
			{"another project's daemon", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), declare(callers.otherDaemon, body, "")},
			{"a person", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), declare(callers.person, body, "")},
			{"a session that is not the architect", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), declare(callers.worker, body, "")},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), declare(testserver.TourCaller{}, body, "")},
			{"the architect, of an ask that does not exist", http.StatusNotFound, apicode.AskNotFound.Name(), declare(f.Architect, noAsk, "")},
		}},
		issueTarget{callers.hidden, public(stored), internal(stored), []addressedRequest{
			{"a session, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), declare(f.Architect, body, "")},
			{"a person who does not see the issue", http.StatusNotFound, apicode.IssueNotFound.Name(), declare(callers.stranger, body, "")},
		}},
		issueTarget{missingIssueBeside(f.Issue.Key), public(stored), internal(stored), []addressedRequest{
			{"the architect, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), declare(f.Architect, body, "")},
		}},
	)

	atPublic, atInternal := "/api/v2/issues/"+f.Issue.Key+public(stored), "/api/internal/issues/"+f.Issue.Key+internal(stored)
	callers.requireWrittenOnce(t, "the wait at the internal address", atInternal, atPublic, declare(f.Architect, body, ""))
	key := uuid.NewString()
	first := apitest.WantStatus(t, "declare the wait under a key at the internal address", f.Tour.Serve(declare(f.Architect, body, key)(atInternal)), http.StatusOK)
	callers.requireRepeated(t, "the repeat at the public address", first, declare(f.Architect, body, key)(atPublic))
	reused := f.Tour.Serve(declare(f.Architect, noAsk, key)(atPublic))
	if code, _ := testserver.RefusalOf(t, reused); code != apicode.KeyReused.Name() {
		t.Errorf("another wait under the key answered %d %s, want %s", reused.Code, reused.Body.String(), apicode.KeyReused.Name())
	}
}

func TestTheRoleHoldersAreStoredTheSameAtBothTheirAddresses(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	callers := newIssueCallers(t, tour, issue, testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As)
	const public, internal = "/role-holder-session-set", "/role-holders"
	set := func(tester string) map[string]any {
		return map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue.Key, "tester")},
				{Role: "tester", Session: tester, Claim: testserver.ClaimTokenOf(issue.Key, "implementer"), WorksStep: true},
			},
		}
	}
	put := func(caller testserver.TourCaller, body map[string]any, key string) func(string) *http.Request {
		return callers.send(t, http.MethodPut, http.MethodPut, caller, body, key)
	}
	twice := set("ses-own")
	callers.requireSame(t,
		issueTarget{issue.Key, public, internal, []addressedRequest{
			{"a person", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), put(callers.person, set("ses-keyed"), "")},
			{"a session that is no daemon", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), put(callers.worker, set("ses-keyed"), "")},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), put(testserver.TourCaller{}, set("ses-keyed"), "")},
			{"a session named twice", http.StatusBadRequest, apicode.InvalidRoleHolder.Name(), put(callers.daemon, twice, "")},
		}},
		issueTarget{callers.hidden, public, internal, []addressedRequest{
			{"a daemon, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), put(callers.daemon, set("ses-keyed"), "")},
			{"a person who does not see the issue", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), put(callers.stranger, set("ses-keyed"), "")},
		}},
		issueTarget{missingIssueBeside(issue.Key), public, internal, []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), put(callers.daemon, set("ses-keyed"), "")},
		}},
	)

	atPublic, atInternal := "/api/v2/issues/"+issue.Key+public, "/api/internal/issues/"+issue.Key+internal
	callers.requireWrittenOnce(t, "the set at the public address", atPublic, atInternal, put(callers.daemon, set("ses-keyed"), ""))
	callers.requireSame(t, issueTarget{issue.Key, public, internal, []addressedRequest{
		{"another project's proven daemon", http.StatusOK, "", put(callers.otherDaemon, set("ses-keyed"), "")},
	}})
	key := uuid.NewString()
	first := apitest.WantStatus(t, "publish the next holders at the internal address", tour.Serve(put(callers.daemon, set("ses-next"), key)(atInternal)), http.StatusOK)
	callers.requireRepeated(t, "the repeat at the public address", first, put(callers.daemon, set("ses-next"), key)(atPublic))
	bySession := testserver.ReadRoleHolderSessionSet(t, tour.Handler, issue.Key).Holders
	if len(bySession) != 2 || bySession[0].Session != "ses-next" || !bySession[0].WorksStep || bySession[0].Claim != testserver.ClaimTokenOf(issue.Key, "implementer") ||
		bySession[1].Session != "ses-own" || bySession[1].WorksStep || bySession[1].Claim != testserver.ClaimTokenOf(issue.Key, "tester") {
		t.Errorf("the set by session is %+v, want both testers with their claims and ses-next at the step", bySession)
	}
	if fold := testserver.ReadRoleHolders(t, tour.Handler, issue.Key).Holders; len(fold) != 1 || fold[0].Role != "tester" || fold[0].Session != "ses-next" {
		t.Errorf("the set by role is %+v, want ses-next alone as the tester", fold)
	}
}

var reportOrders = []struct{ name, first, other string }{
	{"the public address first", "/api/v2", core.InternalPrefix},
	{"the internal address first", core.InternalPrefix, "/api/v2"},
}

func TestAReportCountsOnceAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			callers := newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-reporting-worker")
			binding := rig.Confirm(t, attempt, team, worker)
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
			submit := func(caller testserver.TourCaller, body report.Submission, key string) func(string) *http.Request {
				return callers.send(t, http.MethodPut, http.MethodPost, caller, body, key)
			}
			reports := "/issues/" + rig.Issue.Key + "/runs/" + attempt + "/reports"
			key, freshKey := uuid.NewString(), uuid.NewString()
			first := apitest.WantStatus(t, "submit the report", rig.Serve(submit(worker, submission, key)(order.first+reports)), http.StatusOK)
			callers.requireRepeated(t, "the repeat under its key at the other address", first, submit(worker, submission, key)(order.other+reports))
			fresh := apitest.WantStatus(t, "repeat under a fresh key at the other address", rig.Serve(submit(worker, submission, freshKey)(order.other+reports)), http.StatusOK)
			if fresh.Body.String() != first.Body.String() {
				t.Errorf("the repeat under a fresh key answered %s, want the first receipt %s", fresh.Body.String(), first.Body.String())
			}
			changed := submission
			changed.Facts.Summary = "Implemented something else"
			for what, sent := range map[string]struct{ key, code string }{
				"other facts under the same key":      {key, apicode.KeyReused.Name()},
				"other facts under another fresh key": {uuid.NewString(), apicode.RunReportConflict.Name()},
			} {
				refused := rig.Serve(submit(worker, changed, sent.key)(order.other + reports))
				if code, _ := testserver.RefusalOf(t, refused); code != sent.code {
					t.Errorf("%s answered %d %s, want %s", what, refused.Code, refused.Body.String(), sent.code)
				}
			}

			expired, err := rig.Database.Pool.Exec(t.Context(), `
				update request_keys set created_at = now() - interval '25 hours' where idempotency_key in ($1, $2)
			`, key, freshKey)
			if err != nil || expired.RowsAffected() != 2 {
				t.Fatalf("expire the report's keys: %v (%d rows)", err, expired.RowsAffected())
			}
			if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
				t.Fatalf("sweep the report's expired keys: %v", err)
			}
			if left := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key in ($1, $2)`, key, freshKey); left != 0 {
				t.Fatalf("the sweep left %d of the report's keys, want none", left)
			}
			callers.requireRepeated(t, "the repeat at the other address after its key expired", first, submit(worker, submission, key)(order.other+reports))
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt); stored != 1 {
				t.Errorf("the repeats left %d receipts, want one", stored)
			}
			if events := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, rig.Issue.Key); events != 1 {
				t.Errorf("the repeats left %d accepted events, want one", events)
			}
		})
	}
}

func TestACorrectedReportCountsOnceAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			callers := newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)
			run := uuid.NewString()
			rig.WriteStep(t, rig.Issue, run, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))))
			worker := rig.Worker(t, "session-correcting-worker")
			binding := report.Binding{Session: worker.Token, Start: 1, BindingID: uuid.NewString()}
			apitest.WantStatus(t, "bind the step's worker", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding), http.StatusOK)
			reports := "/issues/" + rig.Issue.Key + "/runs/" + run + "/reports"
			submit := func(body report.Submission, key string) func(string) *http.Request {
				return callers.send(t, http.MethodPut, http.MethodPost, worker, body, key)
			}
			submission := report.Submission{Launch: 1, BindingID: binding.BindingID, Facts: report.Facts{Summary: "Implemented the step", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
			returned := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the report", rig.Serve(submit(submission, uuid.NewString())(order.first+reports)), http.StatusOK))
			apitest.WantStatus(t, "return the report", rig.Call(t, http.MethodPut, "/runs/"+run+"/report-returns/"+returned.ID, rig.Daemon,
				map[string]any{"reason": "The branch has no open pull request"}), http.StatusOK)

			correction := submission
			correction.AfterReceipt, correction.Facts.Summary = returned.ID, "Implemented the step and opened the pull request"
			key := uuid.NewString()
			first := apitest.WantStatus(t, "submit the correction", rig.Serve(submit(correction, key)(order.first+reports)), http.StatusOK)
			callers.requireRepeated(t, "the repeat of the correction under its key at the other address", first, submit(correction, key)(order.other+reports))
			fresh := apitest.WantStatus(t, "repeat the correction under a fresh key at the other address", rig.Serve(submit(correction, uuid.NewString())(order.other+reports)), http.StatusOK)
			if fresh.Body.String() != first.Body.String() {
				t.Errorf("the repeat of the correction under a fresh key answered %s, want the first receipt %s", fresh.Body.String(), first.Body.String())
			}
			receipt := apitest.DecodeBody[report.Receipt](t, first).ID
			if receipt == returned.ID {
				t.Errorf("the correction answered the receipt %s of the report that it corrects, want its own", receipt)
			}
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2 and after_receipt = $3`, rig.Issue.Key, run, returned.ID); stored != 1 {
				t.Errorf("the repeats left %d receipts of the correction, want one", stored)
			}
			if events := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted' and payload->>'receipt' = $2`, rig.Issue.Key, receipt); events != 1 {
				t.Errorf("the repeats left %d accepted events of the correction, want one", events)
			}
		})
	}
}

func TestAReportIsRefusedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	callers := newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-reporting-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	submit := func(caller testserver.TourCaller, key string) func(string) *http.Request {
		return callers.send(t, http.MethodPut, http.MethodPost, caller, submission, key)
	}
	at, absent := "/runs/"+attempt+"/reports", "/runs/"+uuid.NewString()+"/reports"
	callers.requireSame(t,
		issueTarget{rig.Issue.Key, at, at, []addressedRequest{
			{"another project's daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), submit(callers.otherDaemon, uuid.NewString())},
			{"a person", http.StatusForbidden, apicode.RunReportForbidden.Name(), submit(callers.person, uuid.NewString())},
			{"a session that is not bound to the launch", http.StatusForbidden, apicode.RunReportForbidden.Name(), submit(callers.worker, uuid.NewString())},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), submit(testserver.TourCaller{}, uuid.NewString())},
			{"the worker without a key", http.StatusBadRequest, apicode.KeyInvalid.Name(), submit(worker, "")},
			{"the worker, and its repeat", http.StatusOK, "", submit(worker, uuid.NewString())},
		}},
		issueTarget{rig.Issue.Key, absent, absent, []addressedRequest{
			{"the worker, of a run that does not exist", http.StatusNotFound, apicode.RunReportMissing.Name(), submit(worker, uuid.NewString())},
		}},
		issueTarget{callers.hidden, at, at, []addressedRequest{
			{"a worker, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), submit(worker, uuid.NewString())},
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), submit(callers.stranger, uuid.NewString())},
		}},
		issueTarget{missingIssueBeside(rig.Issue.Key), at, at, []addressedRequest{
			{"the worker, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), submit(worker, uuid.NewString())},
		}},
	)
}

func TestAReceiptReadsTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newReportedRun(t)
	get := f.reader(t)
	of := func(run, receipt string) string { return "/runs/" + run + "/reports/" + receipt }
	at, absent := of(f.attempt, f.receipt.ID), uuid.NewString()
	f.callers.requireSame(t,
		issueTarget{f.rig.Issue.Key, at, at, []addressedRequest{
			{"the worker", http.StatusOK, "", get(f.worker)},
			{"the issue's daemon", http.StatusOK, "", get(f.callers.daemon)},
			{"another project's daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.otherDaemon)},
			{"a person", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.person)},
			{"a session that is not the receipt's worker", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.worker)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), get(testserver.TourCaller{})},
			{"a query key that the row does not declare", http.StatusBadRequest, apicode.QueryKeyUnknown.Name(), func(path string) *http.Request {
				return get(f.worker)(path + "?launch=1")
			}},
		}},
		issueTarget{f.rig.Issue.Key, of(f.attempt, absent), of(f.attempt, absent), []addressedRequest{
			{"the worker, of a receipt that does not exist", http.StatusNotFound, apicode.RunReportMissing.Name(), get(f.worker)},
		}},
		issueTarget{f.rig.Issue.Key, of(f.attempt, "newest"), of(f.attempt, "newest"), []addressedRequest{
			{"the worker, of a receipt that is no UUID", http.StatusBadRequest, apicode.RunReportInput.Name(), get(f.worker)},
		}},
		issueTarget{f.callers.hidden, at, at, []addressedRequest{
			{"a worker, of a hidden issue", http.StatusNotFound, apicode.IssueNotFound.Name(), get(f.worker)},
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.stranger)},
		}},
		issueTarget{missingIssueBeside(f.rig.Issue.Key), at, at, []addressedRequest{
			{"the worker, of an issue that does not exist", http.StatusNotFound, apicode.IssueNotFound.Name(), get(f.worker)},
		}},
	)
}

func TestTheLatestReceiptIsTheRunsReport(t *testing.T) {
	t.Parallel()
	f := newReportedRun(t)
	get := f.reader(t)
	newest := func(run string) string { return "/runs/" + run + "/report" }
	latest := func(run string) string { return "/runs/" + run + "/reports/latest" }
	f.callers.requireSame(t,
		issueTarget{f.rig.Issue.Key, newest(f.attempt), latest(f.attempt), []addressedRequest{
			{"the worker", http.StatusOK, "", get(f.worker)},
			{"the issue's daemon", http.StatusOK, "", get(f.callers.daemon)},
			{"another project's daemon", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.otherDaemon)},
			{"a person", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.person)},
			{"a session that is not the receipt's worker", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.worker)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), get(testserver.TourCaller{})},
		}},
		issueTarget{f.rig.Issue.Key, newest("x"), latest("x"), []addressedRequest{
			{"the worker, of a run that is no UUID", http.StatusBadRequest, apicode.RunReportInput.Name(), get(f.worker)},
		}},
		issueTarget{f.callers.hidden, newest(f.attempt), latest(f.attempt), []addressedRequest{
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(f.callers.stranger)},
		}},
		issueTarget{missingIssueBeside(f.rig.Issue.Key), newest(f.attempt), latest(f.attempt), []addressedRequest{
			{"the worker, of an issue that does not exist", http.StatusNotFound, apicode.IssueNotFound.Name(), get(f.worker)},
		}},
	)
	on := "/issues/" + f.rig.Issue.Key
	for _, read := range []struct {
		name, path, code string
		status           int
	}{
		{"the newest report of a run without one", core.InternalPrefix + on + latest(f.unreported), apicode.RunHasNoReport.Name(), http.StatusNotFound},
		{"a receipt that a run without a report does not hold", core.InternalPrefix + on + "/runs/" + f.unreported + "/reports/" + f.receipt.ID, apicode.RunReportMissing.Name(), http.StatusNotFound},
		{"today's read of a run without a report", "/api/v2" + on + newest(f.unreported), apicode.RunReportMissing.Name(), http.StatusNotFound},
		{"today's read of a receipt called latest", "/api/v2" + on + latest(f.attempt), apicode.RunReportInput.Name(), http.StatusBadRequest},
	} {
		answer := f.rig.Serve(get(f.callers.daemon)(read.path))
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != read.status || code != read.code {
			t.Errorf("%s answered %d %s, want %d %s", read.name, answer.Code, answer.Body.String(), read.status, read.code)
		}
	}
}

type reportedRun struct {
	rig                 testserver.TaskWorkflowRig
	callers             issueCallers
	worker              testserver.TourCaller
	attempt, unreported string
	receipt             report.Receipt
}

func newReportedRun(t *testing.T) reportedRun {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "implementer"})
	team := uuid.NewString()
	f := reportedRun{rig: rig, callers: newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon), worker: rig.Worker(t, "session-reporting-worker")}
	f.attempt, f.unreported = rig.Take(t, "one", team), rig.Take(t, "two", team)
	binding := rig.Confirm(t, f.attempt, team, f.worker)
	f.receipt = apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the work", rig.Submit(t, f.attempt, binding, f.worker,
		report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	return f
}

func (f reportedRun) reader(t *testing.T) func(testserver.TourCaller) func(string) *http.Request {
	return func(caller testserver.TourCaller) func(string) *http.Request {
		return f.callers.send(t, http.MethodGet, http.MethodGet, caller, nil, "")
	}
}

type planWrites struct {
	rig     testserver.TaskWorkflowRig
	callers issueCallers
}

func newPlanWrites(t *testing.T) planWrites {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	return planWrites{rig: rig, callers: newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)}
}

func (f planWrites) put(t *testing.T, caller testserver.TourCaller, id string, body map[string]any, key string) func(string) *http.Request {
	return func(path string) *http.Request {
		t.Helper()
		sent := body
		if strings.HasPrefix(path, core.InternalPrefix+"/") {
			sent = apitest.WithFields(body, map[string]any{"id": id})
		}
		return f.callers.send(t, http.MethodPut, http.MethodPut, caller, sent, key)(path)
	}
}

func (f planWrites) paths(id string) (public, internal string) {
	on := "/issues/" + f.rig.Issue.Key
	return "/api/v2" + on + "/plans/" + id, core.InternalPrefix + on + "/plan"
}

func (f planWrites) selected(t *testing.T) *workflowstore.Plan {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), f.rig.Database.Pool, f.rig.Issue.Key)
	if err != nil {
		t.Fatalf("read the issue's selected plan: %v", err)
	}
	return plan
}

func defaultTaskPlan(tasks ...map[string]any) map[string]any {
	return map[string]any{"source": "default", "generation": 1, "tasks": tasks}
}

func TestThePlanIsSelectedTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	id := uuid.NewString()
	plan := defaultTaskPlan(map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "tester", "needs": []string{"one"}})
	put := func(caller testserver.TourCaller, body map[string]any) func(string) *http.Request {
		return f.put(t, caller, id, body, "")
	}
	noGeneration := apitest.WithFields(plan, map[string]any{"generation": 0})
	loop := defaultTaskPlan(map[string]any{"id": "one", "role": "implementer", "needs": []string{"two"}}, map[string]any{"id": "two", "role": "tester", "needs": []string{"one"}})
	fromDaemon := apitest.WithFields(plan, map[string]any{"actor": map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(f.rig.Issue.Key)}})
	const internal = "/plan"
	f.callers.requireSame(t,
		issueTarget{f.rig.Issue.Key, "/plans/" + id, internal, []addressedRequest{
			{"another project's daemon", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.otherDaemon, plan)},
			{"a person", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.person, plan)},
			{"a session that is no daemon", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.worker, plan)},
			{"the deployment's shared token", http.StatusForbidden, apicode.StepWriter.Name(), put(testserver.TourBearer("agent-token"), fromDaemon)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), put(testserver.TourCaller{}, plan)},
			{"a generation below 1", http.StatusBadRequest, apicode.PlanInput.Name(), put(f.callers.daemon, noGeneration)},
			{"two tasks that need each other", http.StatusBadRequest, apicode.PlanInput.Name(), put(f.callers.daemon, loop)},
		}},
		issueTarget{f.rig.Issue.Key, "/plans/not-a-uuid", internal, []addressedRequest{
			{"an id that is no UUID", http.StatusBadRequest, apicode.PlanInput.Name(), f.put(t, f.callers.daemon, "not-a-uuid", plan, "")},
		}},
		issueTarget{f.callers.hidden, "/plans/" + id, internal, []addressedRequest{
			{"a daemon, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), put(f.callers.daemon, plan)},
			{"a person who does not see the issue", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.stranger, plan)},
		}},
		issueTarget{missingIssueBeside(f.rig.Issue.Key), "/plans/" + id, internal, []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), put(f.callers.daemon, plan)},
		}},
	)

	atPublic, atPlan := f.paths(id)
	f.callers.requireWrittenOnce(t, "the plan at the public address", atPublic, atPlan, put(f.callers.daemon, plan))
	another := newPlanWrites(t)
	public, atInternal := another.paths(strings.ToUpper(id))
	for _, sent := range []struct {
		name, path string
		put        func(string) *http.Request
	}{
		{"the plan at the internal address first, its id in capitals", atInternal, another.put(t, another.callers.daemon, strings.ToUpper(id), plan, "")},
		{"its repeat at the public address", public, another.put(t, another.callers.daemon, id, plan, "")},
	} {
		answer := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, sent.name, another.rig.Serve(sent.put(sent.path)), http.StatusOK))
		if answer.ID != id || len(answer.Tasks) != 2 || answer.Tasks[1].Role != "tester" {
			t.Errorf("%s answered %+v, want plan %s with its two tasks", sent.name, answer, id)
		}
	}
	if events := apitest.PlanEventsOf(t, another.rig.Database, another.rig.Issue.Key); len(events) != 1 {
		t.Errorf("the plan and its repeat left %d plan events, want one", len(events))
	}

	key := uuid.NewString()
	next := apitest.WithFields(plan, map[string]any{"generation": 2})
	nextID := uuid.NewString()
	first := apitest.WantStatus(t, "select a plan under a key", another.rig.Serve(another.put(t, another.callers.daemon, nextID, next, key)(atInternal)), http.StatusOK)
	another.callers.requireRepeated(t, "the repeat under the key", first, another.put(t, another.callers.daemon, nextID, next, key)(atInternal))
}

func TestAPositionalPlanIsRefusedAtTheInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	id := uuid.NewString()
	public, internal := f.paths(id)
	for name, body := range map[string]map[string]any{
		"tasks with steps": defaultTaskPlan(map[string]any{"id": "work", "steps": []string{"implementer"}}),
		"no task":          defaultTaskPlan(),
	} {
		refused := f.rig.Serve(f.put(t, f.callers.daemon, id, body, "")(internal))
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.PlanInput.Name() {
			t.Errorf("a plan with %s answered %d %s, want 400 %s", name, refused.Code, refused.Body.String(), apicode.PlanInput.Name())
		}
		unadmitted := f.rig.Serve(f.put(t, f.callers.person, id, body, "")(internal))
		if code, _ := testserver.RefusalOf(t, unadmitted); unadmitted.Code != http.StatusForbidden || code != apicode.StepWriter.Name() {
			t.Errorf("a person's plan with %s answered %d %s, want 403 %s", name, unadmitted.Code, unadmitted.Body.String(), apicode.StepWriter.Name())
		}
	}
	if plan := f.selected(t); plan != nil {
		t.Fatalf("the refused plans left %+v, want no plan", plan)
	}
	apitest.WantStatus(t, "record a plan with steps at the public address",
		f.rig.Serve(f.put(t, f.callers.daemon, id, defaultTaskPlan(map[string]any{"id": "work", "steps": []string{"implementer"}}), "")(public)), http.StatusOK)
}

func TestAnOlderPlanNeverReplacesANewerOneAtTheInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	document := testserver.CreateIssueDocument(t, f.rig.Handler, f.rig.Issue.Key, "plan.md", ":::plan_task{#work role=\"implementer\"}\nBuild the parser.\n:::\n")
	apitest.EditToVersion(t, f.rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": "Build the parser.", "with": "Build the parser and its tests."})
	id := uuid.NewString()
	public, internal := f.paths(id)
	version := func(number int) map[string]any {
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": number,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	}
	newer := apitest.WantStatus(t, "select version 2", f.rig.Serve(f.put(t, f.callers.daemon, id, version(2), "")(internal)), http.StatusOK)
	for name, sent := range map[string]*http.Request{
		"version 1":                            f.put(t, f.callers.daemon, id, version(1), "")(internal),
		"version 1 at the public address":      f.put(t, f.callers.daemon, id, version(1), "")(public),
		"a delayed default plan of the run":    f.put(t, f.callers.daemon, uuid.NewString(), defaultTaskPlan(map[string]any{"id": "planning", "role": "planner"}), "")(internal),
		"version 2 again, as its first answer": f.put(t, f.callers.daemon, id, version(2), "")(internal),
	} {
		answer := apitest.WantStatus(t, "send "+name+" after version 2", f.rig.Serve(sent), http.StatusOK)
		if stands := withoutRecipients(t, newer); withoutRecipients(t, answer) != stands {
			t.Errorf("%s after version 2 answered %s, want the plan as it stands: %s", name, answer.Body.String(), stands)
		}
	}
	if plan := f.selected(t); plan == nil || plan.ID != id || plan.Document == nil || plan.Document.Version != 2 || plan.Tasks[0].Text != "Build the parser and its tests." {
		t.Errorf("the issue's plan is %+v, want version 2 of plan %s", plan, id)
	}
}

func TestACancellationAnswersTheSameAtBothPlanAddresses(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	keep, drop := map[string]any{"id": "keep", "role": "implementer"}, map[string]any{"id": "drop", "role": "implementer"}
	f.rig.SetPlan(t, keep, drop)
	id := uuid.NewString()
	public, internal := f.paths(id)
	removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
		"cancellations": []map[string]string{{"task": "drop", "reason": "The work is outside this issue."}}}
	first := apitest.WantStatus(t, "cancel a task at the internal address", f.rig.Serve(f.put(t, f.callers.daemon, id, removal, "")(internal)), http.StatusOK)
	for name, path := range map[string]string{"the internal address": internal, "the public address": public} {
		again := apitest.WantStatus(t, "repeat the cancellation at "+name, f.rig.Serve(f.put(t, f.callers.daemon, id, removal, "")(path)), http.StatusOK)
		if again.Body.String() != first.Body.String() {
			t.Errorf("the repeat at %s answered %s, want the first answer %s", name, again.Body.String(), first.Body.String())
		}
	}
	if plan := f.selected(t); plan == nil || plan.ID != id || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "keep" {
		t.Errorf("the issue's plan is %+v, want the kept task alone", plan)
	}
}

func TestATextEditChecksTheCurrentHolderAtTheInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	rig, issue := f.rig, f.rig.Issue.Key
	const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
	document := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", ":::plan_task{#build steps=\"implementer\"}\n"+oldText+"\n:::\n")
	apitest.EditToVersion(t, rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": oldText, "with": newText})
	team := testserver.ActivateTaskTeam(t, rig)
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan's holder",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("the team holds no plan attempt: %+v", custody)
	}
	id, imported := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": imported,
		"plan": map[string]any{"id": id, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "build", "role": "implementer", "text": oldText, "merges": false}}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
	}), imported, id, 1)
	edit := func(session string) map[string]any {
		return map[string]any{"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{},
			"artifact_id": document.ID, "previous_version": 1, "version": 2, "plan_attempt": custody.Attempt, "architect_session": session}
	}
	const holder, replacement = "session-architect", "session-architect-replacement"
	public, internal := f.paths(id)
	key := uuid.NewString()
	first := apitest.WantStatus(t, "select the new text at the internal address", rig.Serve(f.put(t, f.callers.daemon, id, edit(holder), key)(internal)), http.StatusOK)
	if plan := apitest.DecodeBody[model.PlanRecord](t, first); plan.Version == nil || *plan.Version != 2 || plan.Tasks[0].Text != newText {
		t.Fatalf("the edit answered %+v, want version 2 with its text", plan)
	}
	callers := []addressedRequest{
		{"the holder's repeat", http.StatusOK, "", f.put(t, f.callers.daemon, id, edit(holder), "")},
		{"an edit of another base", http.StatusConflict, apicode.RunReportConflict.Name(), f.put(t, f.callers.daemon, id, apitest.WithFields(edit(holder), map[string]any{"previous_version": 2, "version": 3, "generation": 2}), "")},
		{"an edit with no later version", http.StatusBadRequest, apicode.PlanInput.Name(), f.put(t, f.callers.daemon, id, apitest.WithFields(edit(holder), map[string]any{"previous_version": 2}), "")},
	}
	requireSameAnswers(t, rig.Serve, public, internal, callers)
	apitest.WantStatus(t, "replace the architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": replacement}},
	}), http.StatusOK)
	requireSameAnswers(t, rig.Serve, public, internal, []addressedRequest{
		{"the old holder under its key", http.StatusForbidden, apicode.RunReportForbidden.Name(), f.put(t, f.callers.daemon, id, edit(holder), key)},
		{"the new holder", http.StatusOK, "", f.put(t, f.callers.daemon, id, edit(replacement), "")},
	})
}
