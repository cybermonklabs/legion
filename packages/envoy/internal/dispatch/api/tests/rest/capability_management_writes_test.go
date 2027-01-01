//go:build testhooks

package rest_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type judgedManagementWriter struct {
	name  string
	as    apitest.LegionCredential
	actor map[string]any
}

// taken is the step of a call that is taken: allowed, or at-call for the rule that waits for the
// write. A write that names none may be either.
type judgedManagementWrite struct {
	name  string
	taken *apitest.MatrixWant
	shape apitest.TreeShape
	issue func(apitest.ManagedTree) string
	body  func(apitest.ManagedTree) map[string]any
}

// TestAWriteOfLegionWorkIsJudgedAsItsCall: with a project's proven sessions on, the check of a move
// to triage, icebox, backlog or done of Legion work, or of its new parent, answers each writer as
// the call does, in a project that the parent-status rule lists and in one that it does not. The
// check writes nothing, so the call that follows it meets the same tree.
func TestAWriteOfLegionWorkIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	moves := func(status string) func(apitest.ManagedTree) map[string]any {
		return func(apitest.ManagedTree) map[string]any { return map[string]any{"status": status} }
	}
	allowed, waitPath := new(apitest.WantAllowed()), new(apitest.WantRuleAtCall("ISSUE_CYCLE"))
	writes := []judgedManagementWrite{
		{"triage of the child", allowed, apitest.WorkingChild, apitest.ManagedChild, moves("triage")},
		{"icebox of the child", allowed, apitest.WorkingChild, apitest.ManagedChild, moves("icebox")},
		{"backlog of the child", allowed, apitest.WorkingChild, apitest.ManagedChild, moves("backlog")},
		{"done of the child", nil, apitest.WorkingChild, apitest.ManagedChild, moves("done")},
		{"icebox of the closed child", nil, apitest.ClosedChild, apitest.ManagedChild, moves("icebox")},
		{"triage of the root", nil, apitest.RootOnly, apitest.ManagedRoot, moves("triage")},
		{"backlog of the root", nil, apitest.RootOnly, apitest.ManagedRoot, moves("backlog")},
		{"done of the root", nil, apitest.RootOnly, apitest.ManagedRoot, moves("done")},
		{"no parent", allowed, apitest.WorkingChild, apitest.ManagedChild, func(apitest.ManagedTree) map[string]any { return map[string]any{"parent": nil} }},
		{"a parent in its own tree", waitPath, apitest.WholeTree, apitest.ManagedChild, func(tree apitest.ManagedTree) map[string]any { return map[string]any{"parent": tree.Sibling} }},
		{"a parent in another tree", waitPath, apitest.WholeTree, apitest.ManagedChild, func(tree apitest.ManagedTree) map[string]any { return map[string]any{"parent": tree.Other} }},
		{"done of the root and its children", nil, apitest.WorkingChild, apitest.ManagedRoot, func(apitest.ManagedTree) map[string]any {
			return map[string]any{"status": "done", "include_children": true}
		}},
		{"no parent for the root's children", nil, apitest.WorkingChild, apitest.ManagedRoot, func(apitest.ManagedTree) map[string]any {
			return map[string]any{"status": "in_progress", "unlink_children": true}
		}},
	}
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			architect := map[string]any{"kind": "session", "id": apitest.ChildStatusArchitect}
			writers := []judgedManagementWriter{
				{"a plain session", rig.Credential(t, apitest.LegionSharedToken), apitest.SessionActor()},
				{"an unproven session naming the architect", testserver.UnprovenArchitect(rig).As, architect},
				{"the managing architect", rig.ProvenSession(t, apitest.ChildStatusArchitect), nil},
				{"the architect of another tree", rig.ProvenSession(t, apitest.ArchitectOfAnotherTree), nil},
				{"the project's daemon", rig.Credential(t, apitest.LegionDaemonToken), nil},
				{"the project's controller", rig.ProvenSession(t, apitest.ChildStatusController), nil},
				{"a person", rig.Credential(t, "a personal token holding person"), apitest.SessionActor()},
			}
			for _, write := range writes {
				t.Run(write.name, func(t *testing.T) {
					refused := 0
					var tree apitest.ManagedTree
					for _, writer := range writers {
						if tree.Root == "" {
							tree = rig.ManagedTree(t, write.shape)
						}
						if judgedManagementCall(t, writer, write, tree) {
							tree = apitest.ManagedTree{}
						} else {
							refused++
						}
					}
					if refused == 0 || refused == len(writers) {
						t.Errorf("the calls of %d of %d writers were refused, want some and not all", refused, len(writers))
					}
				})
			}
		})
	}
}

