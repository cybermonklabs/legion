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
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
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

func TestAnAgentFailureIsRecordedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	callers := newIssueCallers(t, tour, issue, testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As)
	const address = "/role-failures"
	record := func(caller testserver.TourCaller, role, key string) func(string) *http.Request {
		failure := testserver.TourRoleFailure()
		failure["role"] = role
		return callers.send(t, http.MethodPost, http.MethodPost, caller, testserver.RoleFailureRecord(issue, failure).Body, key)
	}
	callers.requireSame(t,
		issueTarget{issue.Key, address, address, []addressedRequest{
			{"the daemon of another project", http.StatusForbidden, apicode.ProjectScope.Name(), record(callers.otherDaemon, "tester", "")},
			{"a person", http.StatusForbidden, apicode.StepWriter.Name(), record(callers.person, "tester", "")},
			{"a role that is no role's name", http.StatusBadRequest, apicode.InvalidBody.Name(), record(callers.daemon, "Tester", "")},
		}},
		issueTarget{callers.hidden, address, address, []addressedRequest{
			{"a daemon, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), record(callers.daemon, "tester", "")},
		}},
		issueTarget{missingIssueBeside(issue.Key), address, address, []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), record(callers.daemon, "tester", "")},
		}},
	)

	public, internal := "/api/v2/issues/"+issue.Key+address, "/api/internal/issues/"+issue.Key+address
	for _, written := range []struct{ role, first, other string }{{"tester", public, internal}, {"reviewer", internal, public}} {
		recorded := apitest.WantStatus(t, "the failure at "+written.first, tour.Serve(record(callers.daemon, written.role, "")(written.first)), http.StatusCreated)
		held := apitest.WantStatus(t, "the same failure at "+written.other, tour.Serve(record(callers.daemon, written.role, "")(written.other)), http.StatusOK)
		if stored, sent := withoutRecipients(t, held), withoutRecipients(t, recorded); stored != sent {
			t.Errorf("the repeat at %s answered %s, want the event of the first write: %s", written.other, stored, sent)
		}
	}
	key := uuid.NewString()
	first := apitest.WantStatus(t, "a keyed failure at the internal address", tour.Serve(record(callers.daemon, "merger", key)(internal)), http.StatusCreated)
	callers.requireRepeated(t, "its repeat at the public address", first, record(callers.daemon, "merger", key)(public))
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
		{"the public read of a run without a report", "/api/v2" + on + newest(f.unreported), apicode.RunReportMissing.Name(), http.StatusNotFound},
		{"the public read of a receipt called latest", "/api/v2" + on + latest(f.attempt), apicode.RunReportInput.Name(), http.StatusBadRequest},
	} {
		answer := f.rig.Serve(get(f.callers.daemon)(read.path))
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != read.status || code != read.code {
			t.Errorf("%s answered %d %s, want %d %s", read.name, answer.Code, answer.Body.String(), read.status, read.code)
		}
	}
}

func TestAMissingReportIsToldOnlyToWhoSeesTheTeam(t *testing.T) {
	t.Parallel()
	source, taker, _, take := testserver.ManualOutsideTask(t)
	run, broker := "/issues/"+source.Issue.Key+"/runs/"+take(), testserver.NewBrokerCaller(t)
	const member, unlisted, restricted = "alice", "bob", "restricted@example.com"
	teamProject := core.LegionProjectOfForTest(taker.Issue.Key)
	testserver.SeedMember(t, source.Database, *api.ServerDepsForTest(source.Served), restricted, "restricted", teamProject)
	makeSightProjectPrivate(t, source.RouteTour, teamProject)
	for _, reader := range []struct {
		name, person, session string
		status                int
		public, internal      apicode.Code
	}{
		{"a member who is not on the list of the team's project", unlisted, "agent-of-an-unlisted-person", http.StatusForbidden, apicode.RunReportForbidden, apicode.RunReportForbidden},
		{"a restricted member who is on that list and does not see the issue", restricted, "agent-of-a-restricted-member", http.StatusNotFound, apicode.IssueNotFound, apicode.IssueNotFound},
		{"a member who sees both", member, "agent-of-a-member", http.StatusNotFound, apicode.RunReportMissing, apicode.RunHasNoReport},
	} {
		answer := apitest.LiveNamedToken(broker.Jkt)
		answer.Person, answer.Session, answer.Projects = reader.person, reader.session, []string{teamProject}
		source.BrokerSays(answer.Session, answer)
		get := issueCallers{tour: source.RouteTour}.send(t, http.MethodGet, http.MethodGet, testserver.TourCaller{Token: answer.Session, Broker: broker}, nil, "")
		for path, want := range map[string]apicode.Code{"/api/v2" + run + "/report": reader.public, core.InternalPrefix + run + "/reports/latest": reader.internal} {
			response := source.Serve(get(path))
			if code, _ := testserver.RefusalOf(t, response); response.Code != reader.status || code != want.Name() {
				t.Errorf("the agent of %s reads %s: %d %s, want %d %s", reader.name, path, response.Code, response.Body.String(), reader.status, want.Name())
			}
		}
	}
}

func TestADaemonReadsItsHiddenProjectForAPersonWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	f, broker := newReportedRun(t), testserver.NewBrokerCaller(t)
	project := core.LegionProjectOfForTest(f.rig.Issue.Key)
	makeSightProjectPrivate(t, f.rig.RouteTour, project)
	const member, unlisted = "alice", "bob"
	says := func(token, person string, answer ciphertoken.Introspection) testserver.TourCaller {
		answer.Person, answer.Projects = person, []string{project}
		f.rig.BrokerSays(token, answer)
		return testserver.TourCaller{Token: token, Broker: broker}
	}
	daemonOfMember := says("the-daemon-of-a-member", member, testserver.LiveDaemonTokenOf(broker.Jkt, project))
	daemonOfUnlisted := says("the-daemon-of-an-unlisted-person", unlisted, testserver.LiveDaemonTokenOf(broker.Jkt, project))
	agentOfUnlisted := says("the-agent-of-an-unlisted-person", unlisted, apitest.LiveNamedToken(broker.Jkt))
	get, on := f.reader(t), core.InternalPrefix+"/issues/"+f.rig.Issue.Key
	for _, path := range []string{on + "/workflow", on + "/runs/" + f.attempt + "/reports/" + f.receipt.ID, on + "/runs/" + f.attempt + "/reports/latest"} {
		seen := apitest.WantStatus(t, "the daemon of a member reads "+path, f.rig.Serve(get(daemonOfMember)(path)), http.StatusOK).Body.String()
		if !strings.Contains(seen, f.attempt) {
			t.Fatalf("GET %s does not name the run %s: %s", path, f.attempt, seen)
		}
		if got := f.rig.Serve(get(daemonOfUnlisted)(path)); got.Code != http.StatusOK || got.Body.String() != seen {
			t.Errorf("GET %s answers the daemon of a person who does not see the project %d %s, want %s", path, got.Code, got.Body, seen)
		}
		if got := f.rig.Serve(get(agentOfUnlisted)(path)); got.Code == http.StatusOK || strings.Contains(got.Body.String(), f.attempt) {
			t.Errorf("GET %s answers the agent of a person who does not see the project %d %s", path, got.Code, got.Body)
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
