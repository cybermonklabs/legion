//go:build testhooks

package issuestate_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sameCloseRecord(again, first *httptest.ResponseRecorder) bool {
	return again.Code == first.Code && bytes.Equal(again.Body.Bytes(), first.Body.Bytes())
}

func TestAVerifiedCloseByTheDaemonClosesAProtectedMergeWithPassingChecksOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLA")
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.PassStands(t, "k1", model.PassStandsYes)
	request := uuid.NewString()
	expected := rig.Revision(t)
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	(*api.ServerResultsPrefetchedForTest(rig.Served)) = func() {
		arrived <- struct{}{}
		<-release
	}
	replies := make(chan *httptest.ResponseRecorder, 2)
	func() {
		defer close(release)
		for range 2 {
			go func() { replies <- rig.Close(t, rig.Daemon, request, expected) }()
		}
		for range 2 {
			testwait.Receive(t, "a concurrent close to finish the preliminary request lookup", arrived)
		}
	}()
	first := testwait.Receive(t, "the first close response", replies)
	second := testwait.Receive(t, "the second close response", replies)
	(*api.ServerResultsPrefetchedForTest(rig.Served)) = nil
	answer := testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
	if !sameCloseRecord(second, first) || rig.CloseRecords(t) != 1 {
		t.Fatalf("concurrent closes answered %d %s and %d %s, want the same response and one record", first.Code, first.Body, second.Code, second.Body)
	}
	if status := rig.Status(t); status != "done" {
		t.Fatalf("after the close %s is %s, want done", rig.Issue, status)
	}
	if revision := rig.Revision(t); answer.Revision != int64(revision) || answer.ExpectedRevision != int64(expected) || answer.Issue != rig.Issue ||
		answer.RequestID != request || answer.Actor.ID != core.LegionDaemonSessionPrefixForTest+rig.Project {
		t.Fatalf("the close answered %+v, want the issue, the request, the revision %d after it and the daemon as actor", answer, revision)
	}
	if closed := rig.Events(t, "issue.closed"); closed != 1 {
		t.Fatalf("%s holds %d issue.closed events, want 1", rig.Issue, closed)
	}

	t.Run("the issue.closed event names the verified close", func(t *testing.T) {
		mark := rig.ClosedMark(t)
		if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request ||
			mark.Actor.ID != answer.Actor.ID {
			t.Fatalf("the issue.closed marks %+v, want verified by request %s of %s", mark, request, answer.Actor.ID)
		}
	})

	t.Run("the same request_id answers the first answer and writes nothing", func(t *testing.T) {
		before := rig.EventsBesideReceipts(t)
		again := rig.Close(t, rig.Daemon, request, expected)
		if again.Code != http.StatusOK || !sameCloseRecord(again, first) {
			t.Fatalf("the repeated close answered %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
		if after := rig.EventsBesideReceipts(t); after != before || rig.Events(t, "issue.closed") != 1 {
			t.Fatalf("the repeated close moved the event log from %d to %d", before, after)
		}
	})

	t.Run("a lost reply's retry after the revision moved answers the first answer", func(t *testing.T) {
		comment := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": "After the close."}, "alice")
		if comment.Code != http.StatusCreated {
			t.Fatalf("comment on the closed issue: %d %s", comment.Code, comment.Body.String())
		}
		if moved := rig.Revision(t); int64(moved) == answer.Revision {
			t.Fatalf("the comment left %s at revision %d", rig.Issue, moved)
		}
		if again := rig.Close(t, rig.Daemon, request, expected); again.Code != http.StatusOK || !sameCloseRecord(again, first) {
			t.Fatalf("the retry answered %s, want the first answer %s", again.Body.String(), first.Body.String())
		}
	})

	t.Run("a new request_id on the closed issue is answered already_closed and recorded", func(t *testing.T) {
		before, records := rig.EventsBesideReceipts(t), rig.CloseRecords(t)
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), issuekit.CloseOutcomeAlreadyClosedForTest)
		if after := rig.EventsBesideReceipts(t); after != before || rig.CloseRecords(t) != records+1 {
			t.Fatalf("closing a closed issue moved the event log from %d to %d and the records from %d to %d", before, after, records, rig.CloseRecords(t))
		}
	})

	t.Run("the close state names the verified close and its newest request", func(t *testing.T) {
		state := rig.CloseState(t, testserver.TourPerson("alice"))
		if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseVerified || len(state.Blockers) != 0 ||
			state.Request == nil || state.Request.Outcome != issuekit.CloseOutcomeAlreadyClosedForTest {
			t.Fatalf("the close state is %+v, want closed, verified, no blocker and the already_closed request", state)
		}
	})
}

func TestAVerifiedCloseRefusesACallerThatIsNeitherTheDaemonNorAPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLC")
	rig.ProtectedMerge(t, 70)
	agent := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(agent.Jkt)
	answer.Projects, answer.Session = []string{rig.Project}, "session-close-agent"
	rig.BrokerSays("a-close-agent-token", answer)
	before := rig.EventsBesideReceipts(t)
	for _, tc := range []struct {
		name   string
		caller testserver.TourCaller
	}{
		{name: "an agent's session", caller: testserver.TourCaller{Token: "a-close-agent-token", Broker: agent}},
		{name: "a person's token without the person scope", caller: testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testserver.WantCloseError(t, rig.Close(t, tc.caller, uuid.NewString(), rig.Revision(t)), apicode.CloseCallerForbidden)
			if rig.Status(t) == "done" || rig.EventsBesideReceipts(t) != before || rig.CloseRecords(t) != 0 {
				t.Fatalf("the refused close wrote: status %s, records %d", rig.Status(t), rig.CloseRecords(t))
			}
		})
	}
	testserver.WantClosed(t, rig.Close(t, testserver.TourPerson("alice"), uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

func TestAVerifiedCloseRecordsThePersonAndTheTokenThatActed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		byToken       bool
	}{
		{name: "a token with the person scope", project: "VCPT", byToken: true},
		{name: "the signed-in person", project: "VCPU"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			rig.ProtectedMerge(t, 70)
			caller := testserver.TourPerson("alice")
			var act *model.ActorAct
			if tc.byToken {
				token := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
				caller = testserver.TourBearer(token)
				act = &model.ActorAct{TokenID: apitest.PersonalTokenID(t, rig.Database, token), TokenName: "probe", Scopes: []string{model.ScopePerson}}
			}
			request := uuid.NewString()
			record := testserver.WantClosed(t, rig.Close(t, caller, request, rig.Revision(t)), core.CloseOutcomeClosedForTest)
			if want := (core.IssueCloseActorForTest{Kind: "user", ID: "alice"}); record.Actor != want || rig.Status(t) != "done" {
				t.Fatalf("the close answered actor %+v and left the issue %s, want %+v and done", record.Actor, rig.Status(t), want)
			}
			mark := rig.ClosedMark(t)
			if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
				t.Fatalf("the issue.closed marks %+v, want verified by request %s", mark, request)
			}
			if mark.Actor.Kind != "user" || mark.Actor.ID != "alice" || !reflect.DeepEqual(mark.Actor.Act, act) {
				t.Fatalf("the issue.closed names %s %s with act %+v, want user alice with act %+v", mark.Actor.Kind, mark.Actor.ID, mark.Actor.Act, act)
			}
		})
	}
}

func TestACloseRefusesAPersonsTokenAsItRefusesTheSignedInPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, reason string
		child                 bool
		code                  apicode.Code
	}{
		{name: "an issue that may not close", project: "VCPR", code: apicode.CloseDeliveryMissing},
		{name: "a close with a reason of an issue with an open child", project: "VCPS", reason: "Cancel the unfinished work.", child: true, code: apicode.CloseChildOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			if tc.child {
				apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "An open child\n")
			}
			refusal := func(caller testserver.TourCaller) map[string]any {
				t.Helper()
				body := map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)}
				if tc.reason != "" {
					body["reason"] = tc.reason
				}
				response := rig.CloseWith(t, caller, body)
				answer := apitest.DecodeBody[map[string]any](t, response)
				if response.Code != tc.code.Status() || answer["code"] != tc.code.Name() {
					t.Fatalf("the close answered %d %s, want %d %s", response.Code, response.Body.String(), tc.code.Status(), tc.code.Name())
				}
				delete(answer, "request_id")
				delete(answer, "answered_at")
				return answer
			}
			person := refusal(testserver.TourPerson("alice"))
			token := refusal(testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)))
			if !reflect.DeepEqual(token, person) {
				t.Fatalf("the token was refused with %v, want the signed-in person's %v", token, person)
			}
			if status, closed := rig.Status(t), rig.Events(t, "issue.closed"); status == "done" || closed != 0 {
				t.Fatalf("after the refused closes the issue is %s with %d issue.closed events, want it open and none", status, closed)
			}
		})
	}
}

func closeCheckResultRows(t *testing.T, rig testserver.CloseRig) (string, int) {
	t.Helper()
	var rows string
	var failed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `with recorded as (select * from check_results where issue_key = $1 or check_issue_key = $1)
		select jsonb_build_object(
			'results', coalesce((select jsonb_agg(to_jsonb(r) order by r.id::text) from recorded r), '[]'::jsonb),
			'retractions', coalesce((select jsonb_agg(to_jsonb(x) order by x.result_id::text) from check_result_retractions x
				where x.result_id::text in (select id::text from recorded)), '[]'::jsonb),
			'supersessions', coalesce((select jsonb_agg(to_jsonb(s) order by s.later_result_id::text) from check_result_supersessions s
				where s.later_result_id::text in (select id::text from recorded) or s.earlier_result_id::text in (select id::text from recorded)), '[]'::jsonb)
		)::text, (select count(*) from recorded where verdict = 'fail')`, rig.Issue).Scan(&rows, &failed); err != nil {
		t.Fatalf("read the check results of %s: %v", rig.Issue, err)
	}
	return rows, failed
}

// A person can close an issue whose check never passed: with a reason the close is a cancellation,
// also for an issue with no parent, whose ordinary done is refused for its checks and whose
// verified close is refused for its failed check. The cancellation keeps every check result, and a
// repeat of its request returns the first close record. A session that is not the parent's
// architect, the project daemon, a person's pod token and a personal token without the person
// scope may not send the reason.
func TestAPersonsReasonedCloseCancelsAnIssueWhoseCheckNeverPassed(t *testing.T) {
	t.Parallel()
	const reason = "The work ended; its failed check will not pass."
	for _, tc := range []struct {
		name, project string
		parent, token bool
	}{
		{name: "the signed-in person, an issue with no parent", project: "VCRA"},
		{name: "a personal token, an issue with no parent", project: "VCRB", token: true},
		{name: "the signed-in person, an issue with a parent", project: "VCRE", parent: true},
		{name: "a personal token, an issue with a parent", project: "VCRG", parent: true, token: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			if tc.parent {
				parent := testserver.CreateProjectIssue(t, rig.Handler, rig.Project, "The parent of the closing issue", "A parent spec\n")
				apitest.WantStatus(t, "give the issue a parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
					map[string]any{"parent": parent}, "alice"), http.StatusOK)
			}
			rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "k1", "fail", apitest.HeadCommit)
			caller := testserver.TourPerson("alice")
			if tc.token {
				caller = testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
			}
			if !tc.parent {
				testserver.WantCloseError(t, closeCheckPatch(t, rig.Handler, rig.Issue, "done"), apicode.IssueChecksNotPassing)
			}
			testserver.WantCloseRefused(t, rig.Close(t, caller, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed)

			agent := testserver.NewBrokerCaller(t)
			answer := apitest.LiveNamedToken(agent.Jkt)
			answer.Projects, answer.Session = []string{rig.Project}, "session-not-the-parents-architect"
			rig.BrokerSays("a-reasoned-close-agent-token", answer)
			pod := apitest.PersonScopedTokenAnswer(agent.Jkt)
			pod.PersonPod = true
			rig.BrokerSays("a-reasoned-close-pod-token", pod)
			records := rig.CloseRecords(t)
			for _, refused := range []struct {
				name   string
				caller testserver.TourCaller
			}{
				{name: "a session that is not the parent's architect", caller: testserver.TourCaller{Token: "a-reasoned-close-agent-token", Broker: agent}},
				{name: "the project daemon", caller: rig.Daemon},
				{name: "a person's pod token", caller: testserver.TourCaller{Token: "a-reasoned-close-pod-token", Broker: agent}},
				{name: "a personal token without the person scope", caller: testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database))},
			} {
				body := map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t), "reason": reason}
				response := rig.CloseWith(t, refused.caller, body)
				if got := apitest.DecodeBody[core.ErrorBodyForTest](t, response); response.Code != http.StatusForbidden || got.Code != apicode.CloseCallerForbidden.Name() {
					t.Fatalf("the reasoned close by %s answered %d %s, want 403 %s", refused.name, response.Code, response.Body.String(), apicode.CloseCallerForbidden.Name())
				}
			}
			if rig.Status(t) == "done" || rig.CloseRecords(t) != records {
				t.Fatalf("the refused reasoned closes left %s %s with %d close records, want it open with %d", rig.Issue, rig.Status(t), rig.CloseRecords(t), records)
			}

			results, failed := closeCheckResultRows(t, rig)
			if failed == 0 {
				t.Fatalf("before the reasoned close %s holds no failed check result: %s", rig.Issue, results)
			}
			request, expected := uuid.NewString(), rig.Revision(t)
			record := testserver.WantClosed(t, rig.CloseWith(t, caller, map[string]any{"request_id": request, "expected_revision": expected, "reason": reason}),
				core.CloseOutcomeClosedForTest)
			if want := (core.IssueCloseActorForTest{Kind: "user", ID: "alice"}); record.Actor != want || record.RequestID != request ||
				record.ExpectedRevision != int64(expected) || record.Reason != reason {
				t.Fatalf("the reasoned close answered %+v, want actor %+v, request %s at revision %d and reason %q", record, want, request, expected, reason)
			}
			if status := rig.Status(t); status != "done" {
				t.Fatalf("after the reasoned close %s is %s, want done", rig.Issue, status)
			}
			mark := rig.ClosedMark(t)
			if mark == nil || mark.Disposition != model.IssueCloseCancelled || mark.RequestID == nil || *mark.RequestID != request || mark.Reason != reason ||
				mark.Actor.Kind != "user" || mark.Actor.ID != "alice" {
				t.Fatalf("the issue.closed marks %+v, want cancelled by alice under request %s with reason %q", mark, request, reason)
			}
			state := rig.CloseState(t, testserver.TourPerson("alice"))
			if state.Disposition == nil || *state.Disposition != model.IssueCloseCancelled || state.CloseRequestID == nil || *state.CloseRequestID != request ||
				state.Request == nil || state.Request.Reason != reason {
				t.Fatalf("the close state is %+v, want the cancellation, its request %s and its close record with reason %q", state, request, reason)
			}
			if after, _ := closeCheckResultRows(t, rig); after != results {
				t.Fatalf("the reasoned close changed the check results of %s:\nbefore %s\nafter  %s", rig.Issue, results, after)
			}
			again := testserver.WantClosed(t, rig.CloseWith(t, caller, map[string]any{"request_id": request, "expected_revision": expected, "reason": reason}),
				core.CloseOutcomeClosedForTest)
			if again.RequestID != request || again.Reason != reason || !again.AnsweredAt.Equal(record.AnsweredAt) {
				t.Fatalf("the repeated reasoned close answered %+v, want the first close record %+v", again, record)
			}
			testserver.WantCloseError(t, rig.CloseWith(t, caller, map[string]any{"request_id": request, "expected_revision": expected, "reason": "A different reason."}),
				apicode.CloseRequestReused)
			if closed, stored := rig.Events(t, "issue.closed"), rig.CloseRecords(t); closed != 1 || stored != records+1 {
				t.Fatalf("after the repeats %s has %d issue.closed events and %d close records, want 1 and %d", rig.Issue, closed, stored, records+1)
			}
		})
	}
}

// A person's reason cancels unfinished work but does not pass over an open direct child: the close
// is refused 409 CLOSE_CHILD_OPEN, for the signed-in person and for a personal token alike.
func TestAPersonsReasonedCloseIsRefusedWhileADirectChildIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		token         bool
	}{
		{name: "the signed-in person", project: "VCRH"},
		{name: "a personal token", project: "VCRK", token: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "k1", "fail", apitest.HeadCommit)
			child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "An open child\n")
			caller := testserver.TourPerson("alice")
			if tc.token {
				caller = testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
			}
			testserver.WantCloseRefused(t, rig.CloseWith(t, caller, map[string]any{
				"request_id": uuid.NewString(), "expected_revision": rig.Revision(t), "reason": "The work ended; its failed check will not pass.",
			}), apicode.CloseChildOpen, child.Key)
			if status, closed := rig.Status(t), rig.Events(t, "issue.closed"); status == "done" || closed != 0 {
				t.Fatalf("after the refused close %s is %s with %d issue.closed events, want it open and none", rig.Issue, status, closed)
			}
		})
	}
}