// judgedManagementCall says whether the call was taken.
func judgedManagementCall(t *testing.T, writer judgedManagementWriter, write judgedManagementWrite, tree apitest.ManagedTree) bool {
	t.Helper()
	body := write.body(tree)
	step, call := judgedIssueUpdate(t, writer, write.issue(tree), body, body)
	taken := call.Status == http.StatusOK
	if !taken && step.Verdict != "denied" ||
		taken && write.taken != nil && (step.Verdict != write.taken.Verdict || step.Reason != write.taken.Reason || step.Code != write.taken.Code) {
		t.Errorf("%s: the step is %s %s, and its call answered %d %s", writer.name, step.Verdict, step.Code, call.Status, call.Body)
		return taken
	}
	apitest.RequireStepAsCall(t, writer.name, step, call, apitest.MatrixWant{})
	return taken
}

// judgedIssueUpdate asks the check about dispatch_issue_update with arguments, and then makes its
// call, whose body the command writes from them.
func judgedIssueUpdate(t *testing.T, writer judgedManagementWriter, key string, arguments, body map[string]any) (apitest.CapabilityStepForTest, apitest.CallResult) {
	t.Helper()
	policy := mergeMap(arguments, nil)
	if writer.actor != nil {
		policy["actor"] = writer.actor
	}
	asked := writer.as.Send(t, http.MethodPost, apitest.CapabilityChecksPath, map[string]any{
		"command": "dispatch_issue_update", "targets": map[string]any{"issue": key}, "policy": policy,
	})
	if asked.Code != http.StatusOK {
		t.Fatalf("%s: the check answered %d %s", writer.name, asked.Code, asked.Body)
	}
	step := apitest.OneStep(t, writer.name, apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, asked))
	answered := writer.as.Send(t, http.MethodPatch, "/api/v2/issues/"+key, body)
	call := apitest.CallResult{Status: answered.Code, Body: answered.Body.String()}
	if answered.Code != http.StatusOK {
		var refusal apitest.RefusalAnswer
		if err := json.Unmarshal(answered.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("%s: the call answered %d %s: %v", writer.name, answered.Code, answered.Body, err)
		}
		call.Code = refusal.Code
	}
	return step, call
}

