//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stubJudge struct {
	calls   int
	last    core.RuleStepForTest
	atCall  *core.RuleAtCallForTest
	refusal error
	reads   bool
}

func (judge *stubJudge) judge(_ *core.Server, ctx context.Context, q core.QueryerForTest, _ core.RuleCallerForTest, step core.RuleStepForTest) (*core.RuleAtCallForTest, error) {
	judge.calls++
	judge.last = step
	if judge.reads {
		var one int
		if err := q.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
			return nil, err
		}
	}
	return judge.atCall, judge.refusal
}

func TestJudgeStepRunsTheChecksInTheCallsOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const readOnly = "a-read-only-token"
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	open := rig.Issue(t, apitest.BrokerTestProject, "An open issue", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "A private issue", nil)
	closed := rig.Issue(t, apitest.PrivateTestProject, "A closed private issue", nil)
	deleted := apitest.EmptyDocument(t, rig.Handler, private, "Deleted notes").ID
	apitest.MarkDeleted(t, rig.Database, deleted, 1)
	apitest.CloseIssue(t, rig.Handler, closed)
	rig.MakePrivate(t)

	routes := map[string]*core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		routes[route.Method+" "+route.Pattern] = &route
	}
	planned := func(name string, values core.StepPathForTest, body string) api.PlannedStepForTest {
		route, mounted := routes[name]
		if !mounted {
			t.Fatalf("the table mounts no %s", name)
		}
		return *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{Route: route, Path: route.Pattern, Values: values, Body: []byte(body)})
	}

	var capability *http.Request
	api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { capability = r })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v2/me/capability-checks", nil))
	callerOf := func(name string, request *http.Request) core.RuleCallerForTest {
		caller, err := testserver.CheckCaller(rig.Served, request)
		if err != nil {
			t.Fatalf("resolve %s: %v", name, err)
		}
		return caller
	}
	const path = "/api/v2/me/capability-checks"
	readOnlyCaller := callerOf("the read-only token", rig.Caller.Presenting(t, http.MethodPost, path, readOnly, nil))
	scoped := callerOf("the token that names its own project", rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, nil))
	outsider := callerOf("a person who does not read the private project", apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, nil, "", ""), "bob"))
	owner := callerOf("the private project's owner", apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, nil, "", ""), apitest.BrokerTestPerson))
	hiddenScoped := callerOf("a token naming the private project for a person who does not read it",
		rig.Caller.Presenting(t, http.MethodPost, path, rig.NamingTokenOf("bob"), nil))

	judge := &stubJudge{}
	judged := func(caller core.RuleCallerForTest, step api.PlannedStepForTest) (verdict core.CapabilityStepAnswerForTest, err error) {
		t.Helper()
		testserver.WithCheckTx(t, rig.Served, caller, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
			if verdict, err = api.ServerJudgeStepForTest(rig.Served, ctx, tx, capability, caller, step, judge.judge); err != nil {
				return
			}
			var one int
			if err := tx.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
				t.Errorf("the check's transaction after the step: %v, want it usable for the next one", err)
			}
		})
		return verdict, err
	}
	verdictOf := func(what string, caller core.RuleCallerForTest, step api.PlannedStepForTest) core.CapabilityStepAnswerForTest {
		t.Helper()
		verdict, err := judged(caller, step)
		if err != nil {
			t.Fatalf("%s: judgeStep failed: %v", what, err)
		}
		return verdict
	}
	expect := func(what string, got, want core.CapabilityStepAnswerForTest) {
		t.Helper()
		got.Path = ""
		if got != want {
			t.Errorf("%s: the step is %+v, want %+v", what, got, want)
		}
	}
	const patch, upload, edits, commentEdit = "PATCH /api/v2/issues/{key}", "POST /api/v2/issues/{key}/artifacts", "POST /api/v2/artifacts/{id}/edits", "PATCH /api/v2/comments/{id}"
	title := `{"title":"A new title"}`
	outsideScope := api.DeniedStepForTest(*api.NewHandlerRefusalForTest(api.HandlerRefusalFieldsForTest{Code: apicode.ProjectScope.Name(),
		Message: fmt.Sprintf("this request's credential names project %s, and this write resolves to no project", apitest.BrokerTestProject)}))

	expect("a read-only token about a missing issue",
		verdictOf("read-only", readOnlyCaller, planned(patch, core.StepPathForTest{"key": apitest.MissingIssue}, title)),
		api.DeniedStepForTest(*api.NewHandlerRefusalForTest(api.HandlerRefusalFieldsForTest{Code: apicode.ReadOnlyToken.Name(), Message: theReadOnlyRefusal})))
	expect("a token that names its own project about a missing issue",
		verdictOf("scoped", scoped, planned(patch, core.StepPathForTest{"key": apitest.MissingIssue}, title)), outsideScope)
	expect("a person about a missing issue",
		verdictOf("missing", outsider, planned(patch, core.StepPathForTest{"key": apitest.MissingIssue}, title)), api.UnreadableTargetStepForTest())
	expect("a person about an issue of a project they do not read",
		verdictOf("unreadable", outsider, planned(patch, core.StepPathForTest{"key": private}, title)), api.UnreadableTargetStepForTest())
	if judge.calls != 0 {
		t.Errorf("the route's judge ran %d times for hidden or missing primary issues, want none", judge.calls)
	}

	refusedBody := `{"title":5}`
	expect("a body the decoder refuses, on a target outside the token's project",
		verdictOf("scoped refused body", scoped, planned(patch, core.StepPathForTest{"key": private}, refusedBody)), outsideScope)
	if got := verdictOf("refused body", scoped, planned(patch, core.StepPathForTest{"key": open}, refusedBody)); got.Verdict != api.VerdictAtCallForTest ||
		got.Reason != api.ReasonInputRefusedForTest || got.Input != "title" || got.Code != apicode.InvalidJSON.Name() || got.Message == "" {
		t.Errorf("a body the decoder refuses, within the token's project: the step is %+v, want at-call INPUT_REFUSED %s naming title",
			got, apicode.InvalidJSON.Name())
	}

	uploadBody := `{"name":"more.md","content":"# More"}`
	missingUpload := verdictOf("upload to a missing issue", outsider, planned(upload, core.StepPathForTest{"key": apitest.MissingIssue}, uploadBody))
	expect("an upload to a missing issue", missingUpload, api.UnreadableTargetStepForTest())
	expect("an upload to a closed issue of a project the caller does not read",
		verdictOf("upload closed", outsider, planned(upload, core.StepPathForTest{"key": closed}, uploadBody)), missingUpload)
	expect("an upload to an open issue of a project the caller does not read",
		verdictOf("upload open", outsider, planned(upload, core.StepPathForTest{"key": private}, uploadBody)), missingUpload)
	expect("an upload to a closed issue of a project the caller reads",
		verdictOf("upload closed owner", owner, planned(upload, core.StepPathForTest{"key": closed}, uploadBody)),
		api.DeniedStepForTest(*api.NewHandlerRefusalForTest(api.HandlerRefusalFieldsForTest{Code: apicode.IssueClosed.Name(), Message: "issue is closed"})))
	if judge.calls != 0 {
		t.Errorf("the route's judge ran %d times for uploads refused before the handler, want none", judge.calls)
	}

	edit := `{"ops":[]}`
	expect("a path id that is no id",
		verdictOf("no id", outsider, planned(edits, core.StepPathForTest{"id": "not-a-uuid"}, edit)), api.UnreadableTargetStepForTest())
	expect("a path id that is no id, from a token that names its own project",
		verdictOf("scoped no id", scoped, planned(commentEdit, core.StepPathForTest{"id": "not-a-uuid"}, `{"body":"Edited."}`)), outsideScope)
	missingDocument := verdictOf("missing document", outsider, planned(edits, core.StepPathForTest{"id": "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"}, edit))
	expect("a document no row holds", missingDocument, api.UnreadableTargetStepForTest())
	expect("a deleted document of a project the caller does not read",
		verdictOf("deleted document", outsider, planned(edits, core.StepPathForTest{"id": deleted}, edit)), missingDocument)
	if judge.calls != 0 {
		t.Errorf("the route's judge ran %d times for hidden, missing or invalid primary document ids, want none", judge.calls)
	}

	judge.calls, judge.refusal = 0, core.ErrorfForTest(apicode.ActorSessionMismatch, "the actor names another session")
	expect("the sight gate precedes a handler's pre-read refusal on a hidden issue",
		verdictOf("judge refuses before reading", outsider, planned(patch, core.StepPathForTest{"key": private}, title)), api.UnreadableTargetStepForTest())
	expect("that refusal on a missing issue, which its call answers before its handler's rules",
		verdictOf("judge refuses, missing issue", outsider, planned(patch, core.StepPathForTest{"key": apitest.MissingIssue}, title)), api.UnreadableTargetStepForTest())
	judge.reads = true
	expect("a refusal the route's judge makes after a read, on an issue the caller does not read",
		verdictOf("judge reads first", outsider, planned(patch, core.StepPathForTest{"key": private}, title)), api.UnreadableTargetStepForTest())
	if judge.calls != 0 {
		t.Errorf("the route's judge ran %d times behind the sight gate, want none", judge.calls)
	}
	judge.reads = false
	expect("a scoped-list write preserves a handler refusal before its unreadable row read",
		verdictOf("scoped judge refuses before reading", hiddenScoped, planned(patch, core.StepPathForTest{"key": private}, title)),
		api.DeniedStepForTest(*api.NewHandlerRefusalForTest(api.HandlerRefusalFieldsForTest{Code: apicode.ActorSessionMismatch.Name(), Message: "the actor names another session"})))
	judge.reads = true
	expect("a scoped-list write's unreadable row precedes a later handler refusal",
		verdictOf("scoped judge reads first", hiddenScoped, planned(patch, core.StepPathForTest{"key": private}, title)), api.UnreadableTargetStepForTest())
	if judge.calls != 2 {
		t.Errorf("the scoped-list write ran its route's judge %d times, want twice", judge.calls)
	}
	judge.calls, judge.refusal, judge.reads = 0, nil, false

	judge.refusal = core.ErrorfForTest(apicode.IssueClosed, "issue is closed")
	expect("a refusal of the route's judge",
		verdictOf("judge refuses", owner, planned(patch, core.StepPathForTest{"key": open}, title)),
		api.DeniedStepForTest(*api.NewHandlerRefusalForTest(api.HandlerRefusalFieldsForTest{Code: apicode.IssueClosed.Name(), Message: "issue is closed"})))
	if judge.calls != 1 || core.RuleStepPathForTest(&judge.last).PathValue("key") != open || core.RuleStepDecodedForTest(&judge.last) == nil || !core.V2RequestBodyReadForTest(core.RuleStepDecodedForTest(&judge.last)) {
		t.Errorf("the route's judge ran %d times, last on %+v, want once, on the step's key and decoded body", judge.calls, judge.last)
	}
	judge.refusal, judge.atCall = nil, core.RuleAtCallOfForTest(apicode.PreconditionFailed, "the document's text moved")
	expect("a rule the judge cannot judge",
		verdictOf("judge at call", owner, planned(patch, core.StepPathForTest{"key": open}, title)),
		api.AtCallStepForTest(core.RuleAtCallOfForTest(apicode.PreconditionFailed, "the document's text moved")))
	judge.atCall = nil
	expect("a step no check refuses", verdictOf("allowed", owner, planned(patch, core.StepPathForTest{"key": open}, title)), api.AllowedStepForTest())
	judge.refusal = core.ErrorfForTest(apicode.InternalError, "the judge failed")
	if verdict, err := judged(owner, planned(patch, core.StepPathForTest{"key": open}, title)); err == nil {
		t.Errorf("a judge that failed: the step is %+v, want the check's own failure", verdict)
	}
}