// A person's reason does not make a close that nothing blocks a cancellation: the issue closes
// verified, as it does without a reason, and the issue.closed holds no reason.
func TestAPersonsReasonedCloseThatNothingBlocksClosesVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		token         bool
	}{
		{name: "the signed-in person", project: "VCRM"},
		{name: "a personal token", project: "VCRN", token: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			rig.ProtectedMerge(t, 70)
			caller := testserver.TourPerson("alice")
			if tc.token {
				caller = testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
			}
			request := uuid.NewString()
			testserver.WantClosed(t, rig.CloseWith(t, caller, map[string]any{
				"request_id": request, "expected_revision": rig.Revision(t), "reason": "The work is finished.",
			}), core.CloseOutcomeClosedForTest)
			if status := rig.Status(t); status != "done" {
				t.Fatalf("after the reasoned close %s is %s, want done", rig.Issue, status)
			}
			mark := rig.ClosedMark(t)
			if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request || mark.Reason != "" {
				t.Fatalf("the issue.closed marks %+v, want verified under request %s with no reason", mark, request)
			}
		})
	}
}

func TestATokensRepeatOfARefusedCloseNamesOnlyWhatTheTokenMayRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, private, told string
		code                apicode.Code
		block               func(t *testing.T, rig testserver.CloseRig, private string) string
	}{
		{
			name: "an open child of a private project", private: "VCPX", told: "at least one child of another project is not done", code: apicode.CloseChildOpen,
			block: func(t *testing.T, rig testserver.CloseRig, private string) string {
				t.Helper()
				return apitest.CreateChildIssue(t, rig.Handler, private, rig.Issue, "A child of a private project\n").Key
			},
		},
		{
			name: "a joining pull request of a private project", private: "VCPY", told: "at least one joining pull request it cannot name", code: apicode.CloseDeliveryMissing,
			block: func(t *testing.T, rig testserver.CloseRig, private string) string {
				t.Helper()
				joiner := apitest.IssueOfProject(t, rig.Handler, private, "The joiner's issue", apitest.AfterMergeChecks)
				apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, &joiner, true)
				return apitest.CloseRepo + "#1360"
			},
		},
	} {
		for _, at := range []struct {
			name, project string
			underLock     bool
		}{
			{name: "stored before the token asks", project: "VCPE"},
			{name: "stored after the token's first lookup", project: "VCPF", underLock: true},
		} {
			t.Run(tc.name+" "+at.name, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCloseRig(t, at.project)
				rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
				apitest.WantStatus(t, "create the private project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects",
					map[string]string{"key": tc.private, "name": "Private"}, "alice"), http.StatusCreated)
				hidden := tc.block(t, rig, tc.private)
				apitest.SeedExec(t, rig.Database, "make the project private", `update projects set visibility = 'private' where key = $1`, tc.private)
				person := testserver.TourPerson("alice")
				token := testserver.TourBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
				request, revision := uuid.NewString(), rig.Revision(t)

				var first, repeat *httptest.ResponseRecorder
				if at.underLock {
					pauses, arrived, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
					pauses <- struct{}{}
					(*api.ServerResultsPrefetchedForTest(rig.Served)) = func() {
						select {
						case <-pauses:
							arrived <- struct{}{}
							<-release
						default:
						}
					}
					replies := make(chan *httptest.ResponseRecorder, 1)
					func() {
						defer close(release)
						go func() { replies <- rig.Close(t, token, request, revision) }()
						testwait.Receive(t, "the token's close to pass its first lookup", arrived)
						first = rig.Close(t, person, request, revision)
					}()
					repeat = testwait.Receive(t, "the token's close response", replies)
				} else {
					first = rig.Close(t, person, request, revision)
					repeat = rig.Close(t, token, request, revision)
				}

				stored := testserver.WantCloseRefused(t, first, tc.code, hidden)
				answer := testserver.WantCloseRefused(t, repeat, tc.code, tc.told)
				if body := repeat.Body.String(); strings.Contains(body, hidden) || strings.Contains(body, tc.private) {
					t.Fatalf("the token's repeat answered %s, which names %s of the private project %s", body, hidden, tc.private)
				}
				if answer.RequestID != request || !answer.AnsweredAt.Equal(stored.AnsweredAt) || rig.CloseRecords(t) != 1 {
					t.Fatalf("the token's repeat answered %+v beside %d records, want the one record %+v", answer, rig.CloseRecords(t), stored)
				}

				deps := api.ServerDepsForTest(rig.Served)
				testserver.SeedMember(t, rig.Database, *deps, "bob", "full", "")
				apitest.AccessWrite(t, rig.Database, "give the private project to bob", func(tx pgx.Tx) error {
					_, _, err := access.SetOwner(t.Context(), tx, deps.Events, tc.private, "bob", model.Actor{Kind: "user", ID: "alice"})
					return err
				})
				lost := rig.Close(t, person, request, revision)
				testserver.WantCloseRefused(t, lost, tc.code, tc.told)
				if body := lost.Body.String(); strings.Contains(body, hidden) || strings.Contains(body, tc.private) {
					t.Fatalf("the repeat of a person who lost the private project %s answered %s, which names %s", tc.private, body, hidden)
				}
			})
		}
	}
}

func TestAVerifiedCloseRecordsAStaleRevisionAndRefusesItsIdChanged(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLR")
	rig.ProtectedMerge(t, 70)
	request := "AEBD2CAD-B6EA-45C4-82A3-64B37BABEDC7"
	current := rig.Revision(t)
	testserver.WantCloseError(t, rig.Close(t, rig.Daemon, "not-a-uuid", current), apicode.CloseInput)
	first := rig.Close(t, rig.Daemon, request, current-1)
	testserver.WantCloseRefused(t, first, apicode.CloseRevisionStale, "revision is "+strconv.Itoa(current))
	if records := rig.CloseRecords(t); records != 1 || rig.Status(t) == "done" {
		t.Fatalf("the stale close left %d records and status %s, want its one record and the issue open", records, rig.Status(t))
	}
	for _, spelling := range []string{request, strings.ToLower(request)} {
		if again := rig.Close(t, rig.Daemon, spelling, current-1); !sameCloseRecord(again, first) {
			t.Fatalf("the repeated stale close answered %d %s, want its first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
	}
	if record := apitest.DecodeBody[issues.IssueCloseRefusalBodyForTest](t, first); record.RequestID != strings.ToLower(request) {
		t.Fatalf("the first answer has request_id %q, want %q", record.RequestID, strings.ToLower(request))
	}
	testserver.WantCloseError(t, rig.Close(t, rig.Daemon, request, current), apicode.CloseRequestReused)
	testserver.WantCloseError(t, rig.Close(t, testserver.TourPerson("alice"), request, current-1), apicode.CloseRequestReused)
	if records := rig.CloseRecords(t); records != 1 || rig.Status(t) == "done" {
		t.Fatalf("the changed repeats left %d records and status %s, want one record and the issue open", records, rig.Status(t))
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), current), core.CloseOutcomeClosedForTest)
}

func TestAVerifiedCloseRefusesAnOpenChildAndReplaysTheRefusal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLK")
	rig.ProtectedMerge(t, 70)
	child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
	request := uuid.NewString()
	expected := rig.Revision(t)
	first := rig.Close(t, rig.Daemon, request, expected)
	testserver.WantCloseRefused(t, first, apicode.CloseChildOpen, child.Key)
	if records := rig.CloseRecords(t); records != 1 {
		t.Fatalf("the refusal left %d records, want 1", records)
	}
	rig.PatchDone(t, child.Key)
	rig.PatchDone(t, rig.Issue)
	before := rig.EventsBesideReceipts(t)
	if again := rig.Close(t, rig.Daemon, request, expected); again.Code != http.StatusConflict || !sameCloseRecord(again, first) ||
		rig.EventsBesideReceipts(t) != before || rig.CloseRecords(t) != 1 {
		t.Fatalf("the repeated request answered %d %s, want the first refusal %s and no write", again.Code, again.Body.String(), first.Body.String())
	}
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseOrdinary || mark.RequestID != nil || mark.Actor.ID != "alice" {
		t.Fatalf("a PATCH close marks %+v, want ordinary, no request, alice", mark)
	}
	if state := rig.CloseState(t, testserver.TourPerson("alice")); state.Disposition == nil || *state.Disposition != model.IssueCloseOrdinary {
		t.Fatalf("the close state of a PATCH close is %+v, want ordinary", state)
	}
}

// The daemon's close_root asks this close and refuses nothing on its own children, so this is the one
// judge of R41: every child Dispatch shows at a status but done holds the close, whatever work a
// daemon holds for it. A child a stop parked shows backlog here; icebox and another project's child
// hold it too. The control shows a done child does not.
func TestAVerifiedCloseRefusesEachChildNotDoneInIceboxParkedOrOfAnotherProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, foreign, status string
	}{
		{name: "a child in icebox", project: "VCIA", status: "icebox"},
		{name: "a child a stop parked in backlog", project: "VCIB", status: "backlog"},
		{name: "a child of another project in icebox", project: "VCIC", foreign: "VCIX", status: "icebox"},
		{name: "control: a child done", project: "VCID", status: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			rig.ProtectedMerge(t, 70)
			childProject := rig.Project
			if tc.foreign != "" {
				if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": tc.foreign, "name": "Elsewhere"}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("create project %s: %d %s", tc.foreign, response.Code, response.Body.String())
				}
				childProject = tc.foreign
			}
			child := apitest.CreateChildIssue(t, rig.Handler, childProject, rig.Issue, "A child spec\n")
			if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": tc.status}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("move %s to %s: %d %s", child.Key, tc.status, response.Code, response.Body.String())
			}
			closed := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if tc.status == "done" {
				testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
				return
			}
			testserver.WantCloseRefused(t, closed, apicode.CloseChildOpen, child.Key)
			if status := rig.Status(t); status == "done" {
				t.Fatalf("%s after the refused close stands %s, want it open while %s is %s", rig.Issue, status, child.Key, tc.status)
			}
		})
	}
}

// TestAReopenedTreeClosesFromTheBottomUpByVerifiedClose: in a project the parent-status rule
// lists, a person's reopen of the closed C under the closed B and A moves B and A to in_progress.
// While C is open, the daemon's verified close of B is refused for C, and that of A for B, though
// A's own check already passes. C closes once its next change has merged and its check passes.
// B's close then waits for B's own check, and A's close waits for B's close. Each status write of
// B and A after the reopen is the rule's move to in_progress and then the daemon's verified close,
// and the closes come C, then B, then A.
func TestAReopenedTreeClosesFromTheBottomUpByVerifiedClose(t *testing.T) {
	t.Parallel()
	leaf := testserver.NewRuledCloseRig(t, "VCLTU")
	middle, root := leaf, leaf
	file := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": leaf.Project, "title": title, "spec": "A spec\n", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		created := apitest.DispatchRequest(t, leaf.Handler, http.MethodPost, "/api/v1/issues", body, "alice")
		return apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create "+title, created, http.StatusCreated)).Key
	}
	root.Issue = file("A: the root", "")
	middle.Issue = file("B: the middle", root.Issue)
	apitest.WantStatus(t, "put C under B", apitest.DispatchRequest(t, leaf.Handler, http.MethodPatch, "/api/v1/issues/"+leaf.Issue,
		map[string]any{"parent": middle.Issue}, "alice"), http.StatusOK)
	for _, key := range []string{leaf.Issue, middle.Issue, root.Issue} {
		leaf.PatchDone(t, key)
	}
	var reopenedAfter int64
	if err := leaf.Database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&reopenedAfter); err != nil {
		t.Fatalf("read the last event: %v", err)
	}
	apitest.WantStatus(t, "reopen C", apitest.DispatchRequest(t, leaf.Handler, http.MethodPatch, "/api/v1/issues/"+leaf.Issue,
		map[string]any{"status": "todo"}, "alice"), http.StatusOK)
	for _, rig := range []testserver.CloseRig{middle, root} {
		if status := rig.Status(t); status != "in_progress" {
			t.Fatalf("premise: %s after the reopen of %s stands %s, want in_progress", rig.Issue, leaf.Issue, status)
		}
	}

	apitest.PublishGatedSteps(t, leaf.Handler, leaf.Project, []string{model.GatedStepCriteria})
	leaf.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	middle.ApproveVerification(t, ":::check{#b1 when=\"default_branch\"}\nThe trunk carries the middle's document.\n:::\n")
	root.ApproveVerification(t, ":::check{#a1 when=\"default_branch\"}\nThe trunk carries the root's document.\n:::\n")
	root.Record(t, "a1", "pass", apitest.MergeCommit)
	root.PassStands(t, "a1", model.PassStandsYes)
	closeOf := func(rig testserver.CloseRig) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	}
	testserver.WantCloseRefused(t, closeOf(root), apicode.CloseChildOpen, middle.Issue)
	testserver.WantCloseRefused(t, closeOf(middle), apicode.CloseChildOpen, leaf.Issue)

	leaf.ProtectedMerge(t, 70)
	leaf.Record(t, "k1", "pass", apitest.HeadCommit)
	leaf.PassStands(t, "k1", model.PassStandsYes)
	testserver.WantClosed(t, closeOf(leaf), core.CloseOutcomeClosedForTest)
	testserver.WantCloseRefused(t, closeOf(middle), apicode.CloseCheckPending, "b1")
	testserver.WantCloseRefused(t, closeOf(root), apicode.CloseChildOpen, middle.Issue)

	middle.Record(t, "b1", "pass", apitest.MergeCommit)
	middle.PassStands(t, "b1", model.PassStandsYes)
	testserver.WantClosed(t, closeOf(middle), core.CloseOutcomeClosedForTest)
	testserver.WantClosed(t, closeOf(root), core.CloseOutcomeClosedForTest)

	rows, err := leaf.Database.Pool.Query(t.Context(), `
		select issue_key, type, coalesce(payload ->> 'status', ''), actor ->> 'id', coalesce(payload -> 'close' ->> 'disposition', '')
		from events
		where id > $1 and issue_key = any($2) and (type = 'issue.closed' or (type = 'issue.updated' and payload -> 'changed' ? 'status'))
		order by id
	`, reopenedAfter, []string{leaf.Issue, middle.Issue, root.Issue})
	if err != nil {
		t.Fatalf("read the status writes: %v", err)
	}
	type statusWrite struct{ issue, kind, status, writer, disposition string }
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (statusWrite, error) {
		var write statusWrite
		err := row.Scan(&write.issue, &write.kind, &write.status, &write.writer, &write.disposition)
		return write, err
	})
	if err != nil {
		t.Fatalf("read the status writes: %v", err)
	}
	daemon := core.LegionDaemonSessionPrefixForTest + leaf.Project
	var closes []string
	for _, rig := range []testserver.CloseRig{middle, root} {
		var got []string
		for _, write := range writes {
			if write.issue == rig.Issue {
				got = append(got, strings.Join([]string{write.kind, write.status, write.writer, write.disposition}, " "))
			}
		}
		want := []string{
			strings.Join([]string{"issue.updated", "in_progress", core.ParentStatusRuleActorForTest.ID, ""}, " "),
			strings.Join([]string{"issue.closed", "done", daemon, string(model.IssueCloseVerified)}, " "),
		}
		if !slices.Equal(got, want) {
			t.Errorf("the status writes of %s since the reopen are %q, want %q", rig.Issue, got, want)
		}
	}
	for _, write := range writes {
		if write.kind == "issue.closed" {
			closes = append(closes, write.issue)
		}
	}
	if want := []string{leaf.Issue, middle.Issue, root.Issue}; !slices.Equal(closes, want) {
		t.Errorf("the closes since the reopen came in the order %v, want %v", closes, want)
	}
}