// TestAFoldOfAChildIsJudgedAsItsCall: the check of a close that folds a child into another issue
// answers as the call does. The rows of one list share a tree, so those after a taken fold send it again.
func TestAFoldOfAChildIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.ListedProject.Serving)
	const hiddenProject = "FOLDHID"
	apitest.RequireTaken(t, "create the project the architect may not read", rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": hiddenProject, "name": "Hidden"}), http.StatusCreated)
	filed := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": hiddenProject, "title": "Hidden carrier", "force": true})
	apitest.RequireTaken(t, "file the carrier the architect may not read", filed, http.StatusCreated)
	hidden := apitest.DecodeBody[model.Issue](t, filed).Key
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Deps.Store, "make "+hiddenProject+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, hiddenProject, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, hiddenProject, model.ProjectPrivate, by)
		return err
	})

	architect := judgedManagementWriter{"the parent's architect", rig.ProvenSession(t, apitest.ChildStatusArchitect), nil}
	person := judgedManagementWriter{"a person", rig.Credential(t, "a personal token holding person"), apitest.SessionActor()}
	other := judgedManagementWriter{"the architect of another tree", rig.ProvenSession(t, apitest.ArchitectOfAnotherTree), nil}
	type fold struct {
		name    string
		writer  judgedManagementWriter
		change  map[string]any
		without string
		closed  bool
		want    apitest.MatrixWant
	}
	for _, folds := range [][]fold{
		{{name: "by a person", writer: person, want: apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED")}},
		{{name: "by the architect of another tree", writer: other, want: apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED")}},
		{{name: "into an issue the architect may not read", writer: architect, change: map[string]any{"folded_into": hidden}, want: apitest.WantDenied("INVALID_ISSUE")}},
		{{name: "into an issue nobody filed", writer: architect, change: map[string]any{"folded_into": apitest.BrokerTestProject + "-99999"}, want: apitest.WantDenied("INVALID_ISSUE")}},
		{{name: "with a blank reason", writer: architect, change: map[string]any{"reason": "  "}, want: apitest.WantDenied("INVALID_ISSUE")}},
		{{name: "beside another edit", writer: architect, change: map[string]any{"title": "Renamed by the fold"}, want: apitest.WantDenied("INVALID_ISSUE")}},
		{{name: "with no sequence", writer: architect, without: "expected_sequence", want: apitest.WantRuleAtCallAnswering("INVALID_ISSUE", http.StatusBadRequest)}},
		{{name: "at an older sequence", writer: architect, change: map[string]any{"expected_sequence": 1}, want: apitest.WantDenied("ISSUE_CHANGED")}},
		{{name: "of a child that an ordinary close ended", writer: architect, closed: true, want: apitest.WantDenied("ISSUE_CLOSED")}},
		{
			{name: "by the parent's architect", writer: architect, want: apitest.WantAllowed()},
			{name: "sent again", writer: architect, want: apitest.WantAllowed()},
			{name: "sent again for another reason", writer: architect, change: map[string]any{"reason": "A different reason."}, want: apitest.WantDenied("ISSUE_CLOSED")},
			{name: "sent again at another sequence", writer: architect, change: map[string]any{"expected_sequence": 1}, want: apitest.WantDenied("ISSUE_CHANGED")},
			{name: "sent again by a person", writer: person, want: apitest.WantDenied("ISSUE_CLOSED")},
		},
	} {
		tree := rig.ManagedTree(t, apitest.WholeTree)
		testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
		if folds[0].closed {
			testserver.SetChildStatusAsPerson(t, rig, tree.Child, "done")
		}
		sequence := apitest.IssueLastSeq(t, rig.Database, tree.Child)
		for _, each := range folds {
			t.Run(each.name, func(t *testing.T) {
				arguments := mergeMap(map[string]any{
					"status": "done", "folded_into": tree.Sibling, "reason": "The sibling carries the rest of the work.", "expected_sequence": sequence,
				}, each.change)
				delete(arguments, each.without)
				body := maps.Clone(arguments)
				body["fold_reason"] = body["reason"]
				delete(body, "reason")
				step, call := judgedIssueUpdate(t, each.writer, tree.Child, arguments, body)
				if step.Verdict != each.want.Verdict || step.Reason != each.want.Reason || step.Code != each.want.Code {
					t.Fatalf("the step is %+v, want %s; its call answered %d %s", step, each.want, call.Status, call.Body)
				}
				apitest.RequireStepAsCall(t, each.name, step, call, each.want)
			})
		}
	}
}

// TestAnEndedCloseIsJudgedAsTheCloseItSends: the check of dispatch_issue_update with ended judges
// the close request that the command sends. The nearest tree architect's close of an issue with an
// open child is denied CLOSE_CHILD_OPEN, as its call is; a session with no architect role in the
// tree is denied CLOSE_CALLER_FORBIDDEN, as its call is; and once the child is closed, the check
// leaves the close to its call, which closes the issue. A personal token with no session acts as its
// person, as its call does, and a person may close with a reason, so the check leaves its close to
// its call too, which closes the issue. The check
// refuses 400 INVALID_BODY each ended close the command refuses to send: one without status done,
// without a reason, with folded_into, with a status option set, with expected_sequence 0, or with a
// reason that has no visible character, and judges one with a status option set false as the close
// alone, with no gap.
func TestAnEndedCloseIsJudgedAsTheCloseItSends(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.ListedProject.Serving)
	tree := rig.ManagedTree(t, apitest.WorkingChild)
	issue := rig.Issue(t, nil, tree.Child, "in_progress")
	open := rig.Issue(t, nil, issue, "in_progress")
	const reason = "The work was superseded."
	judge := func(t *testing.T, as apitest.LegionCredential, key string, want apitest.MatrixWant) {
		t.Helper()
		sequence := apitest.IssueLastSeq(t, rig.Database, key)
		asked := as.Send(t, http.MethodPost, apitest.CapabilityChecksPath, map[string]any{
			"command": "dispatch_issue_update", "targets": map[string]any{"issue": key},
			"policy": map[string]any{"status": "done", "ended": true, "reason": reason, "expected_sequence": sequence},
		})
		if asked.Code != http.StatusOK {
			t.Fatalf("the check of the ended close of %s answered %d %s", key, asked.Code, asked.Body)
		}
		step := apitest.OneStep(t, key, apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, asked))
		answered := as.Send(t, http.MethodPost, "/api/v2/issues/"+key+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": sequence, "reason": reason,
		})
		call := apitest.CallResult{Status: answered.Code, Body: answered.Body.String()}
		if answered.Code != http.StatusOK {
			call.Code = apitest.DecodeBody[apitest.RefusalAnswer](t, answered).Code
		}
		if step.Method+" "+step.Route != "POST /api/v2/issues/{key}/close" || step.Verdict != want.Verdict || step.Reason != want.Reason || step.Code != want.Code {
			t.Fatalf("the step of the ended close of %s is %+v, want %s on POST /api/v2/issues/{key}/close; its call answered %d %s",
				key, step, want, call.Status, call.Body)
		}
		apitest.RequireStepAsCall(t, key, step, call, want)
	}
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	sequence := apitest.IssueLastSeq(t, rig.Database, open)
	for _, refused := range []struct {
		policy map[string]any
		says   string
	}{
		{map[string]any{"ended": true, "reason": reason, "expected_sequence": sequence}, "ended goes with status done"},
		{map[string]any{"ended": true, "status": "done", "expected_sequence": sequence}, "ended goes with status done"},
		{map[string]any{"ended": true, "status": "done", "reason": reason, "expected_sequence": sequence, "folded_into": issue}, "ended goes with status done"},
		{map[string]any{"ended": true, "status": "done", "reason": "\u200b\u00ad", "expected_sequence": sequence}, "needs a visible character"},
		{map[string]any{"ended": true, "status": "done", "reason": "\u3164\u2800", "expected_sequence": sequence}, "needs a visible character"},
		{map[string]any{"ended": true, "status": "done", "reason": reason, "expected_sequence": 0}, "ended goes with status done"},
		{map[string]any{"ended": true, "status": "done", "reason": reason, "expected_sequence": sequence, "include_children": true}, "ended goes with status done"},
	} {
		asked := architect.Send(t, http.MethodPost, apitest.CapabilityChecksPath, map[string]any{
			"command": "dispatch_issue_update", "targets": map[string]any{"issue": open}, "policy": refused.policy,
		})
		if answer := apitest.DecodeBody[apitest.RefusalAnswer](t, asked); asked.Code != http.StatusBadRequest || answer.Code != "INVALID_BODY" ||
			!strings.Contains(answer.Error, refused.says) {
			t.Errorf("the check of the ended close %v answered %d %s, want 400 INVALID_BODY saying %q", refused.policy, asked.Code, asked.Body, refused.says)
		}
	}
	check := func(policy map[string]any) (*httptest.ResponseRecorder, apitest.CapabilityAnswerForTest) {
		asked := architect.Send(t, http.MethodPost, apitest.CapabilityChecksPath, map[string]any{
			"command": "dispatch_issue_update", "targets": map[string]any{"issue": open}, "policy": policy,
		})
		if asked.Code != http.StatusOK {
			return asked, apitest.CapabilityAnswerForTest{}
		}
		return asked, apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, asked)
	}
	_, alone := check(map[string]any{"ended": true, "status": "done", "reason": reason, "expected_sequence": sequence})
	for _, option := range []string{"include_children", "unlink_children"} {
		asked, answer := check(map[string]any{"ended": true, "status": "done", "reason": reason, "expected_sequence": sequence, option: false})
		if asked.Code != http.StatusOK || len(answer.Gaps) != 0 || answer.Decision != alone.Decision || !slices.Equal(answer.Steps, alone.Steps) {
			t.Errorf("the check of the ended close with %s false, which the command sends as the close alone, answered %d %s, want 200 with no gap and the answer of the close alone, %+v",
				option, asked.Code, asked.Body, alone)
		}
	}
	judge(t, architect, issue, apitest.WantDenied("CLOSE_CHILD_OPEN"))
	judge(t, rig.ProvenSession(t, "ses-no-architect-in-the-tree"), open, apitest.WantDenied("CLOSE_CALLER_FORBIDDEN"))
	judge(t, architect, open, apitest.WantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK))
	judge(t, architect, issue, apitest.WantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK))
	testserver.RuleRig{Database: rig.Database}.RequireIssue(t, issue, "done", tree.Child)

	token := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	person := apitest.LegionCredential{Name: "a personal token with no session", Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+token, ""))
	}}
	judge(t, person, rig.Issue(t, nil, tree.Child, "in_progress"), apitest.WantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK))
}