func TestAStatusChangeDryRunIsJudgedByTheCloseChecksAsItsWriteAnswersThem(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], "person-broker")
	for _, row := range []issuePatchRow{
		{name: "a dry run whose repository moves the basis of its checks", issue: matrixUnruledIssue(matrixUnruledBasisMoves),
			body:    map[string]any{"status": "done", "dry_run": true, "repo": matrixElsewhereRepo},
			verdict: "denied", code: "ISSUE_CLOSE_BASIS_CHANGED", status: http.StatusConflict, refusal: "ISSUE_CLOSE_BASIS_CHANGED"},
		{name: "a dry run of a merged issue whose check has no result", issue: matrixUnruledIssue(matrixUnruledChecksStatusChange),
			body:    map[string]any{"status": "done", "dry_run": true},
			verdict: "at-call", code: apitest.CloseCheckNotPassing, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: apitest.CloseCheckNotPassing},
		{name: "a dry run that closes a merged child whose check has no result", issue: matrixUnruledIssue(matrixUnruledChecksParent),
			body:    map[string]any{"status": "done", "dry_run": true, "include_children": true},
			verdict: "at-call", code: apitest.CloseCheckNotPassing, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: apitest.CloseCheckNotPassing},
		{name: "a dry run of a merged issue whose check passes", issue: matrixUnruledIssue(matrixUnruledPassingStatusChange),
			body:    map[string]any{"status": "done", "dry_run": true},
			verdict: "at-call", code: apitest.CloseCheckNotPassing, reason: "RULE_AT_CALL", status: http.StatusOK},
		{name: "a dry run of a merged issue whose check cannot be read", issue: matrixUnruledIssue(matrixUnruledUnreadStatusChange),
			body:    map[string]any{"status": "done", "dry_run": true},
			verdict: "at-call", code: apitest.CloseCheckNotPassing, reason: "RULE_AT_CALL", status: http.StatusServiceUnavailable, refusal: apitest.CloseCheckUnreadable},
		{name: "a dry run of an issue with a check and no merged pull request", issue: matrixUnruledIssue(matrixUnruledUnmergedStatusChange),
			body:    map[string]any{"status": "done", "dry_run": true},
			verdict: "allowed", status: http.StatusOK},
	} {
		row.Run(t, rig)
	}
}