// R41 (approved spec v176, #w-close-tree): "A parent cannot close before its children." The child
// rule holds at each level and counts the closing issue's direct children (Main's ruling on
// INFRA-3570, 2026-12-28). A person's done of a child runs no close check where the parent status
// rule holds in no project, so a child can be done with its own child still open; that grandchild
// does not hold its grandparent's verified close, which is no cancellation and notifies no one.
func TestAVerifiedCloseAboveAClosedChildSucceedsWithItsGrandchildOpenAndNotifiesNoOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project, foreign string }{
		{name: "a grandchild of the same project", project: "VCIG"},
		{name: "a grandchild of another project", project: "VCIK", foreign: "VCIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			rig.ProtectedMerge(t, 70)
			grandchildProject := rig.Project
			if tc.foreign != "" {
				if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": tc.foreign, "name": "Elsewhere"}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("create project %s: %d %s", tc.foreign, response.Code, response.Body.String())
				}
				grandchildProject = tc.foreign
			}
			child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
			grandchild := apitest.CreateChildIssue(t, rig.Handler, grandchildProject, child.Key, "A grandchild spec\n")
			rig.PatchDone(t, child.Key)
			if status := apitest.ReadMarkedIssueState(t, rig.Database, child.Key).Status; status != "done" {
				t.Fatalf("premise: %s after a person's done stands %s, want done with %s open beneath it", child.Key, status, grandchild.Key)
			}
			testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
			if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
				t.Fatalf("the close of %s with %s open beneath its done child recorded %+v, want verified", rig.Issue, grandchild.Key, mark)
			}
			if status := apitest.ReadMarkedIssueState(t, rig.Database, grandchild.Key).Status; status == "done" {
				t.Fatalf("%s after the close of %s stands done, want it open: a close moves no issue beneath it", grandchild.Key, rig.Issue)
			}
			var notices int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1`, contracts.DispatchIssueStopped).Scan(&notices); err != nil {
				t.Fatalf("count the stop notifications: %v", err)
			}
			if notices != 0 {
				t.Fatalf("the verified close of %s with %s open beneath its done child %s notified %d issues, want none", rig.Issue, grandchild.Key, child.Key, notices)
			}
		})
	}
}

// TestAReasonedCancellationAboveAClosedChildSucceedsAndNotifiesItsOpenGrandchild is the pair of the
// case above on a reasoned cancellation, in both scopes: every direct child of the cancelled issue
// closed and the closed child's own child open. The cancellation succeeds, the closed child is
// passed through, and the open grandchild alone is notified, with the cancelled cause.
func TestAReasonedCancellationAboveAClosedChildSucceedsAndNotifiesItsOpenGrandchild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project string }{
		{name: "a grandchild of the same project", project: apitest.BrokerTestProject},
		{name: "a grandchild of another project", project: apitest.LegionOtherProject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFoldRig(t)
			closedChild := f.rig.IssueIn(t, apitest.BrokerTestProject, f.child, "in_progress", "legion")
			openUnderClosed := f.rig.IssueIn(t, tc.project, closedChild, "in_progress", "legion")
			for _, key := range []string{f.grandchild, closedChild} {
				f.rig.MoveAsPerson(t, key, "done")
			}
			testserver.WantClosed(t, f.reasonedClose(t), core.CloseOutcomeClosedForTest)
			payload := apitest.NewestEventPayload[map[string]any](t, f.rig.Database, "issue.closed", f.child)
			if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != model.IssueCloseCancelled {
				t.Fatalf("premise: the reasoned close of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
			}
			f.requireCancelledNotices(t, "the reasoned cancellation", []string{openUnderClosed})
			if status := f.rig.IssueStatus(t, openUnderClosed); status == "done" {
				t.Fatalf("the cancellation of %s closed %s, want it left open after the notice", f.child, openUnderClosed)
			}
		})
	}
}

func TestAVerifiedCloseNamesOnlyTheChildrenItsCallerMayRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLV")
	rig.ProtectedMerge(t, 70)
	own := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "An own child\n")
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": "VCLW", "name": "Elsewhere"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VCLW: %d %s", response.Code, response.Body.String())
	}
	foreign := apitest.CreateChildIssue(t, rig.Handler, "VCLW", rig.Issue, "A child of another project\n")
	apitest.SeedExec(t, rig.Database, "make VCLW private", `update projects set visibility = 'private' where key = 'VCLW'`)
	refusal := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseChildOpen, own.Key+" and at least one of another project are not done")
	if strings.Contains(refusal.Reason, foreign.Key) {
		t.Fatalf("the reason %q names %s, which the daemon of %s may not read", refusal.Reason, foreign.Key, rig.Project)
	}
	state := rig.CloseState(t, rig.Daemon)
	if len(state.Blockers) == 0 || state.Blockers[0].Rule != apicode.CloseChildOpen.Name() || state.Blockers[0].Count != 1 ||
		len(state.Blockers[0].Keys) != 1 || state.Blockers[0].Keys[0] != own.Key {
		t.Fatalf("the daemon reads blockers %+v, want the child rule naming and counting %s alone", state.Blockers, own.Key)
	}
}

func TestTheCloseStateNamesARefusalsChildrenOnlyAsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLG")
	rig.ProtectedMerge(t, 70)
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": "VCLH", "name": "Private"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VCLH: %d %s", response.Code, response.Body.String())
	}
	private := apitest.CreateChildIssue(t, rig.Handler, "VCLH", rig.Issue, "A child of a private project\n")
	apitest.SeedExec(t, rig.Database, "make VCLH private", `update projects set visibility = 'private' where key = 'VCLH'`)
	actor, requestID, revision := testserver.TourPerson("alice"), uuid.NewString(), rig.Revision(t)
	first := rig.Close(t, actor, requestID, revision)
	testserver.WantCloseRefused(t, first, apicode.CloseChildOpen, private.Key)
	if state := rig.CloseState(t, actor); state.Request == nil || !strings.Contains(state.Request.Reason, private.Key) {
		t.Fatalf("alice reads the newest request %+v, want its reason naming %s", state.Request, private.Key)
	}
	state := rig.CloseState(t, rig.Daemon)
	if state.Request == nil || state.Request.RequestID != requestID || state.Request.Code == nil || *state.Request.Code != apicode.CloseChildOpen.Name() {
		t.Fatalf("the restricted reader got request %+v, want the recorded child refusal %s", state.Request, requestID)
	}
	if strings.Contains(state.Request.Reason, private.Key) || !strings.Contains(state.Request.Reason, "at least one child of another project") {
		t.Fatalf("the restricted reader got child reason %q, want it to tell of another project's child without its key", state.Request.Reason)
	}
	if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseChildOpen.Name() ||
		state.Blockers[0].Count != 0 || len(state.Blockers[0].Keys) != 0 {
		t.Fatalf("the restricted reader got blockers %+v, want the child rule with no key and no number", state.Blockers)
	}
	rig.PatchDone(t, private.Key)
	if again := rig.Close(t, actor, requestID, revision); !sameCloseRecord(again, first) {
		t.Fatalf("the actor's replay got %d %s, want the first answer %d %s", again.Code, again.Body, first.Code, first.Body)
	}
}

func TestTheAnswersOfACloseTellNoNumberOfTheChildrenTheirReaderCannotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLN")
	rig.ProtectedMerge(t, 72)
	const childProject = "VCLO"
	apitest.WantStatus(t, "create the children's project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": childProject, "name": "Private"}, "alice"), http.StatusCreated)
	keys := []string{
		apitest.CreateChildIssue(t, rig.Handler, childProject, rig.Issue, "A first child\n").Key,
		apitest.CreateChildIssue(t, rig.Handler, childProject, rig.Issue, "A second child\n").Key,
	}
	apitest.SeedExec(t, rig.Database, "make the children's project private", `update projects set visibility = 'private' where key = $1`, childProject)
	type told struct {
		refused, repeated, stored string
		blockers                  []checkkit.IssueCloseBlockerForTest
	}
	read := func() told {
		t.Helper()
		requestID, revision := uuid.NewString(), rig.Revision(t)
		refusal := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, requestID, revision), apicode.CloseChildOpen)
		records := rig.CloseRecords(t)
		repeat := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, requestID, revision), apicode.CloseChildOpen)
		if repeat.RequestID != requestID || !repeat.AnsweredAt.Equal(refusal.AnsweredAt) || rig.CloseRecords(t) != records {
			t.Fatalf("the repeat answers %+v beside %d records, want the record %+v of %d", repeat, rig.CloseRecords(t), refusal, records)
		}
		state := rig.CloseState(t, rig.Daemon)
		if state.Request == nil || state.Request.RequestID != requestID {
			t.Fatalf("the close state holds the request %+v, want %s", state.Request, requestID)
		}
		return told{refusal.Reason, repeat.Reason, state.Request.Reason, state.Blockers}
	}
	two := read()
	rig.PatchDone(t, keys[1])
	one := read()
	if !reflect.DeepEqual(one, two) {
		t.Errorf("with one hidden child the close answers %+v, and with two %+v: want the same", one, two)
	}
	if text := fmt.Sprintf("%+v %+v", one, two); strings.Contains(text, childProject) {
		t.Errorf("the close names a child of %s to a reader who cannot see it: %s", childProject, text)
	}
}

func TestTheRepeatOfARefusedCloseNamesAChildThatItsActorCameToSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLP")
	rig.ProtectedMerge(t, 71)
	apitest.WantStatus(t, "create the child's project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "VCLQ", "name": "Private"}, "alice"), http.StatusCreated)
	child := apitest.CreateChildIssue(t, rig.Handler, "VCLQ", rig.Issue, "A child of a private project\n")
	apitest.SeedExec(t, rig.Database, "make VCLQ private", `update projects set visibility = 'private' where key = 'VCLQ'`)
	requestID, revision := uuid.NewString(), rig.Revision(t)
	hidden := rig.Close(t, rig.Daemon, requestID, revision)
	testserver.WantCloseRefused(t, hidden, apicode.CloseChildOpen, "at least one child of another project")
	if strings.Contains(hidden.Body.String(), child.Key) {
		t.Fatalf("the refused close names the hidden child %s: %s", child.Key, hidden.Body)
	}
	apitest.SeedExec(t, rig.Database, "make VCLQ public", `update projects set visibility = 'public' where key = 'VCLQ'`)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, requestID, revision), apicode.CloseChildOpen, child.Key)
}

func TestAVerifiedCloseReplaysTheActorsFirstAnswerWithoutTheNamesItLost(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLRS")
	rig.ProtectedMerge(t, 70)
	const childProject = "VCLRT"
	apitest.WantStatus(t, "create the child's public project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": childProject, "name": "Child project"}, "alice"), http.StatusCreated)
	child := apitest.CreateChildIssue(t, rig.Handler, childProject, rig.Issue, "A child initially readable by the daemon\n")
	requestID, revision := uuid.NewString(), rig.Revision(t)
	first := rig.Close(t, rig.Daemon, requestID, revision)
	testserver.WantCloseRefused(t, first, apicode.CloseChildOpen, child.Key)

	apitest.SeedExec(t, rig.Database, "make the child's project private", `update projects set visibility = 'private' where key = $1`, childProject)
	state := rig.CloseState(t, rig.Daemon)
	if state.Request == nil || strings.Contains(state.Request.Reason, child.Key) || !strings.Contains(state.Request.Reason, "at least one child of another project") {
		t.Fatalf("after sight changed, GET got request %+v, want it to tell of another project's child without its key", state.Request)
	}
	if again := rig.Close(t, rig.Daemon, requestID, revision); again.Code != first.Code || strings.Contains(again.Body.String(), child.Key) ||
		!strings.Contains(again.Body.String(), "at least one child of another project") {
		t.Fatalf("after sight changed, POST replay got %d %s, want %d and another project's child told without its key", again.Code, again.Body, first.Code)
	}
}

func TestARepeatedCloseNamesNoChildThatItsPersonOrAgentLost(t *testing.T) {
	t.Parallel()
	requireFitted := func(t *testing.T, database *store.Store, project, child string, send func() *httptest.ResponseRecorder) {
		t.Helper()
		first := send()
		refusal := testserver.WantCloseRefused(t, first, apicode.CloseChildOpen, child)
		if again := send(); !sameCloseRecord(again, first) {
			t.Fatalf("while its caller sees %s, the repeat got %d %s, want the first answer %d %s", project, again.Code, again.Body, first.Code, first.Body)
		}
		apitest.SeedExec(t, database, "make the child's project private", `update projects set visibility = 'private' where key = $1`, project)
		again := send()
		repeat := testserver.WantCloseRefused(t, again, apicode.CloseChildOpen, "at least one child of another project")
		if strings.Contains(again.Body.String(), project) || repeat.RequestID != refusal.RequestID || !repeat.AnsweredAt.Equal(refusal.AnsweredAt) {
			t.Fatalf("once its caller lost %s, the repeat got %s, want the record of %s without %s", project, again.Body, refusal.RequestID, child)
		}
	}
	t.Run("a signed-in person", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLRV")
		rig.ProtectedMerge(t, 73)
		testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), apitest.UnlistedPerson, "full", "")
		const childProject = "VCLRW"
		apitest.WantStatus(t, "create the child's public project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects",
			map[string]string{"key": childProject, "name": "Child project"}, "alice"), http.StatusCreated)
		child := apitest.CreateChildIssue(t, rig.Handler, childProject, rig.Issue, "A child that the person reads at first\n")
		requestID, revision := uuid.NewString(), rig.Revision(t)
		requireFitted(t, rig.Database, childProject, child.Key, func() *httptest.ResponseRecorder {
			return rig.Close(t, testserver.TourPerson(apitest.UnlistedPerson), requestID, revision)
		})
	})
	t.Run("the parent's architect with a token for its person", func(t *testing.T) {
		t.Parallel()
		f := newFoldRig(t)
		testserver.SeedMember(t, f.rig.Database, f.rig.Deps, apitest.UnlistedPerson, "full", "")
		architect := f.rig.BrokerCredential(t, "the architect's token", func(answer *ciphertoken.Introspection) {
			answer.Session, answer.Person = apitest.ChildStatusArchitect, apitest.UnlistedPerson
			answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
		})
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, f.rig.Database, f.child),
			"reason": "The parent cancels the unfinished checks; the work is no longer wanted."}
		requireFitted(t, f.rig.Database, apitest.LegionOtherProject, f.grandchild, func() *httptest.ResponseRecorder {
			return architect.Send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", body)
		})
	})
}

func TestTheCloseStateNamesARefusalsJoiningPullRequestsOnlyAsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLJS")
	actor := testserver.TourPerson("alice")
	const joinerProject, joiner = "VCLJH", apitest.CloseRepo + "#1360"
	apitest.WantStatus(t, "create the joiner's project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": joinerProject, "name": "Joiner project"}, "alice"), http.StatusCreated)
	joinerIssue := apitest.IssueOfProject(t, rig.Handler, joinerProject, "The joiner's issue", apitest.AfterMergeChecks)
	apitest.SeedExec(t, rig.Database, "make the joiner's project private", `update projects set visibility = 'private' where key = $1`, joinerProject)
	apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, &joinerIssue, true)
	requestID, revision := uuid.NewString(), rig.Revision(t)
	t.Run("a repeat once its caller lost the joiner's project", func(t *testing.T) {
		repeated := uuid.NewString()
		apitest.SeedExec(t, rig.Database, "make the joiner's project public", `update projects set visibility = 'public' where key = $1`, joinerProject)
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, repeated, revision), apicode.CloseDeliveryMissing, joiner)
		apitest.SeedExec(t, rig.Database, "make the joiner's project private again", `update projects set visibility = 'private' where key = $1`, joinerProject)
		again := rig.Close(t, rig.Daemon, repeated, revision)
		testserver.WantCloseRefused(t, again, apicode.CloseDeliveryMissing, "at least one joining pull request it cannot name")
		if strings.Contains(again.Body.String(), joiner) || strings.Contains(again.Body.String(), joinerIssue) {
			t.Fatalf("the repeat names %s of the project its caller lost: %s", joiner, again.Body)
		}
	})
	first := rig.Close(t, actor, requestID, revision)
	testserver.WantCloseRefused(t, first, apicode.CloseDeliveryMissing, apitest.CloseRepo+"#1358", apitest.CloseRepo+"#1359", joiner)

	if state := rig.CloseState(t, actor); state.Request == nil || !strings.Contains(state.Request.Reason, joiner) {
		t.Fatalf("the actor reads request %+v, want its reason naming %s", state.Request, joiner)
	}
	wantRestrictedReason := func(t *testing.T, state issues.IssueCloseStateForTest) {
		t.Helper()
		if state.Request == nil || state.Request.RequestID != requestID || state.Request.Code == nil ||
			*state.Request.Code != apicode.CloseDeliveryMissing.Name() {
			t.Fatalf("the restricted reader got request %+v, want the recorded delivery refusal %s", state.Request, requestID)
		}
		if strings.Contains(state.Request.Reason, joiner) || strings.Contains(state.Request.Reason, joinerIssue) ||
			!strings.Contains(state.Request.Reason, "at least one joining pull request it cannot name") {
			t.Fatalf("the restricted reader got delivery reason %q, want it to tell of a joining pull request without its name", state.Request.Reason)
		}
	}
	t.Run("while the joiner is open", func(t *testing.T) {
		state := rig.CloseState(t, rig.Daemon)
		wantRestrictedReason(t, state)
		if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() ||
			state.Blockers[0].Count != 2 || !slices.Equal(state.Blockers[0].Keys, []string{apitest.CloseRepo + "#1358", apitest.CloseRepo + "#1359"}) {
			t.Fatalf("the restricted reader got blockers %+v, want the two input pulls and no private joiner", state.Blockers)
		}
	})
	apitest.FinishJoinedPull(t, rig.Database)
	t.Run("after the joiner delivers", func(t *testing.T) {
		state := rig.CloseState(t, rig.Daemon)
		wantRestrictedReason(t, state)
		if len(state.Blockers) != 0 {
			t.Fatalf("the delivered joiner's inputs still block the close: %+v", state.Blockers)
		}
	})
	if again := rig.Close(t, actor, requestID, revision); !sameCloseRecord(again, first) {
		t.Fatalf("the actor's replay got %d %s, want the first answer %d %s", again.Code, again.Body, first.Code, first.Body)
	}
	t.Run("before Dispatch stored the joiner's project", func(t *testing.T) {
		apitest.SeedExec(t, rig.Database, "use the earlier refusal storage", `update issue_close_requests set children = '[]' where issue_key = $1 and request_id = $2`,
			rig.Issue, requestID)
		wantRestrictedReason(t, rig.CloseState(t, rig.Daemon))
	})
}

func TestTheCloseStateListsEveryBlockerInRuleOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLB")
	child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
	apitest.WriteHead(t, rig.Database, apitest.CloseRepo, 71, apitest.HeadCommit, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CloseRepo, 72, apitest.NewHeadCommit, "open", rig.Issue)
	actor := testserver.TourPerson("alice")
	state := rig.CloseState(t, actor)
	var rules []string
	for _, blocker := range state.Blockers {
		rules = append(rules, blocker.Rule)
	}
	want := []string{apicode.CloseChildOpen.Name(), apicode.ClosePullRequestOpen.Name(), apicode.CloseDeliveryMissing.Name()}
	if state.State != "open" || state.Disposition != nil || state.Request != nil || !slices.Equal(rules, want) ||
		!slices.Equal(state.Blockers[0].Keys, []string{child.Key}) || state.Revision != int64(rig.Revision(t)) {
		t.Fatalf("the close state is %+v, want open with the rules %v and child %s", state, want, child.Key)
	}
	if blocker, pulls := state.Blockers[1], []string{apitest.CloseRepo + "#71", apitest.CloseRepo + "#72"}; blocker.Count != len(pulls) || !slices.Equal(blocker.Keys, pulls) {
		t.Fatalf("open-pull blocker = %+v, want count %d and keys %v", blocker, len(pulls), pulls)
	}

	rig.ProtectedMerge(t, 71)
	state = rig.CloseState(t, actor)
	var openPulls []checkkit.IssueCloseBlockerForTest
	for _, blocker := range state.Blockers {
		if blocker.Rule == apicode.ClosePullRequestOpen.Name() {
			openPulls = append(openPulls, blocker)
		}
	}
	if len(openPulls) != 1 || openPulls[0].Count != 1 || !slices.Equal(openPulls[0].Keys, []string{apitest.CloseRepo + "#72"}) {
		t.Fatalf("after pull #71 merged, the open-pull blockers are %+v, want only %s#72 with count 1", openPulls, apitest.CloseRepo)
	}
}

func TestAVerifiedCloseRefusesAnAttributedPullRequestStillOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLP")
	rig.ProtectedMerge(t, 70)
	stream, unsubscribe := api.ServerDepsForTest(rig.Served).Events.Subscribe()
	defer unsubscribe()
	pull := delivery.PullRequestHead{Repo: apitest.CloseRepo, Number: 71, HeadSHA: apitest.NewHeadCommit, HeadRef: "legion/work", BaseRef: "main",
		IssueKey: &rig.Issue, AttributionSource: "title", AttributionComplete: true}
	at := testserver.DatabaseNow(t, rig.Database.Pool)
	write := func(state, merge string) {
		t.Helper()
		at = at.Add(time.Second)
		pull.State, pull.MergeCommitSHA, pull.EventAt, pull.CheckedAt = state, merge, &at, &at
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, pull); err != nil {
			t.Fatalf("record the pull request as %s: %v", state, err)
		}
	}
	wantPublished := func(state string, count int) {
		t.Helper()
		for {
			select {
			case event := <-stream:
				if event.Type != delivery.FinalizedEventType {
					continue
				}
				payload, ok := event.Payload.(model.PullRequestFinalizedEventPayload)
				if !ok || payload.Number != pull.Number || payload.State != state || payload.Merge != pull.MergeCommitSHA ||
					payload.Protected != (state == "merged") || event.IssueKey == nil || *event.IssueKey != rig.Issue {
					t.Fatalf("published finalization %+v, want %s for %s#%d on %s", event, state, apitest.CloseRepo, pull.Number, rig.Issue)
				}
				if stored := rig.Events(t, delivery.FinalizedEventType); stored != count {
					t.Fatalf("stored %d finalizations, want %d", stored, count)
				}
				return
			default:
				t.Fatalf("recording the pull request as %s did not publish a finalization", state)
			}
		}
	}
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/issues/{key}/close")
	requestClose := func() *httptest.ResponseRecorder {
		t.Helper()
		response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
		contract.HoldStatusOrDefault(t, route, response)
		return response
	}
	write("open", "")
	testserver.WantCloseRefused(t, requestClose(), apicode.ClosePullRequestOpen, apitest.CloseRepo+"#71")
	if rig.Status(t) == "done" {
		t.Fatalf("the refused close closed %s", rig.Issue)
	}
	write("closed", "")
	wantPublished("closed", 1)
	write("open", "")
	testserver.WantCloseRefused(t, requestClose(), apicode.ClosePullRequestOpen, apitest.CloseRepo+"#71")
	write("merged", apitest.MergeCommit)
	wantPublished("merged", 2)
	testserver.WantClosed(t, requestClose(), core.CloseOutcomeClosedForTest)
}

func TestAVerifiedCloseRefusesWorkWithNoDelivery(t *testing.T) {
	t.Parallel()
	t.Run("nothing merged and no check", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLD")
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "default branch")
	})
	t.Run("a merge into another branch", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLI")
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 72, apitest.HeadCommit, rig.Issue, "integration/x", apitest.IntegrationCommit)
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, apitest.CloseRepo+"#72")
	})
	t.Run("a merge into the default branch with no merge commit", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLMC")
		apitest.SeedExec(t, rig.Database, "remove the merge window's default branch", `delete from merge_window_repositories where repo = $1`, apitest.CloseRepo)
		apitest.SeedExec(t, rig.Database, "remove the default branch the project's setup read from GitHub",
			`delete from repository_default_branches where repo = $1`, apitest.CloseRepo)
		apitest.SeedExec(t, rig.Database, "record the repository's discovered default branch",
			`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, apitest.CloseRepo)
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 73, apitest.HeadCommit, rig.Issue, "main", "")
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue+"/workflow", nil, "alice")
		workflow := apitest.DecodeBody[struct {
			PullRequests []struct {
				Number    int    `json:"number"`
				Base      string `json:"base"`
				Merge     string `json:"merge"`
				State     string `json:"state"`
				Protected *bool  `json:"protected"`
			} `json:"pull_requests"`
		}](t, apitest.WantStatus(t, "read the workflow's merged pull request", response, http.StatusOK))
		pulls := workflow.PullRequests
		if len(pulls) != 1 || pulls[0].Number != 73 || pulls[0].Base != "main" || pulls[0].State != "merged" ||
			pulls[0].Merge != "" || pulls[0].Protected == nil || *pulls[0].Protected {
			t.Fatalf("workflow pull requests = %+v, want one merged pull request with protected false and no merge SHA on main; body = %s", pulls, response.Body)
		}
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, apitest.CloseRepo+"#73")
	})
	t.Run("no recorded default branch", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLM")
		apitest.SeedExec(t, rig.Database, "remove the recorded default branch", `delete from merge_window_repositories where repo = $1`, apitest.CloseRepo)
		apitest.SeedExec(t, rig.Database, "remove the default branch the project's setup read from GitHub",
			`delete from repository_default_branches where repo = $1`, apitest.CloseRepo)
		rig.ProtectedMerge(t, 70)
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing,
			apitest.CloseRepo+"#70", "no default branch is recorded for "+apitest.CloseRepo)
		apitest.SeedExec(t, rig.Database, "record the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'base', '{}', now())`, apitest.CloseRepo)
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	t.Run("every planned merge must deliver", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLT")
		plan := map[string]any{"tasks": []any{
			apitest.CloseTask("first", map[string]any{"merges": true}),
			apitest.CloseTask("prep", nil),
			apitest.CloseTask("second", map[string]any{"needs": []string{"prep"}}),
			apitest.CloseTask("notes", map[string]any{"merges": false}),
		}}
		apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
		rig.SeedAttempt(t, "first", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
		rig.ProtectedMerge(t, 70)
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 72, apitest.HeadCommit, rig.Issue, "integration/x", apitest.IntegrationCommit)
		assertSecondMissing := func(t *testing.T) {
			t.Helper()
			refusal := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "second")
			if strings.Contains(refusal.Reason, "first") || strings.Contains(refusal.Reason, "notes") || strings.Contains(refusal.Reason, "prep") {
				t.Fatalf("the missing delivery names a task that does not block the close: %q", refusal.Reason)
			}
			state := rig.CloseState(t, rig.Daemon)
			if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() ||
				state.Blockers[0].Count != 1 || len(state.Blockers[0].Keys) != 1 || state.Blockers[0].Keys[0] != "second" {
				t.Fatalf("the close state has blockers %+v, want only the undelivered second task", state.Blockers)
			}
		}
		assertSecondMissing(t)
		rig.SeedAttempt(t, "second", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, strings.ToUpper(apitest.CloseRepo)))
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 71, apitest.HeadCommit, rig.Issue, "integration/x", apitest.IntegrationCommit)
		assertSecondMissing(t)
		rig.ProtectedMerge(t, 71)
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	t.Run("only the joined pull request delivers its task", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			task, head string
			reported   int
		}{
			{"joiner", apitest.IntegrationCommit, 1360},
			{"input", apitest.HeadCommit, 1358},
		} {
			t.Run(tc.task, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCloseRig(t, "VCLJ")
				plan := map[string]any{"tasks": []any{apitest.CloseTask(tc.task, map[string]any{"merges": true})}}
				apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
				receipt := uuid.NewString()
				rig.SeedAttempt(t, tc.task, uuid.NewString(), receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, tc.reported))
				apitest.SeedExec(t, rig.Database, "the commit the task reported",
					`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, tc.head)

				apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, &rig.Issue, false)

				response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
				if tc.reported == 1360 {
					testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				} else {
					testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, tc.task)
				}
			})
		}
	})
}

func TestAVerifiedCloseFollowsTheJoinersMergeOutsideTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		attributed bool
	}{{"another issue", true}, {"no issue", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "VCLJT")
			var joiner *string
			if tc.attributed {
				other := apitest.IssueOfProject(t, rig.Handler, rig.Project, "The joiner's issue", apitest.AfterMergeChecks)
				joiner = &other
			}
			apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, joiner, true)
			contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/issues/{key}/close")
			requestClose := func(t *testing.T) *httptest.ResponseRecorder {
				t.Helper()
				response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
				contract.HoldStatusOrDefault(t, route, response)
				return response
			}
			t.Run("pending without a plan", func(t *testing.T) {
				testserver.WantCloseRefused(t, requestClose(t), apicode.CloseDeliveryMissing,
					"acme/widgets#1358", "merged through acme/widgets#1360")
			})
			plan := map[string]any{"tasks": []any{apitest.CloseTask("input", map[string]any{"merges": true})}}
			apitest.WantStatus(t, "register the input task's plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
			rig.SeedAttempt(t, "input", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, apitest.CloseRepo))
			t.Run("pending with a plan", func(t *testing.T) {
				testserver.WantCloseRefused(t, requestClose(t), apicode.CloseDeliveryMissing,
					"input", "merged through acme/widgets#1360")
			})
			apitest.FinishJoinedPull(t, rig.Database)
			if joiner != nil {
				t.Run("terminal row without the owning issue's finalization", func(t *testing.T) {
					testserver.WantCloseRefused(t, requestClose(t), apicode.CloseDeliveryMissing, "input")
					tx, err := rig.Database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(t.Context())
					if _, err := api.ServerDepsForTest(rig.Served).Events.Append(t.Context(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(rig.Issue),
						"pull_request.finalized", model.Actor{Kind: "system", ID: "fixture-delivery"}, model.PullRequestFinalizedEventPayload{
							Repository: apitest.CloseRepo, Number: 1360, Head: apitest.IntegrationCommit, Base: "main",
							Merge: apitest.MergeCommit, State: "merged", Protected: true,
						})); err != nil {
						t.Fatal(err)
					}
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatal(err)
					}
					testserver.WantCloseRefused(t, requestClose(t), apicode.CloseDeliveryMissing, "input")
				})
				now := time.Now().UTC()
				terminal := apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: apitest.CloseRepo, Number: 1360, HeadSHA: apitest.IntegrationCommit, HeadRef: "legion/join",
					BaseRef: "main", State: "merged", MergeCommitSHA: apitest.MergeCommit, VerifiedHeadRepository: apitest.CloseRepo,
					IssueKey: joiner, AttributionComplete: true, AttributionSource: "title",
					MergedAt: &now, EventAt: &now, CheckedAt: &now,
				})
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, terminal); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("delivered", func(t *testing.T) {
				testserver.WantClosed(t, requestClose(t), core.CloseOutcomeClosedForTest)
			})
		})
	}
}

func TestAVerifiedCloseJudgesTheProductionCheckAtTheJoinersMerge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLJP")
	apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, nil, false)
	plan := map[string]any{"tasks": []any{apitest.CloseTask("input", map[string]any{"merges": true})}}
	apitest.WantStatus(t, "register the input task's plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	input := uuid.NewString()
	rig.SeedAttempt(t, "input", input, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, apitest.CloseRepo))
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil || workflow.Plan == nil {
		t.Fatalf("read the input's plan: %v", err)
	}
	key := workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/input")
	apitest.SeedExec(t, rig.Database, "the input's production check slot",
		`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, rig.Issue, key)
	// The Verification configures work after the merge, so the production check of the input's
	// delivered merge holds the close. d1's own pass stands throughout.
	rig.ApproveVerification(t, apitest.CloseDocumentCheck)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.PassStands(t, "d1", model.PassStandsYes)

	rig.SeedProductionCheck(t, key, input, "pass", apitest.IntegrationCommit)
	t.Run("pass at the input's recorded merge", func(t *testing.T) {
		state := rig.CloseState(t, rig.Daemon)
		if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() ||
			!slices.Equal(state.Blockers[0].Keys, []string{key}) {
			t.Fatalf("an input-SHA pass left blockers %+v, want %s for %s", state.Blockers, apicode.CloseCheckPending.Name(), key)
		}
	})
	rig.SeedProductionCheck(t, key, input, "fail", apitest.MergeCommit)
	t.Run("failure at the joiner's merge", func(t *testing.T) {
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed, key)
	})
	rig.SeedProductionCheck(t, key, input, "pass", apitest.MergeCommit)
	t.Run("pass at the joiner's merge", func(t *testing.T) {
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
}

func TestAVerifiedCloseDoesNotWaitForAnIneligibleJoiner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, base, state string }{
		{"a closed joiner", "main", "closed"},
		{"a joiner on a side branch", "release/1", "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "VCLJI")
			apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, nil, true)
			apitest.SeedExec(t, rig.Database, "the ineligible joiner's state and base", `update pull_request_heads
				set base_ref = $1, state = case when number = 1360 then $2 else state end
				where repo = $3 and number in (1358, 1359, 1360)`, tc.base, tc.state, apitest.CloseRepo)
			refusal := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing)
			if strings.Contains(refusal.Reason, "waiting for the protected merge") {
				t.Fatalf("the refusal promises protected delivery from an ineligible joiner: %q", refusal.Reason)
			}
		})
	}
}