// TestAResumeOfAParkedChildIsJudgedAsItsCall: the architect who parked a child resumes it, and the
// check of that move answers as the call does, while an issue the child waits for is open and once it is done.
func TestAResumeOfAParkedChildIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			architect := judgedManagementWriter{"the managing architect", rig.ProvenSession(t, apitest.ChildStatusArchitect), nil}
			child := rig.ManagedTree(t, apitest.WorkingChild).Child
			blocker := rig.Issue(t, nil, "", "in_progress")
			apitest.RequireTaken(t, "the architect parks its child", architect.as.Send(t, http.MethodPatch, "/api/v2/issues/"+child,
				map[string]any{"status": "backlog"}), http.StatusOK)
			apitest.RequireTaken(t, "a person makes the parked child wait", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
			for _, want := range []apitest.MatrixWant{apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"), apitest.WantAllowed()} {
				if want.Verdict == "allowed" {
					testserver.SetChildStatusAsPerson(t, rig, blocker, "done")
				}
				resume := map[string]any{"status": "todo"}
				step, call := judgedIssueUpdate(t, architect, child, resume, resume)
				if step.Verdict != want.Verdict || step.Code != want.Code {
					t.Fatalf("the step is %+v, want %s; its call answered %d %s", step, want, call.Status, call.Body)
				}
				apitest.RequireStepAsCall(t, architect.name, step, call, want)
			}
		})
	}
}