type unsettledCloseRow struct {
	issuePatchRow
	edit  string
	ahead *int
}

func newUnsettledMatrixRig(t *testing.T) capabilityMatrixRig {
	t.Helper()
	family := capabilityMatrixFamilies["issues"]
	serving := family.options
	family.options = func(t *testing.T) testserver.TestServerOptions {
		options := serving(t)
		options.Settle, options.BrowserPeers = apitest.PastTheRun, true
		return options
	}
	return newCapabilityMatrixRig(t, family, "person-broker")
}

func (row unsettledCloseRow) Run(t *testing.T, rig capabilityMatrixRig) {
	t.Helper()
	var sequences []int
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		read := func() model.Issue {
			answer := twin.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+row.issue, nil))
			apitest.RequireTaken(t, row.name+": read "+row.issue, answer, http.StatusOK)
			return apitest.DecodeBody[model.Issue](t, answer)
		}
		if row.edit != "" {
			apitest.WriteBrowserDocument(t, twin.Deps.Docs.(*docs.Service), read().PrimaryArtifactID, row.edit)
			testwait.Until(t, row.name+": the row of the settlement that "+row.issue+" owes", func() (bool, bool) {
				var owed bool
				if err := twin.Database.Pool.QueryRow(t.Context(), `
					select exists (select from doc_settlements_pending p join artifacts a on a.id = p.artifact_id where a.issue_key = $1)
				`, row.issue).Scan(&owed); err != nil {
					t.Fatalf("%s: read the settlement that %s owes: %v", row.name, row.issue, err)
				}
				return owed, owed
			})
		}
		sequences = append(sequences, read().LastSeq)
	}
	if sequences[0] != sequences[1] {
		t.Fatalf("%s: %s stands at sequence %d where it is checked and %d where it is called, want one", row.name, row.issue, sequences[0], sequences[1])
	}
	if row.ahead != nil {
		row.body["expected_sequence"] = sequences[0] + *row.ahead
	}
	row.issuePatchRow.Run(t, rig)
}