func TestAVerifiedCloseFollowsTheProtectedMergeThroughJoiners(t *testing.T) {
	t.Parallel()
	for _, tc := range apitest.JoinedMergeChainCases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "VCLJC")
			commit := tc.Seed(t, rig.Database, rig.Issue)
			plan := map[string]any{"tasks": []any{apitest.CloseTask("input", map[string]any{"merges": true})}}
			apitest.WantStatus(t, "register the input task's plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
			rig.SeedAttempt(t, "input", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, apitest.CloseRepo))
			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
			if err != nil {
				t.Fatalf("read the input task's delivery evidence: %v", err)
			}
			pull := workflow.Pull(apitest.CloseRepo, 1358)
			if pull == nil {
				t.Fatal("the workflow did not read the input pull request")
			}
			if tc.Pending {
				commit = ""
			}
			if got := workflow.DeliveryMerge(pull); got != commit {
				t.Errorf("the input's delivery merge = %q, want %q", got, commit)
			}
			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if tc.Pending {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "input", "waiting for the protected merge")
				return
			}
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		})
	}
}

func TestAVerifiedCloseCountsAMergeAtTheHeadOfAReleasePullRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLR")
	plan := map[string]any{"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})}}
	apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	rig.ProtectedMerge(t, 70)
	apitest.WriteHeadOnBase(t, rig.Database, apitest.CloseRepo, 71, apitest.MergeCommit, "open", "", "release/1")

	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

func TestAVerifiedCloseCountsAMergeWithAMatchingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range apitest.MatchingMergeHeadCases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "VCLH")
			plan := map[string]any{"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})}}
			apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
			rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
			tc.Seed(t, rig.Database, apitest.CloseRepo, rig.Issue, 70)

			testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		})
	}
}