// TestAReopenOfACancelledChildIsJudgedAsItsCall: only a person or the project's controller reopens a
// child that a fold cancelled, also where the parent-status rule does not list the project.
func TestAReopenOfACancelledChildIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.UnlistedProject.Serving)
	architect := judgedManagementWriter{"the parent's architect", rig.ProvenSession(t, apitest.ChildStatusArchitect), nil}
	person := judgedManagementWriter{"a person", rig.Credential(t, "a personal token holding person"), apitest.SessionActor()}
	tree := rig.ManagedTree(t, apitest.WholeTree)
	apitest.RequireTaken(t, "the architect folds the child", architect.as.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{
		"status": "done", "folded_into": tree.Sibling, "fold_reason": "The sibling carries the rest of the work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, tree.Child),
	}), http.StatusOK)
	for _, row := range []struct {
		writer judgedManagementWriter
		want   apitest.MatrixWant
	}{{architect, apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED")}, {person, apitest.WantAllowed()}} {
		reopen := map[string]any{"status": "in_progress"}
		step, call := judgedIssueUpdate(t, row.writer, tree.Child, reopen, reopen)
		if step.Verdict != row.want.Verdict || step.Code != row.want.Code {
			t.Fatalf("%s: the step is %+v, want %s; its call answered %d %s", row.writer.name, step, row.want, call.Status, call.Body)
		}
		apitest.RequireStepAsCall(t, row.writer.name, step, call, row.want)
	}
}