const unsettledEdit = "An edit no version holds yet.\n"

func TestAnUpdateThatClosesAtOrPastTheCurrentSequenceIsJudgedAtCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	const changed, moves = "ISSUE_CHANGED", "ISSUE_CLOSE_BASIS_CHANGED"
	rig := newUnsettledMatrixRig(t)
	for _, row := range []unsettledCloseRow{
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, an edit pending", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: changed}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, no edit pending", issue: matrixIssue(matrixPriorityTwo),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(1), issuePatchRow: issuePatchRow{name: "the sequence the settlement reaches", issue: matrixIssue(matrixFreeClaim),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusOK}},
		{ahead: new(1), issuePatchRow: issuePatchRow{name: "a sequence past the current one, no edit pending", issue: matrixIssue(matrixMoved),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: changed}},
		{edit: unsettledEdit, ahead: new(-1), issuePatchRow: issuePatchRow{name: "a stale sequence", issue: matrixIssue(matrixLabelCap),
			body: map[string]any{"status": "done"}, verdict: "denied", code: changed, status: http.StatusConflict, refusal: changed}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, the checks' basis moved", issue: matrixUnruledIssue(matrixUnruledBasisMoves),
			body: map[string]any{"status": "done", "repo": matrixElsewhereRepo}, verdict: "denied", code: moves, status: http.StatusConflict, refusal: moves}},
		{ahead: new(1), issuePatchRow: issuePatchRow{name: "a sequence past the current one, the checks' basis moved", issue: matrixUnruledIssue(matrixUnruledBasisMoves),
			body: map[string]any{"status": "done", "repo": matrixElsewhereRepo}, verdict: "denied", code: changed, status: http.StatusConflict, refusal: changed}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence of a closed issue", issue: matrixIssue(matrixClosed),
			body: map[string]any{"status": "done"}, verdict: "denied", code: "ISSUE_CLOSED", status: http.StatusConflict, refusal: "ISSUE_CLOSED"}},
		{ahead: new(1), issuePatchRow: issuePatchRow{name: "a sequence past the current one of a closed issue", issue: matrixIssue(matrixClosed),
			body: map[string]any{"status": "done"}, verdict: "denied", code: changed, status: http.StatusConflict, refusal: changed}},
	} {
		row.Run(t, rig)
	}
}