func TestAVerifiedCloseRequiresThePlannedTasksOwnProtectedMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project         string
		finalHead, provedHead string
		otherTask, closes     bool
	}{
		{name: "missing final head", project: "VCLH0"},
		{name: "different final head", project: "VCLH1", finalHead: apitest.NewHeadCommit, provedHead: apitest.NewHeadCommit},
		{name: "unverified final head", project: "VCLH2", finalHead: apitest.HeadCommit},
		{name: "repository proof for a different head", project: "VCLH3", finalHead: apitest.HeadCommit, provedHead: apitest.NewHeadCommit},
		{name: "another task's merge", project: "VCLH4", otherTask: true},
		{name: "confirmed owned merge", project: "VCLH5", finalHead: apitest.HeadCommit, provedHead: apitest.HeadCommit, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			tasks := []any{apitest.CloseTask("work", map[string]any{"merges": true})}
			if test.otherTask {
				tasks = append(tasks, apitest.CloseTask("other", map[string]any{"merges": true}))
			}
			apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": tasks}), http.StatusOK)
			rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
			if test.otherTask {
				rig.SeedAttempt(t, "other", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, apitest.CloseRepo))
				rig.ProtectedMerge(t, 71)
			} else {
				apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 70, test.finalHead, rig.Issue, "main", apitest.MergeCommit)
				if test.provedHead != "" {
					apitest.SeedExec(t, rig.Database, "record repository evidence at the specified head", `
						update pull_request_heads set verified_head_repository = repo,
							verified_repository_head_sha = $3, verified_repository_event_at = event_at
						where repo = $1 and number = $2`, apitest.CloseRepo, 70, test.provedHead)
				}
			}

			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if test.closes {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				if status := rig.Status(t); status != "done" {
					t.Fatalf("the verified close left %s in %s, want done", rig.Issue, status)
				}
				return
			}
			refusal := testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			if strings.Contains(refusal.Reason, "other") {
				t.Fatalf("the refusal also names the delivered task: %q", refusal.Reason)
			}
			if status := rig.Status(t); status == "done" {
				t.Fatalf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

// TestAVerifiedCloseUsesAMergeRecordedWhileItsIssueWasStopped has the planned task report its pull
// request, a person stop the issue (a move to backlog, which stops its work), the pull request merge
// into protected main while the issue is stopped, and a person resume it (a move to todo). The
// merge is written as the webhook path writes it (delivery.UpsertPullRequestHead). The daemon's
// verified close after the resume takes that saved merge as the task's delivery.
func TestAVerifiedCloseUsesAMergeRecordedWhileItsIssueWasStopped(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLSR")
	plan := map[string]any{"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})}}
	apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	apitest.WriteHead(t, rig.Database, apitest.CloseRepo, 70, apitest.HeadCommit, "open", rig.Issue)
	stopsWork := func(t *testing.T) bool {
		t.Helper()
		var stops bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select stops_work from workflow_task_issue_lifecycle
			where issue_key = $1 order by seq desc limit 1`, rig.Issue).Scan(&stops); err != nil {
			t.Fatalf("read the newest stop or resume of %s: %v", rig.Issue, err)
		}
		return stops
	}
	move := func(t *testing.T, status string, stops bool) {
		t.Helper()
		apitest.WantStatus(t, "a person's move of the issue to "+status, apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
			"/api/v1/issues/"+rig.Issue, map[string]any{"status": status}, "alice"), http.StatusOK)
		if got := stopsWork(t); got != stops {
			t.Fatalf("after the move to %s the issue stops its work: %t, want %t", status, got, stops)
		}
	}

	move(t, "backlog", true)
	mergedAt := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.CloseRepo, Number: 70, HeadSHA: apitest.HeadCommit, HeadRef: "legion/work", VerifiedHeadRepository: apitest.CloseRepo,
		BaseRef: "main", State: "merged", IssueKey: &rig.Issue, AttributionSource: "title", AttributionComplete: true,
		EventAt: &mergedAt, CheckedAt: &mergedAt, MergeCommitSHA: apitest.MergeCommit, MergedAt: &mergedAt,
	})); err != nil {
		t.Fatalf("record the merge of %s#70 while %s is stopped: %v", apitest.CloseRepo, rig.Issue, err)
	}
	if status := rig.Status(t); status != "backlog" || !stopsWork(t) {
		t.Fatalf("after the merge %s stands %s, stopping its work %t; want it still stopped", rig.Issue, status, stopsWork(t))
	}
	move(t, "todo", false)

	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("issue.closed marks %+v, want a verified close on the merge recorded during the stop", mark)
	}
}

func TestAVerifiedCloseRequiresAProvenFinalHeadForAPositionalPlan(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, finalHead              string
		proven, otherTask, otherIssue, closes bool
	}{
		{name: "missing final head", project: "VCLO0"},
		{name: "unverified final head", project: "VCLO1", finalHead: apitest.HeadCommit},
		{name: "different final head", project: "VCLO2", finalHead: apitest.NewHeadCommit, proven: true},
		{name: "another task's merge", project: "VCLO3", otherTask: true},
		{name: "another issue's merge", project: "VCLO5", finalHead: apitest.HeadCommit, proven: true, otherIssue: true},
		{name: "confirmed owned merge", project: "VCLO4", finalHead: apitest.HeadCommit, proven: true, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			tasks := []any{map[string]any{"id": "work", "steps": []string{"implementer", "acceptance:owner"}}}
			if test.otherTask {
				tasks = append(tasks, map[string]any{"id": "other", "steps": []string{"implementer", "acceptance:owner"}})
			}
			apitest.WantStatus(t, "register the positional plan", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": tasks}), http.StatusOK)
			rig.RecordPositionalPass(t, "work", "acceptance", 2, 70, apitest.HeadCommit)
			if test.otherTask {
				rig.RecordPositionalPass(t, "other", "acceptance", 2, 71, apitest.HeadCommit)
				rig.ProtectedMerge(t, 71)
			} else {
				owner := rig.Issue
				if test.otherIssue {
					owner = rig.RouteTour.Issue(t).Key
				}
				apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 70, test.finalHead, owner, "main", apitest.MergeCommit)
				if test.proven {
					apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 70)
				}
			}

			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if test.closes {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				if status := rig.Status(t); status != "done" {
					t.Fatalf("the verified close left %s in %s, want done", rig.Issue, status)
				}
				return
			}
			refusal := testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			if strings.Contains(refusal.Reason, "other") {
				t.Fatalf("the refusal also names the delivered task: %q", refusal.Reason)
			}
			if status := rig.Status(t); status == "done" {
				t.Fatalf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

func TestAVerifiedCloseUsesTheAcceptanceAfterJoinedPositionalSteps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, finalHead string
		closes                   bool
	}{
		{name: "earlier implementation head", project: "VCLJ0", finalHead: apitest.HeadCommit},
		{name: "accepted head", project: "VCLJ1", finalHead: apitest.NewHeadCommit, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			apitest.WantStatus(t, "register the joined positional plan", rig.PutPlan(t, uuid.NewString(), map[string]any{
				"tasks": []any{map[string]any{"id": "work", "steps": []string{"implementer", "tester+reviewer", "acceptance:owner"}}},
			}), http.StatusOK)
			rig.RecordPositionalPass(t, "work", "implementer", 1, 70, apitest.HeadCommit)
			rig.RecordPositionalPass(t, "work", "acceptance", 4, 70, apitest.NewHeadCommit)
			apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 70, test.finalHead, rig.Issue, "main", apitest.MergeCommit)
			apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 70)

			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if test.closes {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			} else {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			}
		})
	}
}

func TestAVerifiedCloseReadsThePullStoredUnderAnotherRepositorySpelling(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, head string
		foreign, closes     bool
	}{
		{name: "head differs", project: "VCLS0", head: apitest.NewHeadCommit},
		{name: "attribution names another issue", project: "VCLS1", head: apitest.HeadCommit, foreign: true},
		{name: "head matches", project: "VCLS2", head: apitest.HeadCommit, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			apitest.WantStatus(t, "register the positional plan", rig.PutPlan(t, uuid.NewString(), map[string]any{
				"tasks": []any{map[string]any{"id": "work", "steps": []string{"implementer", "acceptance:owner"}}},
			}), http.StatusOK)
			rig.RecordPositionalPass(t, "work", "acceptance", 2, 70, apitest.HeadCommit)

			owner := rig.Issue
			if test.foreign {
				owner = rig.RouteTour.Issue(t).Key
			}
			spelling := strings.ToUpper(apitest.CloseRepo)
			apitest.WriteKnownMergeOnBase(t, rig.Database, spelling, 70, test.head, owner, "main", apitest.MergeCommit)
			apitest.VerifyFixturePullRepository(t, rig.Database, spelling, 70)

			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if test.closes {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			} else {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			}
		})
	}
}

func TestANoTaskCloseCreditsOnlyItsOwnAttributedProtectedMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project string
		foreign, none bool
	}{
		{name: "this issue", project: "VCLNA"},
		{name: "another issue", project: "VCLNB", foreign: true},
		{name: "no issue", project: "VCLNC", none: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			owner := rig.Issue
			if test.foreign {
				owner = rig.RouteTour.Issue(t).Key
			}
			rig.ProtectedMerge(t, 70)
			if test.foreign || test.none {
				var attributed any = owner
				if test.none {
					attributed = nil
				}
				apitest.SeedExec(t, rig.Database, "record the merge's actual attribution",
					`update pull_request_heads set issue_key = $1 where repo = $2 and number = 70`, attributed, apitest.CloseRepo)
			}
			steps, err := workflowstore.IssueSteps(t.Context(), rig.Database.Pool, rig.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if len(steps) != 0 {
				t.Fatalf("the no-task fixture contains %d task steps", len(steps))
			}
			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if test.foreign || test.none {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing)
			} else {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			}
		})
	}
}

func TestVerifiedCloseRefusesACurrentIntermediateMerge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLSIDE")
	rig.ApproveVerification(t, apitest.CiCheckBlock("production", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 70, apitest.HeadCommit, rig.Issue, "maintenance", apitest.BaseMergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 70)
	result := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "production", "tester", "pass", apitest.BaseMergeCommit)
	read := testserver.ReadChecksV2(t, rig.Handler, rig.Issue)
	current := apitest.StandsAt(t, read, "production", result, "the recorded intermediate merge", model.CommitAtBasis, false)
	if current.Basis == nil || current.Basis.Branch != "maintenance" {
		t.Fatalf("result lost its recorded branch: %+v", current)
	}
	apitest.ComparedNothing(t, read, "production", model.ReasonNotMerged, model.PassStandsNo)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing)
	if count := rig.Events(t, "issue.closed"); count != 0 {
		t.Fatalf("an intermediate merge produced %d close events", count)
	}
}

func TestAVerifiedCloseRefusesAFailedCheck(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name            string
		project         string
		requireApproval bool
	}{
		{name: "approved check", project: "VCLF", requireApproval: true},
		{name: "live check on an ungated root", project: "VCLFL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			content := apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully.")
			if test.requireApproval {
				apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
				rig.ApproveVerification(t, content)
			} else {
				apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
				rig.Verification(t, content)
			}
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "k1", "fail", apitest.HeadCommit)
			rig.PassStands(t, "k1", model.PassStandsNo)
			if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckFailed.Name() {
				t.Errorf("GET close blockers = %+v, want one CLOSE_CHECK_FAILED", state.Blockers)
			}
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed, "k1")
		})
	}
}

func TestACheckThatNamesNoBranchIsReadAtItsOwnPullRequestAtClose(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/work-part", "legion/work-whole"
	rig := testserver.NewCloseRig(t, "VCLBH")
	rig.ApproveVerification(t, apitest.CiCheckBlock("part", `branches="`+partBranch+`"`)+"\n"+apitest.CiCheckBlock("whole", apitest.CiCheckOrdinary))
	plan := map[string]any{"tasks": []any{
		apitest.CloseTask("part", map[string]any{"merges": true}),
		apitest.CloseTask("whole", map[string]any{"merges": true}),
	}}
	apitest.WantStatus(t, "select the two separately delivered tasks", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	for _, row := range []struct {
		task, branch, head, merge string
		number                    int
	}{
		{task: "part", branch: partBranch, head: apitest.HeadCommit, merge: apitest.MergeCommit, number: 70},
		{task: "whole", branch: wholeBranch, head: apitest.NearHeadCommit, merge: strings.Repeat("7", 40), number: 71},
	} {
		receipt := uuid.NewString()
		rig.SeedAttempt(t, row.task, uuid.NewString(), receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, row.number))
		apitest.SeedExec(t, rig.Database, "record the task report's exact head", `update workflow_run_reports set commit_id = $2 where id = $1`, receipt, row.head)
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, row.number, row.head, rig.Issue, "main", row.merge)
		apitest.SeedExec(t, rig.Database, "name the merged pull's branch", `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, apitest.CloseRepo, row.number, row.branch)
		apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, row.number)
	}
	rig.Record(t, "part", "pass", apitest.HeadCommit)
	rig.Record(t, "whole", "pass", apitest.HeadCommit)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "whole")
	if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 1 || !slices.Equal(state.Blockers[0].Keys, []string{"whole"}) {
		t.Fatalf("verified close blockers = %+v; want only whole at its own pull-request head", state.Blockers)
	}
	rig.Record(t, "whole", "pass", apitest.NearHeadCommit)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

// Check c names the issue's own branch, where task a works. a does not merge separately: b needs
// and attests it, and only b merges, from its own branch. No pull request is ever on c's branch, so
// after b merges with the other check passing, the close still waits for c.
func TestABranchCheckWhoseBranchDoesNotMergeHoldsTheClose(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLBE")
	rig.ApproveVerification(t, apitest.CiCheckBlock("c", `branches="legion/`+rig.Issue+`"`)+"\n"+apitest.CiCheckBlock("whole", apitest.CiCheckOrdinary))
	plan := map[string]any{"tasks": []any{
		apitest.CloseTask("a", nil),
		apitest.CloseTask("b", map[string]any{"needs": []string{"a"}, "attests": []string{"a"}, "merges": true}),
	}}
	apitest.WantStatus(t, "select b as a's only merge", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	rig.SeedAttempt(t, "b", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 70, apitest.HeadCommit, rig.Issue, "main", apitest.MergeCommit)
	apitest.SeedExec(t, rig.Database, "name b's branch", `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`,
		apitest.CloseRepo, 70, "legion/"+rig.Issue+".b")
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 70)
	rig.Record(t, "whole", "pass", apitest.HeadCommit)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "c")
	if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 1 || !slices.Equal(state.Blockers[0].Keys, []string{"c"}) {
		t.Fatalf("verified close blockers = %+v; want only c, whose branch no pull request is on", state.Blockers)
	}
}

func TestAVerifiedCloseRefusesACheckWithNoStandingPass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLN")
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "k1")
}

