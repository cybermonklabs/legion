//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type issueCallers struct {
	tour           *testserver.RouteTour
	daemon, person testserver.TourCaller
}

func newIssueCallers(tour *testserver.RouteTour, daemon testserver.TourCaller) issueCallers {
	return issueCallers{tour: tour, daemon: daemon, person: testserver.TourPerson("alice")}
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
	apitest.RequireAnswerAgain(t, what, first, callers.tour.Serve(repeat))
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

func callerOfALimitedMember(t *testing.T, tour *testserver.RouteTour, session, person, sees string, listed ...string) testserver.TourCaller {
	t.Helper()
	testserver.SeedMember(t, tour.Database, *api.ServerDepsForTest(tour.Served), person, "restricted", sees)
	caller := testserver.TourCaller{Token: session + "-of-" + person, Broker: testserver.NewBrokerCaller(t)}
	answer := apitest.LiveNamedToken(caller.Broker.Jkt)
	answer.Person, answer.Session, answer.Projects = person, session, listed
	tour.BrokerSays(caller.Token, answer)
	return caller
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
	callers := newIssueCallers(rig.RouteTour, rig.Daemon)
	team := uuid.NewString()
	take := func(caller testserver.TourCaller, task string) func(string) *http.Request {
		return callers.send(t, http.MethodPost, http.MethodPost, caller, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task)), "")
	}
	const one = "/tasks/one/take"
	before := rig.Snapshot(t)
	revision := rig.Revision(t, "one")
	stale := callers.send(t, http.MethodPost, http.MethodPost, callers.daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), revision+1), "")
	callers.requireSame(t,
		issueTarget{rig.Issue.Key, one, one, []addressedRequest{
			{"the issue's daemon, with a different readiness revision", http.StatusConflict, apicode.RunReportConflict.Name(), stale},
		}},
		issueTarget{rig.Issue.Key, "/tasks/absent/take", "/tasks/absent/take", []addressedRequest{
			{"the issue's daemon, of a task that does not exist", http.StatusNotFound, apicode.RunReportMissing.Name(), take(callers.daemon, "two")},
		}},
		issueTarget{missingIssueBeside(rig.Issue.Key), one, one, []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), take(callers.daemon, "two")},
		}},
	)
	if after := rig.Snapshot(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused takes changed the workflow: before %+v, after %+v", before, after)
	}
	const two = "/tasks/two/take"
	public, internal := "/api/v2/issues/"+rig.Issue.Key, "/api/internal/issues/"+rig.Issue.Key
	callers.requireWrittenOnce(t, "the take at the public address", public+one, internal+one, take(callers.daemon, "one"))
	callers.requireWrittenOnce(t, "the take at the internal address", internal+two, public+two, take(callers.daemon, "two"))
	if after := rig.Snapshot(t); len(after.Attempts) != 2 {
		t.Fatalf("two authorized takes left %d attempts, want two", len(after.Attempts))
	}
}

func TestTheLaunchIsConfirmedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "implementer"})
	callers := newIssueCallers(rig.RouteTour, rig.Daemon)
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
		issueTarget{missingIssueBeside(rig.Issue.Key), at(absent), at(absent), []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), confirm(callers.daemon, second, "session-two")},
		}},
	)
	requireSameAnswers(t, rig.Serve, "/api/internal/issues/"+rig.Issue.Key+at(second), "/api/v2/issues/"+rig.Issue.Key+at(second), []addressedRequest{
		{"the launch at the internal address first", http.StatusOK, "", confirm(callers.daemon, second, "session-two")},
	})
}

func TestTheMapOfAMissingIssueIsRefusedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	callers := newIssueCallers(tour, testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As)
	callers.requireSame(t, issueTarget{missingIssueBeside(issue.Key), "/map", "/map", []addressedRequest{
		{"a person, of an issue that does not exist", http.StatusNotFound, apicode.IssueNotFound.Name(),
			callers.send(t, http.MethodGet, http.MethodGet, callers.person, nil, "")},
	}})
}

func TestAWaitIsDeclaredTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	callers := newIssueCallers(f.Tour, f.Daemon)
	ask := f.Open(t)
	revision := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened").Seq
	body := map[string]any{"ask_id": ask.ID, "ask_revision": revision}
	declare := func(caller testserver.TourCaller, body map[string]any, key string) func(string) *http.Request {
		return callers.send(t, http.MethodPut, http.MethodPut, caller, body, key)
	}
	public := func(id string) string { return "/workflow/waits/" + id }
	internal := func(id string) string { return "/waits/" + id }
	stored := uuid.NewString()
	noAsk := apitest.WithFields(body, map[string]any{"ask_id": uuid.NewString()})
	wrongRevision := apitest.WithFields(body, map[string]any{"ask_revision": revision + 1})
	waitCount := func() int64 {
		t.Helper()
		return apitest.CountRows(t, f.Tour.Database, `select count(*) from workflow_people_waits where issue_key = $1`, f.Issue.Key)
	}
	before := waitCount()
	callers.requireSame(t,
		issueTarget{f.Issue.Key, public(stored), internal(stored), []addressedRequest{
			{"the architect, of an ask that does not exist", http.StatusNotFound, apicode.AskNotFound.Name(), declare(f.Architect, noAsk, "")},
			{"the architect, at a revision the open ask does not hold", http.StatusConflict, apicode.AskEdited.Name(), declare(f.Architect, wrongRevision, "")},
		}},
		issueTarget{missingIssueBeside(f.Issue.Key), public(stored), internal(stored), []addressedRequest{
			{"the architect, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), declare(f.Architect, body, "")},
		}},
	)
	if after := waitCount(); after != before {
		t.Fatalf("refused waits changed the stored count from %d to %d", before, after)
	}

	atPublic, atInternal := "/api/v2/issues/"+f.Issue.Key+public(stored), "/api/internal/issues/"+f.Issue.Key+internal(stored)
	callers.requireWrittenOnce(t, "the wait at the internal address", atInternal, atPublic, declare(f.Architect, body, ""))
	if after := waitCount(); after != before+1 {
		t.Fatalf("the valid declaration and its repeat left %d waits, want %d", after, before+1)
	}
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
	callers := newIssueCallers(tour, testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As)
	for _, session := range []string{"ses-own", "ses-next"} {
		apitest.SeedSession(t, tour.Database, session, core.LegionProjectOfForTest(issue.Key))
	}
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

func TestAWaitingReportIsTheSameReportAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull + 4
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewReportObservationReplayFixture(t, number, false)
			key := uuid.NewString()
			callers := newIssueCallers(f.RouteTour, f.Daemon)
			send := func(prefix string, change func([]byte) []byte) *httptest.ResponseRecorder {
				t.Helper()
				saved := f.Request(t, key)
				body, err := io.ReadAll(saved.Body)
				if err != nil {
					t.Fatal(err)
				}
				request := callers.send(t, http.MethodPut, http.MethodPost, f.Submitter(), json.RawMessage(change(body)), key)
				return f.Serve(request(prefix + strings.TrimPrefix(saved.URL.Path, "/api/v2")))
			}
			same := func(body []byte) []byte { return body }
			changed := func(body []byte) []byte {
				other := bytes.Replace(body, []byte("Completed the work"), []byte("Completed other work"), 1)
				if bytes.Equal(other, body) {
					t.Fatalf("the report %s has no summary to change", body)
				}
				return other
			}
			requireWaiting := func(what string, answer *httptest.ResponseRecorder) {
				t.Helper()
				if code, _ := testserver.RefusalOf(t, answer); code != apicode.RunReportPullIdentityUnavailable.Name() {
					t.Errorf("%s answered %d %s, want %s", what, answer.Code, answer.Body, apicode.RunReportPullIdentityUnavailable.Name())
				}
			}
			requireWaiting("the report before its pull request is observed", send(order.first, same))
			requireWaiting("its repeat at the other address", send(order.other, same))
			apitest.RequireRefused(t, send(order.other, changed), http.StatusUnprocessableEntity, apicode.KeyReused.Name())

			f.ObservePull(t, repositoryID, pullID)
			apitest.RequireRefused(t, send(order.other, changed), http.StatusUnprocessableEntity, apicode.KeyReused.Name())
			accepted := send(order.other, same)
			f.RequireAcceptance(t, accepted, key)
			apitest.RequireAnswerAgain(t, "the repeat at the first address after the acceptance", accepted, send(order.first, same))
			f.CheckEffects(t, "after the repeats at both addresses", 1)
			f.CheckKeptRefusals(t, key, 0)
		})
	}
}

func TestAnAgentFailureIsRecordedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	callers := newIssueCallers(tour, testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As)
	const address = "/role-failures"
	record := func(caller testserver.TourCaller, role, key string) func(string) *http.Request {
		failure := testserver.TourRoleFailure()
		failure["role"] = role
		return callers.send(t, http.MethodPost, http.MethodPost, caller, testserver.RoleFailureRecord(issue, failure).Body, key)
	}
	callers.requireSame(t,
		issueTarget{issue.Key, address, address, []addressedRequest{
			{"a role that is no role's name", http.StatusBadRequest, apicode.InvalidBody.Name(), record(callers.daemon, "Tester", "")},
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
			callers := newIssueCallers(rig.RouteTour, rig.Daemon)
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
			apitest.LoseAnswer(t, rig.Database, key)
			callers.requireRepeated(t, "the repeat at the other address once the first answer is lost", first, submit(worker, submission, key)(order.other+reports))
			fresh := apitest.WantStatus(t, "repeat under a fresh key at the other address", rig.Serve(submit(worker, submission, freshKey)(order.other+reports)), http.StatusOK)
			if fresh.Body.String() != first.Body.String() {
				t.Errorf("the repeat under a fresh key answered %s, want the first receipt %s", fresh.Body.String(), first.Body.String())
			}
			apitest.SeedExec(t, rig.Database, "forget the decision of the fresh key", `delete from workflow_run_report_acceptances where request_key = $1`, freshKey)
			apitest.LoseAnswer(t, rig.Database, freshKey)
			callers.requireRepeated(t, "the repeat at the first address from the point that the fresh key holds", fresh, submit(worker, submission, freshKey)(order.first+reports))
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
			for _, version := range []string{order.first, order.other} {
				reused := rig.Serve(submit(worker, changed, key)(version + reports))
				if code, _ := testserver.RefusalOf(t, reused); code != apicode.KeyReused.Name() || reused.Header().Get(contracts.IdempotencyKeyHeader) == "" || apitest.Replayed(reused) {
					t.Errorf("other facts under the expired key at %s answered %d %s (Idempotency-Key %q, replayed %v), want a first %s that names the key",
						version, reused.Code, reused.Body.String(), reused.Header().Get(contracts.IdempotencyKeyHeader), apitest.Replayed(reused), apicode.KeyReused.Name())
				}
			}
			if left := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); left != 0 {
				t.Errorf("the server holds the expired key %d times again, so the report's own decision did not answer", left)
			}
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt); stored != 1 {
				t.Errorf("the repeats left %d receipts, want one", stored)
			}
			if events := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, rig.Issue.Key); events != 1 {
				t.Errorf("the repeats left %d accepted events, want one", events)
			}
		})
	}
}

// TestAReportNeedsItsWorkersAccessAtBothItsAddresses sends a report as callers who never had the right to it, and as its
// worker before and after the worker's person lost the project.
func TestAReportNeedsItsWorkersAccessAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	f := newReportedRun(t)
	tour, project, forbidden := f.rig.RouteTour, core.LegionProjectOfForTest(f.rig.Issue.Key), apicode.RunReportForbidden.Name()
	oversized := f.submission
	oversized.Facts.Body = strings.Repeat("x", 6*contracts.DispatchHandoffBodyMax+8<<10)
	submit := func(caller testserver.TourCaller, body report.Submission) func(string) *http.Request {
		return f.callers.send(t, http.MethodPut, http.MethodPost, caller, body, uuid.NewString())
	}
	requireSame := func(requests ...addressedRequest) {
		t.Helper()
		at := "/runs/" + f.attempt + "/reports"
		f.callers.requireSame(t, issueTarget{f.rig.Issue.Key, at, at, requests})
	}
	requireSame(
		addressedRequest{"another session of the project", http.StatusForbidden, forbidden,
			submit(testserver.PeopleSession(t, tour, f.rig.Issue, "session-without-the-right"), f.submission)},
		addressedRequest{"another project's daemon", http.StatusForbidden, forbidden,
			submit(testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As, f.submission)},
		addressedRequest{"a person", http.StatusForbidden, forbidden, submit(f.callers.person, f.submission)},
		addressedRequest{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), submit(testserver.TourCaller{}, f.submission)},
		addressedRequest{"the worker, with a body past the limit", http.StatusRequestEntityTooLarge, apicode.CapExceededTooLarge.Name(), submit(f.worker, oversized)},
	)
	const person = "worker@example.com"
	worker := callerOfALimitedMember(t, tour, f.worker.Token, person, project, project)
	requireSame(addressedRequest{"the worker", http.StatusOK, "", submit(worker, f.submission)})
	deps := *api.ServerDepsForTest(f.rig.Served)
	apitest.AccessWrite(t, f.rig.Database, "take "+person+" off "+project+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	testserver.MakeProjectPrivateFor(t, f.rig.Database, deps, project, "alice")
	requireSame(addressedRequest{"the worker, whose person has lost the project", http.StatusForbidden, apicode.ProjectScope.Name(), submit(worker, f.submission)})
	if stored := apitest.CountRows(t, f.rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, f.rig.Issue.Key); stored != 1 {
		t.Errorf("the requests left %d receipts, want the one that the worker had before them", stored)
	}
}

func TestACorrectedReportCountsOnceAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			callers := newIssueCallers(rig.RouteTour, rig.Daemon)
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
			newest := rig.Serve(callers.send(t, http.MethodGet, http.MethodGet, worker, nil, "")(core.InternalPrefix + reports + "/latest"))
			if read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the newest report", newest, http.StatusOK)).ID; read != receipt {
				t.Errorf("latest answered the receipt %s of a run whose newest report is the correction %s", read, receipt)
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
	callers := newIssueCallers(rig.RouteTour, rig.Daemon)
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-reporting-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	submit := func(caller testserver.TourCaller, key string) func(string) *http.Request {
		return callers.send(t, http.MethodPut, http.MethodPost, caller, submission, key)
	}
	at := "/runs/" + attempt + "/reports"
	before := rig.Snapshot(t)
	type reportCounts struct{ receipts, events int64 }
	storedReports := func() reportCounts {
		t.Helper()
		return reportCounts{
			receipts: apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, rig.Issue.Key),
			events:   apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, rig.Issue.Key),
		}
	}
	beforeReports := storedReports()
	callers.requireSame(t,
		issueTarget{rig.Issue.Key, at, at, []addressedRequest{
			{"the worker without a key", http.StatusBadRequest, apicode.KeyInvalid.Name(), submit(worker, "")},
		}},
		issueTarget{missingIssueBeside(rig.Issue.Key), at, at, []addressedRequest{
			{"the worker, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), submit(worker, uuid.NewString())},
		}},
	)
	if after := rig.Snapshot(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused reports changed the workflow: before %+v, after %+v", before, after)
	}
	if after := storedReports(); after != beforeReports {
		t.Fatalf("refused reports changed stored receipts or accepted events: before %+v, after %+v", beforeReports, after)
	}
	callers.requireSame(t, issueTarget{rig.Issue.Key, at, at, []addressedRequest{
		{"the worker, reporting on the bound run, and its repeat", http.StatusOK, "", submit(worker, uuid.NewString())},
	}})
	if after := storedReports(); after.receipts != beforeReports.receipts+1 || after.events != beforeReports.events+1 {
		t.Fatalf("the bound report and its repeat should add one receipt and event: before %+v, after %+v", beforeReports, after)
	}

	countReceipts := func(t *testing.T) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, rig.Issue.Key)
	}

	t.Run("missing attempt", func(t *testing.T) {
		missing := uuid.NewString()
		path := "/issues/" + rig.Issue.Key + "/runs/" + missing + "/reports"
		publicKey, internalKey := uuid.NewString(), uuid.NewString()
		public := rig.Serve(submit(worker, publicKey)("/api/v2" + path))
		internal := rig.Serve(submit(worker, internalKey)(core.InternalPrefix + path))
		t.Run("public", func(t *testing.T) {
			apitest.RequireRefused(t, public, http.StatusNotFound, apicode.RunReportMissing.Name(), missing)
		})
		t.Run("internal", func(t *testing.T) {
			apitest.RequireRefused(t, internal, http.StatusNotFound, apicode.RunReportMissing.Name(), missing)
		})
		if internal.Body.String() != public.Body.String() || internal.Header().Get("Content-Type") != public.Header().Get("Content-Type") {
			t.Errorf("the internal refusal %s differs from the public refusal %s", internal.Body.String(), public.Body.String())
		}
		if got := countReceipts(t); got != 1 {
			t.Errorf("the refused reports left %d receipts, want the one accepted report", got)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key in ($1, $2)`, publicKey, internalKey); got != 0 {
			t.Errorf("the refused reports left %d request keys, want none", got)
		}
	})
}

// TestAReportRefusedBetweenTheLookUpAndTheClaimOfItsRepeatKeepsThatRefusal sends one report twice under one key. The
// repeat finds no decision, and Dispatch refuses the first before the repeat has read the key that both
// claim. Dispatch's own triggers look for the refusal in that claim, so a trigger of this database alone
// holds the repeat right before them in one case and right after them in the other. PostgreSQL fires the
// triggers of a table in the order of their names, so the name alone decides which case it is.
func TestAReportRefusedBetweenTheLookUpAndTheClaimOfItsRepeatKeepsThatRefusal(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, trigger string }{{"before the claim looks", "a_hold"}, {"after the claim looked", "z_hold"}} {
		for _, order := range reportPairs {
			t.Run(held.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				f := newReportedRun(t)
				submit, reports := f.unfoundedCorrection(t)
				repeated, release := f.serveHeld(t, held.trigger, "request_keys", submit(order.other+reports))
				refused := f.rig.Serve(submit(order.first + reports))
				release()
				requireStoredRefusal(t, testwait.Receive(t, "the repeat's answer", repeated), refused)
			})
		}
	}
}

// TestARepeatThatFindsItsReportRunningKeepsTheRefusalThatFollows is the same for a repeat that comes while
// the first still runs, and the first ends right before the repeat reads the key.
func TestARepeatThatFindsItsReportRunningKeepsTheRefusalThatFollows(t *testing.T) {
	t.Parallel()
	for _, order := range reportPairs {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			readsItsKey := &apitest.HoldConversationStatement{Prefix: "\n\t\t\twith released as (\n\t\t\t\tdelete from request_keys"}
			f := reportOn(t, testserver.NewTaskWorkflowRigTracing(t, readsItsKey))
			submit, reports := f.unfoundedCorrection(t)
			answered, release := f.serveHeld(t, "a_hold", "workflow_run_report_refusals", submit(order.first+reports))
			var refused *httptest.ResponseRecorder
			endTheFirst := func() {
				release()
				refused = testwait.Receive(t, "the first answer", answered)
			}
			readsItsKey.Before.Store(&endTheFirst)
			repeat := f.rig.Serve(submit(order.other + reports))
			if refused == nil {
				t.Fatalf("the repeat answered %d %s and did not read its key", repeat.Code, repeat.Body.String())
			}
			requireStoredRefusal(t, repeat, refused)
		})
	}
}

var reportPairs = append([]struct{ name, first, other string }{
	{"the public address twice", "/api/v2", "/api/v2"},
	{"the internal address twice", core.InternalPrefix, core.InternalPrefix},
}, reportOrders...)

func (f reportedRun) unfoundedCorrection(t *testing.T) (submit func(string) *http.Request, reports string) {
	t.Helper()
	correction := f.submission
	correction.AfterReceipt, correction.Facts.Summary = f.receipt.ID, "A correction of a report that nobody returned"
	return f.callers.send(t, http.MethodPut, http.MethodPost, f.worker, correction, uuid.NewString()),
		"/issues/" + f.rig.Issue.Key + "/runs/" + f.attempt + "/reports"
}

func requireStoredRefusal(t *testing.T, repeat, refused *httptest.ResponseRecorder) {
	t.Helper()
	apitest.RequireRefused(t, refused, http.StatusConflict, apicode.RunReportConflict.Name())
	if repeat.Code != refused.Code || !apitest.Replayed(repeat) || repeat.Body.String() != refused.Body.String() {
		t.Errorf("the repeat answered %d %s (replayed: %t), want the stored refusal: %d %s",
			repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), refused.Code, refused.Body.String())
	}
}

func (f reportedRun) serveHeld(t *testing.T, trigger, table string, request *http.Request) (answered chan *httptest.ResponseRecorder, release func()) {
	t.Helper()
	release = holdTriggerLock(t, f.rig.Database, 2)
	apitest.SeedExec(t, f.rig.Database, "hold the next insert into "+table, `
		create sequence inserts_held;
		grant usage on sequence inserts_held to public;
		create function hold_an_insert() returns trigger language plpgsql as $$
		begin
			if nextval('inserts_held') = 1 then
				perform pg_advisory_xact_lock(7307, 2);
			end if;
			return new;
		end $$;
		create trigger `+trigger+` before insert on `+table+` for each row execute function hold_an_insert()`)
	answered = make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- f.rig.Serve(request) }()
	apitest.WaitForLockWait(t, f.rig.Database, "%insert into "+table+"%", answered)
	return answered, release
}

func TestARepeatSentAfterTheLossOfTheProjectHoldsNothingOfTheStoredDecision(t *testing.T) {
	t.Parallel()
	for _, pair := range reportPairs {
		t.Run(pair.name, func(t *testing.T) {
			t.Parallel()
			f := newReportedRun(t)
			project, deps := core.LegionProjectOfForTest(f.rig.Issue.Key), *api.ServerDepsForTest(f.rig.Served)
			type repeat struct {
				what, stored, code string
				request            *http.Request
				status             int
			}
			var repeats []repeat
			for _, token := range []struct {
				name, person, code string
				status             int
				listed             []string
			}{
				{"a token that names no project", "untied@example.com", apicode.IssueNotFound.Name(), http.StatusNotFound, nil},
				{"a token that names the project", "tied@example.com", apicode.ProjectScope.Name(), http.StatusForbidden, []string{project}},
			} {
				f := f
				f.worker = callerOfALimitedMember(t, f.rig.RouteTour, f.worker.Token, token.person, project, token.listed...)
				correct, reports := f.unfoundedCorrection(t)
				refused := f.rig.Serve(correct(pair.first + reports))
				apitest.RequireRefused(t, refused, http.StatusConflict, apicode.RunReportConflict.Name())
				_, reason := testserver.RefusalOf(t, refused)
				submit := f.callers.send(t, http.MethodPut, http.MethodPost, f.worker, f.submission, uuid.NewString())
				apitest.WantStatus(t, "a report with "+token.name, f.rig.Serve(submit(pair.first+reports)), http.StatusOK)
				repeats = append(repeats,
					repeat{"a refused report with " + token.name, reason, token.code, correct(pair.other + reports), token.status},
					repeat{"an accepted report with " + token.name, f.receipt.ID, token.code, submit(pair.other + reports), token.status})
				apitest.AccessWrite(t, f.rig.Database, "take "+token.person+" off "+project+"'s access list", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, token.person, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
			}
			testserver.MakeProjectPrivateFor(t, f.rig.Database, deps, project, "alice")
			for _, sent := range repeats {
				answer := f.rig.Serve(sent.request)
				apitest.RequireRefused(t, answer, sent.status, sent.code)
				if apitest.Replayed(answer) || sent.stored == "" || strings.Contains(answer.Body.String(), sent.stored) {
					t.Errorf("the repeat of %s answered %s, want nothing of what is stored: %q", sent.what, answer.Body, sent.stored)
				}
			}
		})
	}
}

func TestAStoredRefusalLeavesItsOwnStepOutOfItsInvocation(t *testing.T) {
	t.Parallel()
	for _, pair := range reportPairs {
		t.Run(pair.name, func(t *testing.T) {
			t.Parallel()
			f := newReportedRun(t)
			submit, reports := f.unfoundedCorrection(t)
			invocation := uuid.NewString()
			asStep := func(address string) *httptest.ResponseRecorder {
				request := submit(address + reports)
				request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
				request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
				return f.rig.Serve(request)
			}
			refused, repeat := asStep(pair.first), asStep(pair.other)
			requireStoredRefusal(t, repeat, refused)
			if !strings.Contains(refused.Body.String(), `"invocation_steps":[]`) {
				t.Errorf("the first refusal answered %s, want the steps of its invocation, without its own", refused.Body.String())
			}
		})
	}
}

func TestAReceiptReadsTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newReportedRun(t)
	get := f.reader(t)
	of := func(run, receipt string) string { return "/runs/" + run + "/reports/" + receipt }
	at, absent := of(f.attempt, f.receipt.ID), uuid.NewString()
	hidden, stranger := f.hiddenIssue(t)
	f.callers.requireSame(t,
		issueTarget{f.rig.Issue.Key, at, at, append(f.readers(t), addressedRequest{
			"a query key that the row does not declare", http.StatusBadRequest, apicode.QueryKeyUnknown.Name(), func(path string) *http.Request {
				return get(f.worker)(path + "?launch=1")
			},
		})},
		issueTarget{f.rig.Issue.Key, of(f.attempt, absent), of(f.attempt, absent), []addressedRequest{
			{"the worker, of a receipt that does not exist", http.StatusNotFound, apicode.RunReportMissing.Name(), get(f.worker)},
		}},
		issueTarget{f.rig.Issue.Key, of(f.attempt, "newest"), of(f.attempt, "newest"), []addressedRequest{
			{"the worker, of a receipt that is no UUID", http.StatusBadRequest, apicode.RunReportInput.Name(), get(f.worker)},
		}},
		issueTarget{hidden, at, at, []addressedRequest{
			{"a worker, of a hidden issue", http.StatusNotFound, apicode.IssueNotFound.Name(), get(f.worker)},
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(stranger)},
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
	hidden, stranger := f.hiddenIssue(t)
	f.callers.requireSame(t,
		issueTarget{f.rig.Issue.Key, newest(f.attempt), latest(f.attempt), f.readers(t)},
		issueTarget{f.rig.Issue.Key, newest("x"), latest("x"), []addressedRequest{
			{"the worker, of a run that is no UUID", http.StatusBadRequest, apicode.RunReportInput.Name(), get(f.worker)},
		}},
		issueTarget{hidden, newest(f.attempt), latest(f.attempt), []addressedRequest{
			{"a person who does not see the issue", http.StatusForbidden, apicode.RunReportForbidden.Name(), get(stranger)},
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
	testserver.MakeProjectPrivateFor(t, source.RouteTour.Database, *api.ServerDepsForTest(source.RouteTour.Served), teamProject, "alice")
	for _, reader := range []struct {
		name, person, session string
		status                int
		public, internal      apicode.Code
	}{
		{"a member who is not on the list of the team's project", unlisted, "agent-of-an-unlisted-person", http.StatusForbidden, apicode.RunReportForbidden, apicode.RunReportForbidden},
		{"a restricted member who is on that list and does not see the issue", restricted, "agent-of-a-restricted-member", http.StatusForbidden, apicode.RestrictedMember, apicode.RestrictedMember},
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

type reportedRun struct {
	rig                 testserver.TaskWorkflowRig
	callers             issueCallers
	worker              testserver.TourCaller
	attempt, unreported string
	submission          report.Submission
	receipt             report.Receipt
}

func newReportedRun(t *testing.T) reportedRun {
	t.Helper()
	return reportOn(t, testserver.NewTaskWorkflowRig(t))
}

func reportOn(t *testing.T, rig testserver.TaskWorkflowRig) reportedRun {
	t.Helper()
	rig.SetPlan(t, map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "implementer"})
	team := uuid.NewString()
	f := reportedRun{rig: rig, callers: newIssueCallers(rig.RouteTour, rig.Daemon), worker: rig.Worker(t, "session-reporting-worker")}
	f.attempt, f.unreported = rig.Take(t, "one", team), rig.Take(t, "two", team)
	f.submission = report.Submission{Launch: 1, BindingID: rig.Confirm(t, f.attempt, team, f.worker),
		Facts: report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	f.receipt = apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the work",
		rig.Submit(t, f.attempt, f.submission.BindingID, f.worker, f.submission.Facts), http.StatusOK))
	return f
}

func (f reportedRun) reader(t *testing.T) func(testserver.TourCaller) func(string) *http.Request {
	return func(caller testserver.TourCaller) func(string) *http.Request {
		return f.callers.send(t, http.MethodGet, http.MethodGet, caller, nil, "")
	}
}

func (f reportedRun) readers(t *testing.T) []addressedRequest {
	t.Helper()
	tour, get, forbidden := f.rig.RouteTour, f.reader(t), apicode.RunReportForbidden.Name()
	return []addressedRequest{
		{"the worker", http.StatusOK, "", get(f.worker)},
		{"the issue's daemon", http.StatusOK, "", get(f.callers.daemon)},
		{"another project's daemon", http.StatusForbidden, forbidden, get(testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As)},
		{"a person", http.StatusForbidden, forbidden, get(f.callers.person)},
		{"a session that is not the receipt's worker", http.StatusForbidden, forbidden, get(testserver.PeopleSession(t, tour, f.rig.Issue, "session-without-the-right"))},
		{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), get(testserver.TourCaller{})},
	}
}

func (f reportedRun) hiddenIssue(t *testing.T) (key string, stranger testserver.TourCaller) {
	t.Helper()
	key = f.rig.RouteTour.Issue(t).Key
	testserver.MakeProjectPrivateFor(t, f.rig.RouteTour.Database, *api.ServerDepsForTest(f.rig.RouteTour.Served), core.LegionProjectOfForTest(key), "alice")
	return key, testserver.TourPerson("mallory")
}