func TestAStatusChangeToDoneAtTheCurrentSequenceIsJudgedAtCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	const changed, conflict = "ISSUE_CHANGED", "PARENT_STATUS_CONFLICT"
	rig := newUnsettledMatrixRig(t)
	for _, row := range []unsettledCloseRow{
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, an edit pending", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: changed}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, a child unlinked and an edit pending", issue: matrixIssue(matrixUnlinkParent),
			body: map[string]any{"status": "done", "unlink_children": true}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: changed}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, no edit pending", issue: matrixIssue(matrixCascadeParent),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: changed, reason: "RULE_AT_CALL", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(1), issuePatchRow: issuePatchRow{name: "the sequence the settlement would reach", issue: matrixIssue(matrixFreeClaim),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "denied", code: changed, status: http.StatusConflict, refusal: changed}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "a dry run at the current sequence", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done", "dry_run": true}, verdict: "allowed", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, an open child its caller may not read", issue: matrixIssue(matrixPrivateChildParent),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "denied", code: conflict, status: http.StatusConflict, refusal: conflict}},
	} {
		row.Run(t, rig)
	}
}

func TestACloseThatOwesASettlementIsJudgedAtCallForTheAskItMayOpen(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	const firstAsk = `:::ask{#first-ask urgency="low" multiple="false"}` + "\nWhich key do we rotate first?\n:::\n"
	for _, body := range []map[string]any{{"status": "done"}, {"status": "done", "include_children": true}} {
		for _, row := range []unsettledCloseRow{
			{issuePatchRow: issuePatchRow{name: "no settlement owed", verdict: "allowed"}},
			{edit: firstAsk, issuePatchRow: issuePatchRow{name: "a settlement owed that opens the first ask", verdict: "at-call", code: "DOCUMENT_UNLOADABLE", reason: "RULE_AT_CALL"}},
		} {
			row.issue, row.body, row.status = matrixIssue(matrixRenamed), maps.Clone(body), http.StatusOK
			rig := newUnsettledMatrixRig(t)
			row.Run(t, rig)
			var states []string
			if err := rig.Call.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state), '{}') from asks where issue_key = $1`, row.issue).Scan(&states); err != nil {
				t.Fatalf("%s with %v: read the asks of %s: %v", row.name, body, row.issue, err)
			}
			want := []string{}
			if row.edit != "" {
				want = []string{"resolved"}
			}
			if !slices.Equal(states, want) {
				t.Errorf("%s with %v: the close left the asks of %s %v, want %v", row.name, body, row.issue, states, want)
			}
		}
	}
}

func TestACloseThatNamesAParentIsRefusedForTheParentByItsJudgeAndItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], "person-broker")
	for _, each := range []struct {
		name, issue string
		parent      any
		verdict     string
		code        string
		status      int
		previewCode string
	}{
		{"a parent at the depth cap", matrixIssue(matrixAssigned), matrixIssue(matrixDeepBottom), "denied", "PARENT_TOO_DEEP", http.StatusConflict, "PARENT_TOO_DEEP"},
		{"its own child", matrixIssue(matrixDeepRoot), matrixIssue(matrixDeepRoot + 1), "denied", "ISSUE_CYCLE", http.StatusConflict, "PARENT_STATUS_CONFLICT"},
		{"itself", matrixIssue(matrixAssigned), matrixIssue(matrixAssigned), "denied", "PARENT_INPUT", http.StatusBadRequest, ""},
		{"a parent no issue has", matrixIssue(matrixAssigned), matrixIssue(999), "denied", "PARENT_INPUT", http.StatusBadRequest, ""},
		{"a parent its caller may not read", matrixIssue(matrixAssigned), matrixIssuesPrivate + "-1", "denied", "PARENT_INPUT", http.StatusBadRequest, ""},
		{"no parent", matrixIssue(matrixAssigned), nil, "allowed", "", http.StatusOK, ""},
	} {
		preview := issuePatchRow{name: "a dry run of a close under " + each.name, issue: each.issue,
			body: map[string]any{"status": "done", "dry_run": true, "parent": each.parent}, verdict: "allowed", status: http.StatusOK}
		if each.previewCode != "" {
			preview.verdict, preview.code, preview.status, preview.refusal = "denied", each.previewCode, http.StatusConflict, each.previewCode
		}
		preview.Run(t, rig)
		update := issuePatchRow{name: "an update that closes under " + each.name, issue: each.issue,
			body: map[string]any{"status": "done", "parent": each.parent}, verdict: each.verdict, code: each.code, status: each.status, refusal: each.code}
		update.Run(t, rig)
	}
}

type issuePatchRow struct {
	name, issue           string
	body                  map[string]any
	verdict, code, reason string
	status                int
	refusal               string
}

func (row issuePatchRow) Run(t *testing.T, rig capabilityMatrixRig) {
	t.Helper()
	verdict := row.judged(t, rig)
	call := rig.Call.Serve(rig.class.Request(t, http.MethodPatch, "/api/v2/issues/"+row.issue, row.body))
	if verdict.Verdict != row.verdict || verdict.Code != row.code || string(verdict.Reason) != row.reason {
		t.Errorf("%s: the step is %+v, want %s %s %s; its call answered %d %s", row.name, verdict, row.verdict, row.reason, row.code, call.Code, call.Body)
		return
	}
	var refusal apitest.RefusalAnswer
	_ = json.Unmarshal(call.Body.Bytes(), &refusal)
	if call.Code != row.status || refusal.Code != row.refusal || row.verdict == "denied" && refusal.Error != verdict.Message {
		t.Errorf("%s: the step is %s %s %q, and its call answered %d %s, want %d %s", row.name, verdict.Verdict, verdict.Code, verdict.Message,
			call.Code, call.Body, row.status, row.refusal)
	}
}

func (row issuePatchRow) judged(t *testing.T, rig capabilityMatrixRig) core.CapabilityStepAnswerForTest {
	t.Helper()
	var capability *http.Request
	api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { capability = r })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, apitest.CapabilityChecksPath, nil))
	routes := api.ServerRoutesForTest(rig.Check.Served)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method+" "+route.Pattern == "PATCH /api/v2/issues/{key}"
	})
	if index < 0 {
		t.Fatal("the table mounts no PATCH /api/v2/issues/{key}")
	}
	body, err := json.Marshal(row.body)
	if err != nil {
		t.Fatalf("%s: encode the body: %v", row.name, err)
	}
	step := *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{Route: &routes[index], Path: routes[index].Pattern, Values: core.StepPathForTest{"key": row.issue}, Body: body})
	var verdict core.CapabilityStepAnswerForTest
	testserver.WithCallerTx(t, rig.Check, rig.class, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
		if verdict, err = api.ServerJudgeStepForTest(rig.Check.Served, ctx, tx, capability, caller, step, core.JudgedRouteJudgeOfForTest(core.JudgedRoutesForTest[routes[index].Method+" "+routes[index].Pattern])); err != nil {
			t.Fatalf("%s: judgeStep failed: %v", row.name, err)
		}
	})
	return verdict
}

func TestACheckOfACloseReadsTheRepositoryOfAParentItsCallerCannotSee(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], "person-broker")
	rig.class = testserver.UnseenCredentialClass(t, matrixIssuesUnruled, rig.Check, rig.Call)
	child, parent := matrixUnruledIssue(matrixUnruledBasisMoves), matrixIssuesPrivate+"-1"
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "leave the issue's repository to a private parent", `
			with parent as (update issues set repo = $3 where key = $2)
			update issues set parent_key = $2, repo = null where key = $1`, child, parent, matrixCloseChecksRepo)
		apitest.RequireTaken(t, "read the issue", twin.Serve(rig.class.Request(t, http.MethodGet, "/api/v2/issues/"+child, nil)), http.StatusOK)
		apitest.RequireTaken(t, "withhold its parent", twin.Serve(rig.class.Request(t, http.MethodGet, "/api/v2/issues/"+parent, nil)), http.StatusNotFound)
	}
	const unpassed, moves = apitest.CloseCheckNotPassing, "ISSUE_CLOSE_BASIS_CHANGED"
	link := fmt.Sprintf("https://github.com/%s/pull/%d", matrixCloseChecksRepo, matrixUnruledBasisMoves)
	for _, row := range []issuePatchRow{
		{name: "the status alone", body: map[string]any{"status": "done"},
			verdict: "at-call", code: unpassed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: unpassed},
		{name: "the status and the links it holds", body: map[string]any{"status": "done", "external_links": []map[string]any{{"url": link}}},
			verdict: "at-call", code: unpassed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: unpassed},
		{name: "the status and its parent's repository", body: map[string]any{"status": "done", "repo": matrixCloseChecksRepo},
			verdict: "at-call", code: unpassed, reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: unpassed},
		{name: "the status and another repository", body: map[string]any{"status": "done", "repo": matrixElsewhereRepo},
			verdict: "denied", code: moves, status: http.StatusConflict, refusal: moves},
	} {
		row.issue = child
		row.Run(t, rig)
		if verdict := row.judged(t, rig); strings.Contains(verdict.Message, matrixIssuesPrivate) {
			t.Errorf("%s: the step names the parent: %q", row.name, verdict.Message)
		}
	}
}

func TestACommentDocumentPathInputIsDeclared(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, capabilityMatrixFamilies["comments"], "person-broker")
	rig, writer := matrix.CapabilityRig, matrix.class
	var document string
	if err := rig.Check.Database.Pool.QueryRow(t.Context(), matrixProjectDocumentID).Scan(&document); err != nil {
		t.Fatalf("read the project document's id: %v", err)
	}
	issue := matrixCommentsIssue(matrixCommentedIssue)
	for _, row := range []struct {
		name, route, path, decision, gap string
		targets                          map[string]string
		policy                           map[string]any
	}{
		{name: "a document comment without a quote", route: "/api/v2/artifacts/{id}/comments",
			path: "/api/v2/artifacts/" + document + "/comments", decision: "allowed",
			targets: map[string]string{"artifact": document}},
		{name: "a document reply without a quote", route: "/api/v2/artifacts/{id}/comments",
			path: "/api/v2/artifacts/" + document + "/comments", decision: "allowed",
			targets: map[string]string{"artifact": document}, policy: map[string]any{"reply_to": matrixDocumentComment}},
		{name: "an issue comment with an unused document", route: "/api/v2/issues/{key}/comments",
			path: "/api/v2/issues/" + issue + "/comments", decision: "at-call", gap: "artifact",
			targets: map[string]string{"issue": issue, "artifact": document}},
		{name: "a document comment with an unused occurrence", route: "/api/v2/artifacts/{id}/comments",
			path: "/api/v2/artifacts/" + document + "/comments", decision: "at-call", gap: "occurrence",
			targets: map[string]string{"artifact": document}, policy: map[string]any{"occurrence": 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.Ask(t, writer, "dispatch_comment", row.targets, row.policy).Answer
			step := apitest.OneStep(t, row.name, answer)
			if step.Method != http.MethodPost || step.Route != row.route || step.Path != row.path || step.Verdict != "allowed" || answer.Decision != row.decision {
				t.Errorf("the check answered %+v, want POST %s at %s allowed and command %s", answer, row.route, row.path, row.decision)
			}
			if row.gap == "" {
				if len(answer.Gaps) != 0 {
					t.Errorf("the document path input produced gaps %+v, want none", answer.Gaps)
				}
			} else if len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "INPUT_NOT_DECLARED" || answer.Gaps[0].Input != row.gap {
				t.Errorf("the check answered gaps %+v, want one INPUT_NOT_DECLARED naming %s", answer.Gaps, row.gap)
			}
			arguments := callArguments(row.targets, row.policy)
			arguments["body"] = "A comment without a quote."
			requirePairedWithCall(t, row.name, step, rig.MakeCall(t, writer, "dispatch_comment", arguments, nil))
		})
	}
	t.Run("a document path input of the wrong kind", func(t *testing.T) {
		response := rig.Send(t, writer, apitest.CapabilityRequest(writer, "dispatch_comment", nil, map[string]any{"artifact": 1}), nil).Response
		body := apitest.DecodeBody[map[string]any](t, response)
		if response.Code != http.StatusBadRequest || body["code"] != "INVALID_BODY" {
			t.Fatalf("the check answered %d %s, want 400 INVALID_BODY", response.Code, response.Body)
		}
		if _, sent := body["steps"]; sent {
			t.Errorf("the refused input answered steps: %s", response.Body)
		}
	})
}