// TestAVerifiedCloseHoldsTheLintJobAndTheManualCheckEachForItself closes an issue whose
// Verification holds a check that the CI job lint decides and a check a tester runs by hand. Each
// head is a protected merge with every other close condition met. At the first head lint failed
// beside a manual pass, while the suite job ci passed there and lint passed at a commit no pull
// request of the issue heads yet: the close stands refused for lint alone. At the next merged head
// lint passed and no manual result is recorded: the close stands refused for the manual check
// alone. A manual pass at that head closes the issue.
func TestAVerifiedCloseHoldsTheLintJobAndTheManualCheckEachForItself(t *testing.T) {
	t.Parallel()
	const lint, manual = "lint", "manual"
	rig := testserver.NewCloseRig(t, "VCLLM")
	ci := apitest.NewCIRecordRig(t)
	ci.Attach(rig.Database.Pool)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CiCheckBlock(lint, `negative_control="Break the linter." ci_check="`+lint+`"`)+"\n"+
		apitest.CheckStatesBlock(manual, apitest.CiCheckOrdinary, "The tester opens the page at the head and reads its title."))
	jobs := func(first int64, suite, linted string) []map[string]any {
		return []map[string]any{apitest.CompletedRun(first, "ci", suite), apitest.CompletedRun(first+1, lint, linted)}
	}
	// stands is a check's one subject: the head it is read at, its answer and reason there, and the
	// state of the CI job it names, read at that head.
	type stands struct{ head, answer, reason, ci string }
	step := func(t *testing.T, head string, want map[string]stands, code apicode.Code, held string) {
		t.Helper()
		read := apitest.ReadResults(t, rig.Handler, rig.Issue)
		for id, want := range want {
			check := apitest.CheckOf(t, read, id)
			if len(check.PassStands.Subjects) != 1 {
				t.Fatalf("%s stands %+v, want one subject, the head %s", id, check.PassStands, head)
			}
			subject := check.PassStands.Subjects[0]
			got := stands{head: subject.Basis.Commit, answer: subject.Answer, reason: subject.Reason}
			if subject.CI != nil {
				got.ci = subject.CI.State
			}
			if want.head = head; got != want || check.PassStands.Answer != want.answer {
				t.Fatalf("%s stands %+v at %+v (ci %+v), want %+v", id, check.PassStands, subject.Basis, subject.CI, want)
			}
		}
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != code.Name() ||
			!slices.Equal(state.Blockers[0].Keys, []string{held}) {
			t.Fatalf("the close blockers are %+v, want %s for %s alone", state.Blockers, code.Name(), held)
		}
		refusal := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), code, held)
		if other := map[string]string{lint: manual, manual: lint}[held]; strings.Contains(refusal.Reason, other+" (") {
			t.Fatalf("the refusal %q names %s too", refusal.Reason, other)
		}
	}

	apitest.DeliverCIRuns(t, ci, apitest.CloseRepo, apitest.NewHeadCommit, jobs(21, "success", "success"))
	rig.ProtectedMerge(t, 70)
	apitest.DeliverCIRuns(t, ci, apitest.CloseRepo, apitest.HeadCommit, jobs(11, "success", "failure"))
	rig.Record(t, manual, "pass", apitest.HeadCommit)
	step(t, apitest.HeadCommit, map[string]stands{
		lint:   {answer: model.PassStandsNo, reason: model.PassSubjectReasonFail, ci: model.CIStateFail},
		manual: {answer: model.PassStandsYes},
	}, apicode.CloseCheckFailed, lint)

	const nextMerge = "7777777777777777777777777777777777777777"
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 71, apitest.NewHeadCommit, rig.Issue, "main", nextMerge)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 71)
	apitest.SeedExec(t, rig.Database, "merge the next head after the first", `update pull_request_heads set merged_at = merged_at + interval '1 hour'
		where repo = $1 and number = 71`, apitest.CloseRepo)
	step(t, apitest.NewHeadCommit, map[string]stands{
		lint:   {answer: model.PassStandsYes, ci: model.CIStatePass},
		manual: {answer: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
	}, apicode.CloseCheckPending, manual)

	rig.Record(t, manual, "pass", apitest.NewHeadCommit)
	rig.PassStands(t, manual, model.PassStandsYes)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("issue.closed marks %+v, want a verified close", mark)
	}
}

func TestAVerifiedCloseDeliversDocumentOnlyWorkByItsChecks(t *testing.T) {
	t.Parallel()
	t.Run("a newer draft adds no hold when the approved check passes", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLO")
		apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
		rig.ApproveVerification(t, apitest.CloseDocumentCheck)
		rig.Record(t, "d1", "pass", apitest.MergeCommit)
		rig.PassStands(t, "d1", model.PassStandsYes)
		rig.Verification(t, apitest.CloseDocumentCheck+"\n:::check{#draft when=\"default_branch\"}\nThe draft adds another check.\n:::\n")
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 0 {
			t.Fatalf("GET close blockers = %+v, want none after a passing approved check", state.Blockers)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	t.Run("a newer draft cannot drop an approved check with no result", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLQ")
		apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
		rig.ApproveVerification(t, apitest.CloseDocumentCheck+"\n:::check{#d2 when=\"default_branch\"}\nThe trunk renders the document.\n:::\n")
		rig.Record(t, "d1", "pass", apitest.MergeCommit)
		rig.Verification(t, apitest.CloseDocumentCheck)
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 1 ||
			state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(state.Blockers[0].Keys, []string{"d2"}) {
			t.Fatalf("GET close blockers = %+v, want CLOSE_CHECK_PENDING for approved d2", state.Blockers)
		}
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "d2")
	})
	t.Run("live checks deliver work on an ungated root", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLDL")
		apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
		rig.Verification(t, apitest.CloseDocumentCheck)
		rig.Record(t, "d1", "pass", apitest.MergeCommit)
		rig.PassStands(t, "d1", model.PassStandsYes)
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 0 {
			t.Errorf("GET close blockers = %+v, want none", state.Blockers)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	t.Run("an unapproved standing pass does not deliver", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLDA")
		apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
		document := rig.Verification(t, apitest.CloseDocumentCheck)
		rig.Record(t, "d1", "pass", apitest.MergeCommit)
		rig.PassStands(t, "d1", model.PassStandsYes)
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_DELIVERY_MISSING" {
			t.Fatalf("GET close blockers = %+v, want missing delivery while the only pass is unapproved", state.Blockers)
		}
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "no Verification check")
		apitest.ApproveVersion(t, rig.Handler, document, "alice", 1)
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	t.Run("unapproved failed and pending checks do not block a protected merge", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLDB")
		apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
		rig.Verification(t, apitest.CheckStatesBlock("failed", apitest.CiCheckOrdinary, "The command prints a receipt.")+"\n"+
			apitest.CheckStatesBlock("pending", apitest.CiCheckOrdinary, "The command exits successfully."))
		rig.ProtectedMerge(t, 70)
		rig.Record(t, "failed", "fail", apitest.HeadCommit)
		rig.PassStands(t, "failed", model.PassStandsNo)
		testserver.WantCloseError(t, closeCheckPatch(t, rig.Handler, rig.Issue, "done"), apicode.IssueChecksNotPassing)
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 0 {
			t.Errorf("the close state has blockers %+v, want no blockers from unapproved checks", state.Blockers)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
			t.Fatalf("issue.closed mark = %+v, want verified delivery from the protected merge", mark)
		}
	})
}

const gatedAfterMergeCheck = ":::check{#k1 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"

// TestAVerifiedCloseCountsAGatedStepsWriteThatLandsBeforeItsWrite clears the project's gated steps
// while a verified close waits for the project's owner lock: after the close compared its check
// inputs and before it writes. With the criteria gate on and no approved Verification the close
// counted no check. With the gate off the live after_merge check counts and has no result, so the
// close is refused and the issue stays open.
func TestAVerifiedCloseCountsAGatedStepsWriteThatLandsBeforeItsWrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLGW")
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.Verification(t, gatedAfterMergeCheck)
	rig.ProtectedMerge(t, 70)
	if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 0 {
		t.Fatalf("with the gate on and no approved Verification the close has blockers %+v, want none", state.Blockers)
	}
	response := rig.CloseAcrossGatedStepsWrite(t, rig.Daemon, uuid.NewString(), rig.Revision(t), []string{})
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "k1")
	if closed, status := rig.Events(t, "issue.closed"), rig.Status(t); closed != 0 || status == "done" {
		t.Fatalf("the close across the gated steps write left %d issue.closed events and status %s, want none and the issue open", closed, status)
	}
}

// TestARepeatOfACheckRefusalClosesOnceAGatedStepsWriteLiftsIt refuses a daemon's verified close for
// a live after_merge check with no result, then turns the criteria gate on with no approved
// Verification, so no check counts. The project write leaves the issue's revision as it was, so the
// daemon's next pass sends the same request again. The repeat is judged again and closes the issue
// once. While the check still counts, the repeat returns the first refusal; after the close, it
// returns the close.
func TestARepeatOfACheckRefusalClosesOnceAGatedStepsWriteLiftsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLGL")
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
	rig.Verification(t, gatedAfterMergeCheck)
	rig.ProtectedMerge(t, 70)
	request, revision := uuid.NewString(), rig.Revision(t)
	refused := rig.Close(t, rig.Daemon, request, revision)
	testserver.WantCloseRefused(t, refused, apicode.CloseCheckPending, "k1")
	if again := rig.Close(t, rig.Daemon, request, revision); !sameCloseRecord(again, refused) {
		t.Fatalf("the repeat while the check counts answered %d %s, want the first refusal %s", again.Code, again.Body, refused.Body)
	}
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	if moved := rig.Revision(t); moved != revision {
		t.Fatalf("the gated steps write moved %s from revision %d to %d", rig.Issue, revision, moved)
	}
	closed := rig.Close(t, rig.Daemon, request, revision)
	testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
	if again := rig.Close(t, rig.Daemon, request, revision); !sameCloseRecord(again, closed) {
		t.Fatalf("the repeat after the close answered %d %s, want the close %s", again.Code, again.Body, closed.Body)
	}
	if events, records := rig.Events(t, "issue.closed"), rig.CloseRecords(t); events != 1 || records != 1 {
		t.Fatalf("the repeats left %d issue.closed events and %d close records, want one of each", events, records)
	}
}

// TestARepeatOfACheckRefusalThatCannotBeJudgedAgainReturnsItsFirstAnswer refuses a person's verified
// close for a live after_merge check with no result, then sends the same request to a server whose
// document store cannot load the Verification. The repeat cannot be judged again, so it returns the
// first refusal, as a repeat of any other answer does, and not the read's 503. A new request to that
// server gets the 503, so the read the repeat needs does fail there.
func TestARepeatOfACheckRefusalThatCannotBeJudgedAgainReturnsItsFirstAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLGU")
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
	rig.Verification(t, gatedAfterMergeCheck)
	rig.ProtectedMerge(t, 70)
	person, request, revision := testserver.TourPerson("alice"), uuid.NewString(), rig.Revision(t)
	refused := rig.Close(t, person, request, revision)
	testserver.WantCloseRefused(t, refused, apicode.CloseCheckPending, "k1")
	unreadable := testserver.ReadingServer(t, rig.Database, apitest.FailingLoadStore{VersionedStore: docs.NewPgVersioned(rig.Database)}, nil)
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
	send := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		answer := httptest.NewRecorder()
		unreadable.ServeHTTP(answer, rig.Request(t, route, testserver.TourRequest{As: person,
			Body: map[string]any{"request_id": id, "expected_revision": revision}}, ""))
		return answer
	}
	testserver.WantCloseError(t, send(uuid.NewString()), apicode.DocServiceUnavailable)
	if again := send(request); !sameCloseRecord(again, refused) {
		t.Fatalf("the repeat that could not read the Verification answered %d %s, want the first refusal %s", again.Code, again.Body, refused.Body)
	}
	if records, status := rig.CloseRecords(t), rig.Status(t); records != 1 || status == "done" {
		t.Fatalf("the requests left %d close records and status %s, want the one refusal and the issue open", records, status)
	}
}

func TestAVerifiedCloseRefusesAnOpenAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLQA")
	rig.ProtectedMerge(t, 70)
	asked := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/asks", map[string]any{
		"question": "Which way does the close go?", "actor": map[string]any{"kind": "session", "id": apitest.TourSession},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("open an ask: %d %s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	answered := apitest.CreateIssueAsk(t, rig.Handler, rig.Issue, "Which way does the close go after the answer?")
	resolved := apitest.CreateChangeableAsk(t, rig.Handler, rig.Issue).ID
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseAskOpen, ask, answered, resolved)
	if rig.Status(t) == "done" {
		t.Fatalf("the refused close closed %s", rig.Issue)
	}
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"text": "This way."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: %d %s", answered, response.Code, response.Body.String())
	}
	if response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Settled in the thread.", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("resolve ask %s: %d %s", resolved, response.Code, response.Body.String())
	}
	refusal := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseAskOpen, ask)
	if strings.Contains(refusal.Reason, answered) || strings.Contains(refusal.Reason, resolved) {
		t.Fatalf("the refusal %q names an ask that is answered or resolved", refusal.Reason)
	}
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "That way."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: %d %s", ask, response.Code, response.Body.String())
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

func TestAVerifiedCloseRefusesARecordedDefect(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLE")
	rig.ProtectedMerge(t, 70)
	receipt := rig.SeedDefect(t)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDefectOpen, receipt)
}

func TestAPlanTaskFixesOnlyADefectRecordedOnItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLU")
	rig.SeedDefect(t)
	response := rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", nil),
		apitest.CloseTask("fix", map[string]any{"fixes_defect": uuid.NewString()})}})
	if body := apitest.DecodeBody[core.ErrorBodyForTest](t, response); response.Code != http.StatusBadRequest || body.Code != apicode.PlanInput.Name() ||
		!strings.Contains(body.Error, "no defect report recorded") {
		t.Fatalf("a plan task fixing an unknown defect answered %d %s, want 400 %s", response.Code, response.Body.String(), apicode.PlanInput.Name())
	}
}

func TestAVerifiedCloseTakesADefectAsAnsweredByItsDeliveredTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLY")
	rig.ProtectedMerge(t, 70)
	receipt := rig.SeedDefect(t)
	plan := uuid.NewString()
	fix := map[string]any{"tasks": []any{apitest.CloseTask("work", nil), apitest.CloseTask("fix", map[string]any{"fixes_defect": receipt}),
		apitest.CloseTask("fix-more", map[string]any{"fixes_defect": receipt})}}
	apitest.WantStatus(t, "plan the fix", rig.PutPlan(t, plan, fix), http.StatusOK)
	stored := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "read the stored plan back", rig.PutPlan(t, plan, fix), http.StatusOK))
	if len(stored.Tasks) != 3 || stored.Tasks[1].ID != "fix" || stored.Tasks[1].FixesDefect != receipt ||
		stored.Tasks[2].ID != "fix-more" || stored.Tasks[2].FixesDefect != receipt || stored.Tasks[0].FixesDefect != "" {
		t.Fatalf("the stored plan holds tasks %+v, want both fixes naming fixes_defect %s and work naming none", stored.Tasks, receipt)
	}
	defectOpen := func(t *testing.T, undelivered string) {
		t.Helper()
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, undelivered)
		state := rig.CloseState(t, rig.Daemon)
		if !slices.ContainsFunc(state.Blockers, func(blocker checkkit.IssueCloseBlockerForTest) bool {
			return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(blocker.Keys, []string{receipt})
		}) {
			t.Fatalf("the close state has blockers %+v, want the defect %s open", state.Blockers, receipt)
		}
	}
	defectOpen(t, "fix")
	rig.SeedAttempt(t, "fix", uuid.NewString(), uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":70}`)
	defectOpen(t, "fix-more")
	rig.SeedAttempt(t, "fix-more", uuid.NewString(), uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":71}`)
	defectOpen(t, "fix-more")
	rig.ProtectedMerge(t, 71)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

type closeSnapshotTasks struct {
	Tasks []struct {
		ID           string  `json:"id"`
		Cancelled    bool    `json:"cancelled"`
		CancelReason *string `json:"cancel_reason"`
	} `json:"tasks"`
}

func TestAVerifiedCloseTakesADefectAsAnsweredOnlyByAReasonedCancellation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, reason string
	}{{"with a reason", "VCLX", "The defect is outside this issue's scope."}, {"without a reason", "VCLZ", ""}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, test.project)
			rig.ProtectedMerge(t, 70)
			receipt := rig.SeedDefect(t)
			apitest.WantStatus(t, "plan the fix", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", nil),
				apitest.CloseTask("fix", map[string]any{"fixes_defect": receipt})}}), http.StatusOK)
			refused := rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", nil), apitest.CloseTask("fix", map[string]any{"fixes_defect": receipt})},
				"cancellations": []any{map[string]any{"task": "work", "reason": "Not removed."}}})
			if body := apitest.DecodeBody[core.ErrorBodyForTest](t, refused); refused.Code != http.StatusBadRequest || body.Code != apicode.PlanInput.Name() {
				t.Fatalf("a cancellation of a kept task answered %d %s, want 400 %s", refused.Code, refused.Body.String(), apicode.PlanInput.Name())
			}
			removal := map[string]any{"tasks": []any{apitest.CloseTask("work", nil)}}
			if test.reason != "" {
				removal["cancellations"] = []any{map[string]any{"task": "fix", "reason": test.reason}}
			}
			apitest.WantStatus(t, "cancel the fix", rig.PutPlan(t, uuid.NewString(), removal), http.StatusOK)
			route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/workflow"}})
			snapshot := apitest.DecodeBody[closeSnapshotTasks](t, apitest.WantStatus(t, "read the workflow", rig.Serve(rig.Request(t, route, testserver.TourRequest{As: testserver.TourPerson("alice")}, "")), http.StatusOK))
			var stored *string
			for _, task := range snapshot.Tasks {
				if task.ID == "fix" && task.Cancelled {
					stored = task.CancelReason
				}
			}
			if (stored == nil) != (test.reason == "") || stored != nil && *stored != test.reason {
				t.Fatalf("the cancelled fix holds cancel_reason %v, want %q", stored, test.reason)
			}
			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if test.reason == "" {
				testserver.WantCloseRefused(t, response, apicode.CloseDefectOpen, receipt)
				return
			}
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		})
	}
}

func TestAVerifiedCloseWaitsForTheProductionCheckOfEachMerge(t *testing.T) {
	t.Parallel()
	type productionRig struct {
		testserver.CloseRig
		work, extra, merge, extraMerge, other string
	}
	setup := func(t *testing.T, project string) productionRig {
		t.Helper()
		rig := productionRig{CloseRig: testserver.NewCloseRig(t, project), merge: uuid.NewString(), extraMerge: uuid.NewString(), other: uuid.NewString()}
		// d1, a default_branch check, configures work after the merge, so the production check of each
		// delivered merge holds the close. k1 and d1 each have a standing pass.
		rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully.")+"\n"+apitest.CloseDocumentCheck)
		plan := map[string]any{"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true}),
			apitest.CloseTask("extra", map[string]any{"merges": true}), apitest.CloseTask("notes", map[string]any{"merges": false})}}
		apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
		rig.SeedAttempt(t, "notes", rig.other, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":69}`, apitest.CloseRepo))
		rig.SeedAttempt(t, "work", rig.merge, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
		rig.SeedAttempt(t, "extra", rig.extraMerge, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, apitest.CloseRepo))
		rig.ProtectedMerge(t, 70)
		rig.Record(t, "k1", "pass", apitest.HeadCommit)
		rig.PassStands(t, "k1", model.PassStandsYes)
		rig.Record(t, "d1", "pass", apitest.MergeCommit)
		rig.PassStands(t, "d1", model.PassStandsYes)
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
		if err != nil || workflow.Plan == nil {
			t.Fatalf("read the workflow of %s: %v", rig.Issue, err)
		}
		rig.work = workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/work")
		rig.extra = workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/extra")
		for _, key := range []string{rig.work, rig.extra} {
			apitest.SeedExec(t, rig.Database, "the production check's slot",
				`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, rig.Issue, key)
		}
		return rig
	}
	type blocked struct {
		code apicode.Code
		keys []string
	}
	wantBlocked := func(t *testing.T, rig productionRig, want ...blocked) {
		t.Helper()
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), want[0].code, want[0].keys...)
		state := rig.CloseState(t, rig.Daemon)
		matches := len(state.Blockers) == len(want)
		for i := 0; matches && i < len(want); i++ {
			matches = state.Blockers[i].Rule == want[i].code.Name() && slices.Equal(state.Blockers[i].Keys, want[i].keys)
		}
		if !matches {
			t.Fatalf("the close state has blockers %+v, want %+v", state.Blockers, want)
		}
	}
	t.Run("the check of each delivered merge holds the close", func(t *testing.T) {
		t.Parallel()
		rig := setup(t, "VCLPC")
		missingExtra := blocked{apicode.CloseDeliveryMissing, []string{"extra"}}
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckPending, []string{rig.work}})
		rig.SeedProductionCheck(t, rig.work, rig.other, "pass", apitest.MergeCommit)
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckPending, []string{rig.work}})
		rig.SeedProductionCheck(t, rig.work, rig.merge, "pass", apitest.HeadCommit)
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckPending, []string{rig.work}})
		rig.SeedProductionCheck(t, rig.work, rig.merge, "fail", apitest.MergeCommit)
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckFailed, []string{rig.work}})
		rig.SeedProductionCheck(t, rig.work, rig.merge, "pass", apitest.MergeCommit)
		wantBlocked(t, rig, missingExtra)
		rig.ProtectedMerge(t, 71)
		wantBlocked(t, rig, blocked{apicode.CloseCheckPending, []string{rig.extra}})
		rig.SeedProductionCheck(t, rig.extra, rig.extraMerge, "pass", apitest.MergeCommit)
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	t.Run("the assigned production check holds close after the authored check passes", func(t *testing.T) {
		t.Parallel()
		const (
			repo      = apitest.SettlementRepo
			pull      = apitest.SettlementPull
			head      = apitest.TaskWorkflowHead
			merge     = apitest.MergeCommit
			sourceKey = "default/work"
			check     = "check-main"
		)
		workflowRig := testserver.NewTaskWorkflowRig(t)
		workflowRig.HoldSettlementRepository(t)
		f := testserver.TaskSettlementFixture{TaskWorkflowRig: workflowRig, Team: uuid.NewString()}
		rig := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
		plan := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "register the merging task with production verification",
			rig.PutPlan(t, uuid.NewString(), map[string]any{
				"production_check_role": "tester",
				"tasks":                 []any{apitest.CloseTask("work", map[string]any{"merges": true})},
			}), http.StatusOK))
		repoID, pullID := apitest.TestPullIDs(repo, pull)
		openAt := testserver.DatabaseNow(t, f.Database.Pool)
		pullHead := delivery.PullRequestHead{
			Repo: repo, Number: pull, HeadSHA: head, HeadRef: "legion/work", BaseRef: "main",
			PullRepositoryID: repoID, PullRequestID: pullID, VerifiedHeadRepository: repo,
			State: "open", IssueKey: &rig.Issue, AttributionSource: "title", AttributionComplete: true,
			Title: rig.Issue + ": deliver the work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, pull),
			EventAt: &openAt, CheckedAt: &openAt,
		}
		observe := func() {
			t.Helper()
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, pullHead); err != nil {
				t.Fatalf("observe %s#%d as %s: %v", repo, pull, pullHead.State, err)
			}
		}
		observe()
		source := f.Take(t, "work", f.Team)
		implementer := f.Worker(t, "session-production-source")
		work := f.ReportFor(t, source, f.ConfirmAt(t, source, implementer, head), implementer, report.Facts{
			Summary: "Work published", Commit: head, Body: "{}",
		})
		mergedAt := testserver.DatabaseNow(t, f.Database.Pool)
		pullHead.State, pullHead.MergeCommitSHA = "merged", merge
		pullHead.MergedAt, pullHead.EventAt, pullHead.CheckedAt = &mergedAt, &mergedAt, &mergedAt
		observe()
		requireExternalCloseMerge(t, f, pullHead, source, work.ID)
		t.Logf("protected delivery: issue=%s work_attempt=%s work_receipt=%s pull=%s#%d repository_id=%d pull_id=%d base=main head=%s merge=%s",
			rig.Issue, source, work.ID, repo, pull, repoID, pullID, head, merge)

		repository := "/repos/" + repo
		for path, body := range map[string]any{
			fmt.Sprintf("/pulls/%d", pull): apitest.AfterMergePull(rig.Issue, pull, head, pullHead.HeadRef, "main", merge, mergedAt.Format(time.RFC3339Nano)),
			"/commits/" + merge:            map[string]string{"sha": merge},
			"/commits/" + merge + "/pulls": []any{},
			"/compare/main..." + merge:     map[string]string{"status": "identical"},
			"/git/ref/heads/main":          map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": merge}},
		} {
			f.Github.Answer(http.MethodGet, repository+path, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, body)
			})
		}
		apitest.PublishGatedSteps(t, f.Handler, rig.Project, []string{model.GatedStepCriteria})
		verification := rig.Verification(t, ":::check{#"+check+" when=\"default_branch\"}\nThe protected branch passes its authored check.\n:::\n")
		apitest.ApproveVersion(t, f.Handler, verification, "alice", 1)
		key := workflowstore.GeneratedProductionTaskKey(plan.Generation, sourceKey)
		offered := apitest.TaskSlotIn(t, f.Workflow(t), key)
		if plan.ProductionCheckRole != "tester" || offered.Role != "tester" || !offered.Ready || offered.Attempt != "" ||
			offered.Serves == nil || *offered.Serves != sourceKey || offered.MergeOccurrence == nil || *offered.MergeOccurrence == "" {
			t.Fatalf("the protected delivery did not offer its configured production check: %+v", offered)
		}
		occurrence := *offered.MergeOccurrence
		attempt := testserver.TakeGeneratedRolesTask(t, f, offered)
		tester := f.Worker(t, "session-assigned-production-tester")
		launchPath := "/runs/" + attempt + "/launches/1"
		launchReadiness := f.LaunchRevision(t, attempt)
		confirmed, binding := f.LaunchAt(t, attempt, tester, merge)
		apitest.WantStatus(t, "confirm the generated production launch at the protected merge", confirmed, http.StatusOK)
		requireOutstandingProduction := func(stage string) {
			t.Helper()
			current := f.Workflow(t)
			slot := apitest.TaskSlotIn(t, current, key)
			row := apitest.TaskAttemptIn(t, current, attempt)
			if slot.Attempt != attempt || slot.TeamRun != f.Team || slot.MergeOccurrence == nil || *slot.MergeOccurrence != occurrence ||
				!row.Current || row.TaskKey != key || row.Report != nil || len(row.Launches) != 1 ||
				!slices.Equal(row.Inputs, []workflowstore.AttemptInput{{Attempt: source}}) {
				t.Fatalf("%s: production custody changed or acquired a report: slot=%+v attempt=%+v", stage, slot, row)
			}
			launch, err := workflowstore.ReadRunLaunch(t.Context(), f.Database.Pool, rig.Issue, attempt, 1)
			if err != nil || launch.Run != attempt || launch.Number != 1 || launch.BindingID != binding || launch.Session != tester.Token ||
				launch.Retired || !launch.DurableReports || launch.ReadinessRevision != launchReadiness || launchReadiness <= 0 ||
				launch.Placement == nil || launch.Placement.Repository != repo || launch.Placement.PullRequest != pull || launch.Placement.Revision != merge {
				t.Fatalf("%s: exact production launch for %s changed or was not at %s: %+v (%v)", stage, attempt, merge, launch, err)
			}
			eligible := apitest.DecodeBody[report.TaskLaunchEligibility](t, apitest.WantStatus(t, "reread the signed production worker's launch",
				f.Call(t, http.MethodGet, launchPath+"?task="+url.QueryEscape(key), tester, nil), http.StatusOK))
			if !eligible.Eligible {
				t.Fatalf("%s: bound production launch is not eligible: %+v", stage, eligible)
			}
			t.Logf("%s: task=%s occurrence=%s attempt=%s team=%s launch=%d session=%s binding=%s readiness_revision=%d placement_revision=%s accepted_report=absent",
				stage, key, occurrence, attempt, slot.TeamRun, launch.Number, launch.Session, launch.BindingID, launch.ReadinessRevision, launch.Placement.Revision)
		}
		requireOutstandingProduction("after signed take and launch confirmation")
		if before := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, rig.Issue), check); len(before.Results) != 0 || before.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("authored check had a result at assignment: %+v", before)
		}

		author := f.Worker(t, "session-authored-check-main")
		result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the signed authored check at the protected merge",
			f.Call(t, http.MethodPost, "/results", author, apitest.ResultBody(check, "pass", merge, map[string]any{"role": ""})), http.StatusCreated)).Result
		standing := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, rig.Issue), check).PassStands
		if result.ID == "" || result.CheckArtifactID != verification || result.CheckBlockID != check || result.CommitSHA != merge ||
			result.Session != author.Token || standing.Answer != model.PassStandsYes || standing.Commit != merge ||
			!slices.Equal(standing.Results, []string{result.ID}) {
			t.Fatalf("the authored check did not stand at %s: result=%+v standing=%+v", merge, result, standing)
		}
		t.Logf("signed authored result: check=%s verification=%s result=%s session=%s commit=%s pass_stands=%s",
			check, verification, result.ID, result.Session, result.CommitSHA, standing.Answer)
		requireOutstandingProduction("after the authored pass stands")

		refused := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
		testserver.WantCloseRefused(t, refused, apicode.CloseCheckPending, key)
		state := rig.CloseState(t, rig.Daemon)
		if state.State != "open" || rig.Events(t, "issue.closed") != 0 || len(state.Blockers) != 1 ||
			state.Blockers[0].Rule != apicode.CloseCheckPending.Name() || !slices.Equal(state.Blockers[0].Keys, []string{key}) {
			t.Fatalf("the reportless production occurrence was not the only Close blocker: %+v", state)
		}
		t.Logf("signed Close held with zero issue.closed events: HTTP %d %s", refused.Code, refused.Body.String())
		requireOutstandingProduction("after refused Close")

		facts := report.Facts{Summary: "Production checked the protected delivery", Commit: head, Verdict: "pass", Body: "{}"}
		wrong := f.Submit(t, attempt, binding, tester, facts)
		apitest.RequireRefused(t, wrong, http.StatusBadRequest, apicode.RunReportInput.Name())
		if !strings.Contains(wrong.Body.String(), "must name its recorded merge commit "+merge) {
			t.Fatalf("wrong-revision report did not name the required protected commit: %s", wrong.Body.String())
		}
		t.Logf("wrong-revision signed report: HTTP %d %s", wrong.Code, wrong.Body.String())
		requireOutstandingProduction("after the wrong-revision report was refused")
		facts.Commit = merge
		receipt := f.ReportFor(t, attempt, binding, tester, facts)
		row := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		if !receipt.ForLaunch(rig.Issue, attempt, 1, tester.Token) || row.Report == nil || row.Report.ID != receipt.ID ||
			row.Report.Commit != merge || !row.PassStands || row.Decision != report.TaskPass {
			t.Fatalf("the exact production report did not stand for the assigned attempt: %+v", row)
		}
		t.Logf("signed production report accepted: attempt=%s launch=%d receipt=%s commit=%s", attempt, row.Report.Launch, receipt.ID, row.Report.Commit)

		request, revision := uuid.NewString(), rig.Revision(t)
		closed := rig.Close(t, rig.Daemon, request, revision)
		answer := testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
		records := rig.CloseRecords(t)
		replayed := rig.Close(t, rig.Daemon, request, revision)
		mark := rig.ClosedMark(t)
		if !sameCloseRecord(replayed, closed) || rig.CloseRecords(t) != records || rig.Events(t, "issue.closed") != 1 ||
			mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
			t.Fatalf("Close or replay lost its single verified transition: request=%s event=%+v replay=%d %s", request, mark, replayed.Code, replayed.Body.String())
		}
		t.Logf("signed Close verified exactly once and replay returned identical status and body: request=%s revision=%d HTTP %d",
			request, answer.Revision, replayed.Code)
	})
	t.Run("a cancelled production check holds nothing", func(t *testing.T) {
		t.Parallel()
		rig := setup(t, "VCLPD")
		rig.ProtectedMerge(t, 71)
		apitest.SeedExec(t, rig.Database, "cancel the production checks",
			`update workflow_task_slots set cancelled = true where issue_key = $1 and task_key = any($2)`, rig.Issue, []string{rig.work, rig.extra})
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
}

const (
	containedIntermediatePull = 70
	containedTerminalPull     = 72
)

type containedClose struct {
	testserver.CloseRig
	parent, terminalIssue, commit string
}

func newContainedClose(t *testing.T, project string, tracer pgx.QueryTracer) containedClose {
	t.Helper()
	return containedCloseOf(t, testserver.NewTracedCloseRig(t, project, tracer))
}

func containedCloseOf(t *testing.T, child testserver.CloseRig) containedClose {
	t.Helper()
	parent := child
	parent.Issue = apitest.IssueOfProject(t, child.Handler, child.Project, "The parent delivering the child's work", apitest.CloseDocumentCheck)
	terminalIssue := apitest.IssueOfProject(t, child.Handler, child.Project, "The issue owning the protected pull", apitest.CloseDocumentCheck)
	apitest.WantStatus(t, "attach the original child", apitest.DispatchRequest(t, child.Handler, http.MethodPatch, "/api/v1/issues/"+child.Issue,
		map[string]string{"parent": parent.Issue}, "alice"), http.StatusOK)
	apitest.PublishGatedSteps(t, child.Handler, child.Project, []string{model.GatedStepCriteria})
	child.ApproveVerification(t, ":::check{#d1 when=\"after_merge\"}\nThe protected merge contains the child's work.\n:::\n")
	apitest.WantStatus(t, "select the child's work without a separate pull", child.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": false})},
	}), http.StatusOK)
	apitest.WantStatus(t, "select the parent's delegation and delivery", parent.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{apitest.CloseTask("delegate", map[string]any{"child_issue": child.Issue, "merges": false}), apitest.CloseTask("deliver", map[string]any{"merges": true})},
	}), http.StatusOK)

	childCommit := strings.Repeat("8", 40)
	childAttempt, childReceipt := uuid.NewString(), uuid.NewString()
	child.SeedAttempt(t, "work", childAttempt, childReceipt, "null")
	apitest.SeedExec(t, child.Database, "accept a child result with no pull", `update workflow_run_reports
		set commit_id = $2, task_decision = 'pass', result_pull_request = null, pull_repository_id = null, pull_request_id = null
		where id = $1`, childReceipt, childCommit)
	apitest.SeedExec(t, child.Database, "record the child's exact repository placement", `update workflow_run_launches
		set placement = $3 where issue_key = $1 and run_id = $2 and launch = 1`, child.Issue, childAttempt,
		report.Placement{Repository: apitest.CloseRepo, Revision: childCommit})
	deliveryAttempt := uuid.NewString()
	parent.SeedAttempt(t, "deliver", deliveryAttempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, containedIntermediatePull))
	input := report.TaskDependencyResult{Issue: child.Issue, TaskKey: "default/work", Attempt: childAttempt, Repository: apitest.CloseRepo, Revision: childCommit}
	apitest.SeedExec(t, child.Database, "bind the parent's delivery to the accepted child revision", `update workflow_task_attempts
		set task = jsonb_set(task, '{dependency_inputs}', $3::jsonb) where issue_key = $1 and id = $2`,
		parent.Issue, deliveryAttempt, []report.TaskDependencyResult{input})
	return containedClose{CloseRig: child, parent: parent.Issue, terminalIssue: terminalIssue, commit: childCommit}
}

func (c containedClose) store(ctx context.Context, issue string, number int, head, merge string) error {
	at := time.Now().UTC()
	pull := delivery.PullRequestHead{Repo: apitest.CloseRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
		BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		VerifiedHeadRepository: apitest.CloseRepo, EventAt: &at, CheckedAt: &at}
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
	}
	return delivery.UpsertPullRequestHead(ctx, c.Database.Pool, api.ServerDepsForTest(c.Served).Events, apitest.WithTestPullIDs(pull))
}

func (c containedClose) observe(t *testing.T, issue string, number int, head, merge string) {
	t.Helper()
	if err := c.store(t.Context(), issue, number, head, merge); err != nil {
		t.Fatalf("record %s#%d for %s: %v", apitest.CloseRepo, number, issue, err)
	}
}

func (c containedClose) holds(t *testing.T, commit string, held ...string) {
	t.Helper()
	apitest.SeedExec(t, c.Database, "the commits that "+commit+" holds", `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		select $1, $2, sha, true, now() from unnest($3::text[]) held(sha)`, apitest.CloseRepo, commit, held)
}

func (c containedClose) pass(t *testing.T, commit string) {
	t.Helper()
	testserver.RecordAfterMerge(t, c.Handler, c.Issue, "dispatch://"+c.Issue+"/artifact/verification-md#b-d1", "tester", "pass", commit)
}

func TestAVerifiedChildCloseUsesTheTerminalPullOfItsParentsJoinedMerge(t *testing.T) {
	t.Parallel()
	child := newContainedClose(t, "VCLCJ", nil)
	child.observe(t, child.terminalIssue, containedTerminalPull, apitest.IntegrationCommit, "")
	child.observe(t, child.parent, containedIntermediatePull, apitest.HeadCommit, apitest.IntegrationCommit)
	child.pass(t, apitest.IntegrationCommit)
	testserver.WantCloseRefused(t, child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t)), apicode.CloseCheckPending, "d1")

	child.observe(t, child.terminalIssue, containedTerminalPull, apitest.IntegrationCommit, apitest.MergeCommit)
	child.holds(t, apitest.MergeCommit, child.commit)
	apitest.WantBases(t, "the child's check uses the terminal pull's protected merge", apitest.ReadAfterMerge(t, child.Handler, child.Issue)["d1"],
		apitest.BranchBasis("main", apitest.MergeCommit))
	testserver.WantCloseRefused(t, child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t)), apicode.CloseCheckPending, "d1")
	child.pass(t, apitest.MergeCommit)
	request := uuid.NewString()
	testserver.WantClosed(t, child.Close(t, child.Daemon, request, child.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := child.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
		t.Fatalf("the child's close mark = %+v, want verified for request %s", mark, request)
	}
}

// With no GitHub reader, Dispatch cannot ask whether the parent's protected merge holds the child's
// accepted commit, so the child's after_merge check compares with nothing because Dispatch holds
// no reader, and not for a failed read, on the v1 results read and the v2 checks read alike. The
// child's pass is unknown for that reason, and the check's pass_stands unknown for read_failed, as
// a failed read leaves it.
func TestAChildCheckOfAParentsJoinedMergeComparesNothingWithNoGitHubReader(t *testing.T) {
	t.Parallel()
	child := containedCloseOf(t, testserver.NewCloseRigWithNoGitHubReader(t, "VCLCN"))
	if api.ServerDepsForTest(child.Served).ResultsGitHubForAPI() != nil {
		t.Fatalf("the fixture holds a GitHub reader, want the deployment that holds none")
	}
	child.observe(t, child.terminalIssue, containedTerminalPull, apitest.IntegrationCommit, "")
	child.observe(t, child.parent, containedIntermediatePull, apitest.HeadCommit, apitest.IntegrationCommit)
	child.observe(t, child.terminalIssue, containedTerminalPull, apitest.IntegrationCommit, apitest.MergeCommit)
	check := "dispatch://" + child.Issue + "/artifact/verification-md#b-d1"
	pass := testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "pass", apitest.MergeCommit)
	for _, read := range []struct {
		route   string
		results apitest.IssueResults
	}{
		{"GET /api/v1/issues/{key}/results", apitest.ReadResults(t, child.Handler, child.Issue)},
		{"GET /api/v2/issues/{key}/checks", testserver.ReadChecksV2(t, child.Handler, child.Issue)},
	} {
		apitest.ComparedNothing(t, read.results, "d1", model.ReasonNoGitHubReader, model.PassStandsUnknown)
		if stood := apitest.CheckOf(t, read.results, "d1").PassStands; stood.Reason != model.PassStandsReasonReadFailed {
			t.Errorf("%s: the check answers pass_stands %+v, want unknown for %s", read.route, stood, model.PassStandsReasonReadFailed)
		}
		stands := apitest.StandsAt(t, read.results, "d1", pass, read.route+": the child's pass", model.CommitUnknown, false)
		if stands.Reason != model.ReasonNoGitHubReader || stands.Repo != "" {
			t.Errorf("%s: the child's pass stands %+v, want unknown for %s in the issue's own repository", read.route, stands, model.ReasonNoGitHubReader)
		}
	}
}

func TestARequiredProductionCheckHoldsVerifiedChildClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project string }{
		{"pending report keeps the tester live", "R22P"},
		{"pass and fail retain their check outcome", "R22F"},
		{"repeated close preserves the recorded check", "R22R"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			parent := rig.RouteTour.Issue(t)
			apitest.WantStatus(t, "record the production check's parent",
				apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
					map[string]any{"parent": parent.Key}, "alice"), http.StatusOK)
			rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully.")+"\n"+apitest.CloseDocumentCheck)
			apitest.WantStatus(t, "register the merging task",
				rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})}}), http.StatusOK)
			mergeAttempt := uuid.NewString()
			rig.SeedAttempt(t, "work", mergeAttempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "k1", "pass", apitest.HeadCommit)
			rig.PassStands(t, "k1", model.PassStandsYes)
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			rig.PassStands(t, "d1", model.PassStandsYes)
			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
			if err != nil || workflow.Plan == nil {
				t.Fatalf("read the child's selected plan: %v", err)
			}
			check := workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/work")
			apitest.SeedExec(t, rig.Database, "retain the required production check",
				`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, rig.Issue, check)
			before := rig.Events(t, "issue.closed")
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, check)
			rig.SeedProductionCheck(t, check, mergeAttempt, "fail", apitest.MergeCommit)
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed, check)
			if closed := rig.Events(t, "issue.closed"); closed != before {
				t.Fatalf("the pending or failed check emitted %d child closes, want %d", closed, before)
			}
			rig.SeedProductionCheck(t, check, mergeAttempt, "pass", apitest.MergeCommit)
			request := uuid.NewString()
			revision := rig.Revision(t)
			closed := rig.Close(t, rig.Daemon, request, revision)
			testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
			replay := rig.Close(t, rig.Daemon, request, revision)
			if !sameCloseRecord(closed, replay) || rig.Events(t, "issue.closed") != before+1 {
				t.Fatalf("replaying verified child close changed the record or emitted another close")
			}
		})
	}
}

func TestAVerifiedCloseConfirmsOnlyTheDeployProgramsItsChecksRead(t *testing.T) {
	t.Parallel()
	const deployed = "9d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
	for _, moves := range []bool{false, true} {
		t.Run("another program deploys at each confirmation "+strconv.FormatBool(moves), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "DEPLOYS")
			record := func(program, commit string, at time.Time) {
				t.Helper()
				if _, created, err := delivery.RecordDeploy(t.Context(), rig.Database.Pool, (*api.ServerDepsForTest(rig.Served)).Events, model.Deploy{
					Repo: apitest.CloseRepo, Program: program, Commit: commit, DeployedAt: at,
					Source: "route", RecordedBy: model.Actor{Kind: "user", ID: "alice"},
				}); err != nil || !created {
					t.Fatalf("record a deploy of %s at %s: %v, created %t", program, commit, err, created)
				}
			}
			apitest.CloseCheckDocument(t, rig.Handler, rig.Issue, apitest.CiCheckBlock("d1", closeLiveCheck))
			rig.ProtectedMerge(t, 12)
			record("api", deployed, time.Now().Add(-2*time.Hour))
			record("worker", deployed, time.Now().Add(-time.Hour))
			apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", deployed, true)
			closeHolds(t, rig.Database, apitest.CloseRepo, deployed, apitest.MergeCommit, true)
			testserver.CloseCheckResult(t, rig.Handler, rig.Issue, "d1", "pass", deployed)
			if moves {
				var deploys atomic.Int64
				(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
					record("api", fmt.Sprintf("%040d", deploys.Add(1)), time.Now())
					return nil
				}
			}
			testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		})
	}
}

func TestAVerifiedCloseReadsADefaultBranchWithoutMovingItsRevision(t *testing.T) {
	t.Parallel()
	const (
		project    = "READS"
		olderHead  = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		olderMerge = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	var answered atomic.Bool
	repositoryID, _ := apitest.TestPullIDs(apitest.CloseRepo, 11)
	broker := ciphertokentest.NewStubBroker(t)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}, apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
		if !answered.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"message":"repository metadata temporarily unavailable"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, apitest.CloseRepo)
	}})
	options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
	issue := testserver.IssueInRepository(t, handler, project, apitest.CloseRepo, "A verified close across a default branch GitHub now names")
	apitest.SeedExec(t, database, "the merge window's recorded default branch of "+apitest.CloseRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'trunk', 'base', '{}', now()) on conflict (repo) do update set default_branch = 'trunk'`, apitest.CloseRepo)
	caller := testserver.NewBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
	rig := testserver.CloseRig{RouteTour: tour, Project: project, Issue: issue.Key, Daemon: testserver.TourCaller{Token: token, Broker: caller}}
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CloseDocumentCheck+"\n:::check{#d2 when=\"default_branch\"}\nNo result is recorded for this check.\n:::\n")
	for _, merged := range []struct {
		number            int
		head, merge, base string
	}{{11, olderHead, olderMerge, "trunk"}, {12, apitest.HeadCommit, apitest.MergeCommit, "main"}} {
		repo, pull := apitest.TestPullIDs(apitest.CloseRepo, merged.number)
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, (*api.ServerDepsForTest(served)).Events, delivery.PullRequestHead{
			Repo: apitest.CloseRepo, Number: merged.number, HeadSHA: merged.head, HeadRef: "legion/work", BaseRef: merged.base,
			PullRepositoryID: repo, PullRequestID: pull, State: "merged", MergeCommitSHA: merged.merge,
			IssueKey: &rig.Issue, AttributionComplete: true, AttributionSource: "title",
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", apitest.CloseRepo, merged.number),
		}); err != nil {
			t.Fatalf("record merged #%d: %v", merged.number, err)
		}
		apitest.VerifyFixturePullRepository(t, database, apitest.CloseRepo, merged.number)
	}
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	finalized := rig.Events(t, delivery.FinalizedEventType)
	answered.Store(true)
	before := rig.Revision(t)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), before), apicode.CloseCheckPending)
	if after := rig.Revision(t); after != before {
		t.Errorf("the close's read moved %s from revision %d to %d", rig.Issue, before, after)
	}
	if got := rig.Events(t, delivery.FinalizedEventType); got != finalized {
		t.Errorf("the close's read appended %d finalized events to %s, want none", got-finalized, rig.Issue)
	}
}

func TestAVerifiedCloseReturnsTheAnswerItsRequestGotDuringItsReadAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no_other_answer", "another_copy_answered_during_the_read"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const (
				project = "COPIES"
				reason  = "Another copy of this request answered first."
			)
			var answer atomic.Pointer[func()]
			var compared atomic.Bool
			broker := ciphertokentest.NewStubBroker(t)
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
				if base == "main" && head == apitest.MergeCommit {
					if record := answer.Load(); record != nil && compared.CompareAndSwap(false, true) {
						(*record)()
					}
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			})
			options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
			issue := testserver.IssueInRepository(t, handler, project, apitest.CloseRepo, "A verified close another copy of its request answers")
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": "An issue whose close records the caller", "spec": "A spec\n"}, "alice")
			apitest.RequireTaken(t, "create the issue whose close records the caller", created, http.StatusCreated)
			other := apitest.DecodeBody[model.Issue](t, created)
			apitest.SeedExec(t, database, "the default branch of "+apitest.CloseRepo,
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.CloseRepo)
			caller := testserver.NewBrokerCaller(t)
			token := "a-close-daemon-token-" + project
			tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
			rig := testserver.CloseRig{RouteTour: tour, Project: project, Issue: issue.Key, Daemon: testserver.TourCaller{Token: token, Broker: caller}}
			rig.ApproveVerification(t, apitest.CloseDocumentCheck)
			rig.ProtectedMerge(t, 12)
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			stored := func() int64 {
				return apitest.CountRows(t, database, `select count(*) from branch_commits where repo = lower($1) and sha = $2`, apitest.CloseRepo, apitest.MergeCommit)
			}
			if got := stored(); got != 0 {
				t.Fatalf("premise: storage holds %d branch answers of %s before the close, want none", got, apitest.MergeCommit)
			}
			request, revision := uuid.NewString(), rig.Revision(t)
			if name == "another_copy_answered_during_the_read" {
				named := testserver.CloseRig{RouteTour: tour, Project: project, Issue: other.Key, Daemon: rig.Daemon}
				stale := uuid.NewString()
				testserver.WantCloseRefused(t, named.Close(t, rig.Daemon, stale, named.Revision(t)+1000), apicode.CloseRevisionStale)
				record := func() {
					if _, err := database.Pool.Exec(context.Background(), `insert into issue_close_requests
						(issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, children, request_reason)
						select $1, $2, $3, actor, outcome, code, $4, $3, '[]'::jsonb, request_reason
						from issue_close_requests where request_id = $5`, rig.Issue, request, revision, reason, stale); err != nil {
						t.Errorf("record another copy's answer: %v", err)
					}
				}
				answer.Store(&record)
			}
			response := rig.Close(t, rig.Daemon, request, revision)
			if name == "no_other_answer" {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				return
			}
			if !compared.Load() {
				t.Fatalf("premise: the close never compared %s with main: %d %s", apitest.MergeCommit, response.Code, response.Body.String())
			}
			testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale, reason)
			if got := stored(); got != 0 {
				t.Errorf("the close returned the answer another copy of its request recorded, but stored %d branch answers of %s first", got, apitest.MergeCommit)
			}
			if got := rig.Status(t); got == "done" {
				t.Errorf("the close returned another copy's refusal but left %s done", rig.Issue)
			}
		})
	}
}
