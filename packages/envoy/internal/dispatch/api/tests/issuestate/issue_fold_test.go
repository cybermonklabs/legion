//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheCurrentParentCanCancelAVerifyingChildByFoldingIt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ChildStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
				if base == "main" && head == apitest.MergeCommit {
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			}))
			testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
			const formerArchitect = "ses-former-parent-architect"
			previous := issuestatetest.NewFoldParentAtTesting(t, rig, formerArchitect)
			parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
			child := rig.Issue(t, nil, previous, "testing")
			carrier := rig.Issue(t, nil, "", "in_progress")
			const childArchitect = "ses-owns-the-child-not-its-parent"
			path := "/api/" + version + "/issues/" + child
			apitest.RequireTaken(t, "a person moves the child from its former parent",
				rig.AsPerson(t, http.MethodPatch, path, map[string]any{"parent": parent}), http.StatusOK)
			rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect))
			proof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: child}
			checks := []string{"remaining-check", "independent-check"}
			proof.ApproveVerification(t, apitest.CheckStatesBlock(checks[0], apitest.CiCheckOrdinary, "The first command exits successfully.")+
				"\n"+apitest.CheckStatesBlock(checks[1], apitest.CiCheckOrdinary, "The independent command exits successfully."))
			proof.ProtectedMerge(t, 71)
			for _, check := range checks {
				proof.PassStands(t, check, model.PassStandsNo)
			}
			const reason = "The receiving issue now carries the unfinished checks."
			originalSeq := apitest.IssueLastSeq(t, rig.Database, child)
			fold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq}
			owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			former := rig.ProvenSession(t, formerArchitect)
			lookalike := rig.Bearer("agent-token", map[string]any{"kind": "session", "id": apitest.ChildStatusArchitect})
			keys := []string{previous, parent, child, carrier}
			before := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
			issuestatetest.RequireChildStatusRefusal(t, former.Send(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			issuestatetest.RequireChildStatusRefusal(t, rig.ProvenSession(t, childArchitect).Send(t, http.MethodPatch, path, fold),
				"STATUS_WRITE_NOT_PERMITTED", "")
			issuestatetest.RequireChildStatusRefusal(t, lookalike(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			issuestatetest.RequireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
				"STATUS_WRITE_NOT_PERMITTED", "")
			for _, invalid := range []map[string]any{
				{"status": "done", "folded_into": carrier, "fold_reason": "   ", "expected_sequence": originalSeq},
				{"status": "done", "folded_into": child, "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": "BRK-99999", "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "testing", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason, "parent": previous, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason, "labels": []string{"legion"}, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason},
				{"status": "done", "fold_reason": reason, "expected_sequence": originalSeq},
			} {
				response := owner.Send(t, http.MethodPatch, path, invalid)
				if response.Code != http.StatusBadRequest {
					t.Errorf("invalid fold %v answered %d %s, want 400", invalid, response.Code, response.Body)
				}
			}
			issuestatetest.RequireChildStatusUnchanged(t, rig, before, keys...)

			apitest.RequireTaken(t, "the current parent's proven architect cancels by folding",
				owner.Send(t, http.MethodPatch, path, fold), http.StatusOK)
			read := testserver.RuleRig{Database: rig.Database}
			read.RequireIssue(t, child, "done", parent)
			read.RequireIssue(t, parent, "testing", "")
			read.RequireIssue(t, carrier, "in_progress", "")
			closeSeq := apitest.IssueLastSeq(t, rig.Database, child)
			payload := apitest.NewestEventPayload[map[string]any](t, rig.Database, "issue.closed", child)
			mark, ok := payload["close"].(map[string]any)
			if !ok || mark["disposition"] != "cancelled" || mark["folded_into"] != carrier || mark["reason"] != reason {
				t.Fatalf("close event at %d has mark %v, want cancelled into %s with %q", closeSeq, mark, carrier, reason)
			}
			if mark["expected_sequence"] != float64(originalSeq) {
				t.Fatalf("close event stores request sequence %v, want %d", mark["expected_sequence"], originalSeq)
			}
			requestID, present := mark["request_id"]
			actor, ok := mark["actor"].(map[string]any)
			if !present || requestID != nil || !ok || actor["kind"] != "session" || actor["id"] != apitest.ChildStatusArchitect || actor["proven"] != true {
				t.Fatalf("close event at %d has mark %v, want an explicit null request_id and the proven current parent's session", closeSeq, mark)
			}

			apitest.RequireTaken(t, "a later board move leaves the cancellation record current",
				rig.AsPerson(t, http.MethodPatch, path, map[string]any{"rank": map[string]any{"before": previous}}), http.StatusOK)
			if seq := apitest.IssueLastSeq(t, rig.Database, child); seq <= closeSeq {
				t.Fatalf("the later board move did not advance the sequence: %d <= %d", seq, closeSeq)
			}
			rig.PublishRoles(t, parent)
			afterMove := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
			apitest.RequireTaken(t, "retry returns the committed fold after the parent architect releases its role",
				owner.Send(t, http.MethodPatch, path, fold), http.StatusOK)
			issuestatetest.RequireChildStatusUnchanged(t, rig, afterMove, keys...)
			changed := owner.Send(t, http.MethodPatch, path,
				map[string]any{"status": "done", "folded_into": carrier, "fold_reason": "A different reason.", "expected_sequence": originalSeq})
			if changed.Code != http.StatusConflict {
				t.Errorf("retry with a different reason answered %d %s, want 409", changed.Code, changed.Body)
			}
			issuestatetest.RequireChildStatusUnchanged(t, rig, afterMove, keys...)
			state := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
			apitest.RequireTaken(t, "read back the committed disposition", state, http.StatusOK)
			answer := apitest.DecodeBody[map[string]any](t, state)
			if answer["disposition"] != "cancelled" || answer["folded_into"] != carrier || answer["reason"] != reason || answer["close_sequence"] != float64(closeSeq) {
				t.Fatalf("close read is %+v, want cancellation into %s with reason %q at %d", answer, carrier, reason, closeSeq)
			}
			testserver.SetChildStatusAsPerson(t, rig, child, "testing")
			reopened := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
			retry := owner.Send(t, http.MethodPatch, path, fold)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, retry); retry.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" {
				t.Fatalf("the delayed retry after reopening answered %d %s, want 409 ISSUE_CHANGED", retry.Code, retry.Body)
			}
			originalFold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq}
			fold["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
			issuestatetest.RequireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			issuestatetest.RequireChildStatusUnchanged(t, rig, reopened, keys...)

			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			holder := rig.ProvenSession(t, childArchitect)
			claimMethod := http.MethodPost
			if version == "v2" {
				claimMethod = http.MethodPut
			}
			claimed := holder.Send(t, claimMethod, path+"/claim", map[string]any{})
			apitest.RequireTaken(t, "the child has a working session's claim while verifying", claimed, http.StatusOK)
			if issue := apitest.DecodeBody[model.Issue](t, claimed); issue.Status != "testing" ||
				issue.Claim == nil || issue.Claim.Actor.ID != childArchitect {
				t.Fatalf("before plain done the child is %+v, want testing with the child session's claim", issue)
			}
			fold["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
			withClaim := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
			issuestatetest.RequireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
				"STATUS_WRITE_NOT_PERMITTED", "")
			issuestatetest.RequireChildStatusUnchanged(t, rig, withClaim, keys...)
			folded := owner.Send(t, http.MethodPatch, path, fold)
			apitest.RequireTaken(t, "the same architect folds the reopened child with its new sequence", folded, http.StatusOK)
			if issue := apitest.DecodeBody[model.Issue](t, folded); issue.Status != "done" || issue.Claim != nil {
				t.Fatalf("after the fold the child is %+v, want done with the claim released", issue)
			}
			claims := claimEvents(t, rig.Handler, child)
			if len(claims) != 2 || claims[0].Type != "issue.claimed" || claims[1].Type != "issue.released" ||
				claims[1].Payload["reason"] != "closed" {
				t.Fatalf("fold claim events = %+v, want a claim and exactly one release for the close", claims)
			}
			if got := releasedHolder(t, rig.Handler, child); got != childArchitect {
				t.Fatalf("fold released %q, want the child's claim held by %q", got, childArchitect)
			}
			refoldClose := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
			apitest.RequireTaken(t, "read the second committed close", refoldClose, http.StatusOK)
			refold := apitest.DecodeBody[issues.IssueCloseStateForTest](t, refoldClose)
			if refold.CloseSequence <= int64(closeSeq) || refold.CloseSequence >= refold.Revision ||
				proof.Events(t, "issue.closed") != 2 || proof.CloseRecords(t) != 0 {
				t.Fatalf("second fold receipt %+v, want one newer cancellation before the claim release and no verified close request", refold)
			}
			rig.PublishRoles(t, parent)
			refolded := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
			stale := owner.Send(t, http.MethodPatch, path, originalFold)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, stale); stale.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" {
				t.Errorf("the original request after reopening and identical refold returned %d %s, want 409 ISSUE_CHANGED", stale.Code, stale.Body)
			}
			apitest.RequireTaken(t, "the exact retry of the second fold still reads the committed close after the role ends",
				owner.Send(t, http.MethodPatch, path, fold), http.StatusOK)
			issuestatetest.RequireChildStatusUnchanged(t, rig, refolded, keys...)
			for _, check := range checks {
				proof.PassStands(t, check, model.PassStandsNo)
			}
		})
	}
}

func TestAFoldLetsTheDaemonCloseTheVerifyingChildsGrant(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	path := "/api/v2/issues/" + child
	apitest.RequireTaken(t, "register a plan for the verifying child",
		daemon.Send(t, http.MethodPut, path+"/plans/"+uuid.NewString(),
			map[string]any{"source": "default", "generation": 1, "tasks": []any{apitest.CloseTask("work", nil)}}), http.StatusOK)

	read := func() (*workflowstore.TaskWorkflow, *workflowstore.TaskSlot) {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, child)
		if err != nil {
			t.Fatal(err)
		}
		slot, _ := workflow.MatchTask("work")
		if slot == nil {
			t.Fatal("the child has no selected work slot")
		}
		return workflow, slot
	}
	_, slot := read()
	team := uuid.NewString()
	take := daemon.Send(t, http.MethodPost, path+"/tasks/work/take", apitest.TakeTaskBody(team, uuid.NewString(), slot.ReadinessRevision))
	apitest.RequireTaken(t, "take a native grant while the child is verifying", take, http.StatusOK)
	grant := apitest.DecodeBody[workflowstore.TaskGrant](t, take)
	assertGrant := func(open, released bool) {
		t.Helper()
		workflow, slot := read()
		attempt := workflow.Attempt(grant.Attempt)
		if workflow.Open != open || slot.Attempt != grant.Attempt || slot.TeamRun != team ||
			(slot.ClosedAt != nil) != released || attempt == nil || attempt.Report != nil || attempt.PassStands {
			t.Fatalf("open %t, grant %+v, attempt %+v, want open=%t and the same grant with released=%t and no pass",
				workflow.Open, slot, attempt, open, released)
		}
	}
	assertGrant(true, false)
	sequence := apitest.IssueLastSeq(t, rig.Database, child)
	issuestatetest.RequireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
		"STATUS_WRITE_NOT_PERMITTED", "")
	assertGrant(true, false)
	if current := apitest.IssueLastSeq(t, rig.Database, child); current != sequence {
		t.Fatalf("the refused plain done advanced the child from %d to %d", sequence, current)
	}

	apitest.RequireTaken(t, "fold the verifying child with its grant still held", owner.Send(t, http.MethodPatch, path, map[string]any{
		"status": "done", "folded_into": parent, "fold_reason": "The parent will finish verification.", "expected_sequence": sequence,
	}), http.StatusOK)
	assertGrant(false, false)
	release := daemon.Send(t, http.MethodPost, path+"/tasks/work/release/close", map[string]any{"team_run": team, "attempt": grant.Attempt})
	apitest.RequireTaken(t, "the daemon closes the folded child's exact grant", release, http.StatusOK)
	receipt := apitest.DecodeBody[workflowstore.TaskRelease](t, release)
	if receipt.Task != grant.Task || receipt.ClosedAt == nil ||
		receipt.ReleaseID == "" || receipt.Launches == nil || len(receipt.Launches) != 0 {
		t.Fatalf("release = %+v, want a closed grant with no confirmed launches", receipt)
	}
	assertGrant(false, true)

	apitest.RequireTaken(t, "a person reopens the folded child", rig.AsPerson(t, http.MethodPatch, path,
		map[string]any{"status": "testing"}), http.StatusOK)
	apitest.RequireTaken(t, "open the released task after accounting for its launches", daemon.Send(t, http.MethodPost,
		path+"/tasks/work/release/open", map[string]any{"team_run": team, "release_id": receipt.ReleaseID, "ended": []any{}}),
		http.StatusOK)
	_, ready := read()
	retaken := daemon.Send(t, http.MethodPost, path+"/tasks/work/take", apitest.TakeTaskBody(team, uuid.NewString(), ready.ReadinessRevision))
	apitest.RequireTaken(t, "the same team takes a new attempt", retaken, http.StatusOK)
	replacement := apitest.DecodeBody[workflowstore.TaskGrant](t, retaken)
	if replacement.Attempt == "" || replacement.Attempt == grant.Attempt || replacement.TeamRun != team {
		t.Fatalf("replacement grant = %+v, want a new attempt on the original team", replacement)
	}
	beforeRelease := issuestatetest.ChildStatusSnapshotOf(t, rig, child)
	stale := daemon.Send(t, http.MethodPost, path+"/tasks/work/release/close",
		map[string]any{"team_run": team, "attempt": grant.Attempt})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, stale); stale.Code != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the old grant's release returned %d %s, want 409 RUN_REPORT_CONFLICT", stale.Code, stale.Body)
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, beforeRelease, child)
	workflow, current := read()
	attempt := workflow.Attempt(replacement.Attempt)
	if !workflow.Open || current.Attempt != replacement.Attempt || current.TeamRun != team || current.ClosedAt != nil ||
		attempt == nil || attempt.Report != nil || attempt.PassStands {
		t.Fatalf("stale release left the replacement grant %+v and attempt %+v, want open without a report or pass", current, attempt)
	}
}

func TestAFoldKeepsTheCloseVisibleWhenTheReceivingProjectIsHidden(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	const reason = "Keep the remaining verification in the receiving project."
	carrier, fold := foldIntoAReadableProject(t, rig, owner, child, reason)
	expected := fold["expected_sequence"]
	readPath := "/api/v2/issues/" + child + "/close"
	seq := apitest.IssueLastSeq(t, rig.Database, child)
	assertRead := func(body map[string]any, sees bool) {
		t.Helper()
		if body["disposition"] != "cancelled" {
			t.Fatalf("read lost the cancellation: %+v", body)
		}
		if sees {
			if body["folded_into"] != carrier || body["reason"] != reason {
				t.Fatalf("read lost the authorized target or reason: %+v", body)
			}
		} else if _, target := body["folded_into"]; target || body["reason"] != nil {
			t.Fatalf("read disclosed the hidden target or reason: %+v", body)
		}
	}
	visible := owner.Send(t, http.MethodGet, readPath, nil)
	apitest.RequireTaken(t, "the proven architect can read the full receipt before the target is private", visible, http.StatusOK)
	assertRead(apitest.DecodeBody[map[string]any](t, visible), true)

	hideFoldTarget(t, rig, owner, carrier)
	closeRead := owner.Send(t, http.MethodGet, readPath, nil)
	apitest.RequireTaken(t, "the source-project credential can still read the close", closeRead, http.StatusOK)
	body := apitest.DecodeBody[map[string]any](t, closeRead)
	assertRead(body, false)
	if body["close_sequence"] != float64(seq) {
		t.Fatalf("read lost the close sequence: %+v", body)
	}
	personRead := rig.AsPerson(t, http.MethodGet, readPath, nil)
	apitest.RequireTaken(t, "the project owner reads the full receipt", personRead, http.StatusOK)
	assertRead(apitest.DecodeBody[map[string]any](t, personRead), true)

	for _, version := range []string{"v1", "v2"} {
		path := fmt.Sprintf("/api/%s/issues/%s/events?after=%d", version, child, seq-1)
		eventRead := owner.Send(t, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "the source-project credential reads the close event", eventRead, http.StatusOK)
		if !strings.Contains(eventRead.Body.String(), `"cancelled"`) ||
			!strings.Contains(eventRead.Body.String(), fmt.Sprintf(`"expected_sequence":%d`, expected)) ||
			strings.Contains(eventRead.Body.String(), carrier) || strings.Contains(eventRead.Body.String(), reason) {
			t.Fatalf("%s event did not retain public cancellation while hiding the target and reason: %s", version, eventRead.Body)
		}
	}
	otherChild := rig.Issue(t, nil, parent, "testing")
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, otherChild)
	denied := owner.Send(t, http.MethodPatch, "/api/v2/issues/"+otherChild,
		map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, otherChild)})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, denied); denied.Code != http.StatusBadRequest || refusal.Code != "INVALID_ISSUE" {
		t.Fatalf("unreadable fold target answered %d %s, want 400 INVALID_ISSUE", denied.Code, denied.Body)
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, otherChild)
}

const foldProject = "FOLD"

func foldIntoAReadableProject(t *testing.T, rig *testserver.LegionStatusRig, owner apitest.LegionCredential, child, reason string) (string, map[string]any) {
	t.Helper()
	apitest.RequireTaken(t, "create a visible receiving project", rig.AsPerson(t, http.MethodPost, "/api/v2/projects",
		map[string]any{"key": foldProject, "name": "Receiving work"}), http.StatusCreated)
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": foldProject, "title": "Receiving work"})
	apitest.RequireTaken(t, "create a receiving issue", created, http.StatusCreated)
	carrier := apitest.DecodeBody[model.Issue](t, created).Key
	if carrier == "" {
		t.Fatal("the receiving issue has no key")
	}
	fold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, child)}
	apitest.RequireTaken(t, "the parent architect folds into a readable issue in another project",
		owner.Send(t, http.MethodPatch, "/api/v2/issues/"+child, fold), http.StatusOK)
	return carrier, fold
}

func hideFoldTarget(t *testing.T, rig *testserver.LegionStatusRig, reader apitest.LegionCredential, carrier string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "make the receiving project private", `update projects set visibility = 'private' where key = $1`, foldProject)
	if got := reader.Send(t, http.MethodGet, "/api/v2/issues/"+carrier, nil); got.Code == http.StatusOK {
		t.Fatalf("premise: the credential can still read the receiving issue: %s", got.Body)
	}
}

// The successful answer to a fold is lost, so its architect sends the exact request again after
// the receiving project has become private to it. The retry is the committed fold and answers the
// closed child, as an exact retry does after later edits, though the target is now one the caller
// may not read and a new fold into it is refused.
func TestAnExactFoldRetryAnswersTheClosedChildAfterItsTargetIsHidden(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	carrier, fold := foldIntoAReadableProject(t, rig, owner, child, "Keep the remaining verification in the receiving project.")
	hideFoldTarget(t, rig, owner, carrier)
	closed := issuestatetest.ChildStatusSnapshotOf(t, rig, child)
	retry := owner.Send(t, http.MethodPatch, "/api/v2/issues/"+child, fold)
	apitest.RequireTaken(t, "the exact retry of the fold whose answer was lost", retry, http.StatusOK)
	if issue := apitest.DecodeBody[model.Issue](t, retry); issue.Key != child || issue.Status != "done" {
		t.Fatalf("the exact retry answered %+v, want the closed child %s", issue, child)
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, closed, child)
}

// The repeat of a fold, and of a state write on the folded child, builds its close for the caller as it is then.
func TestARepeatOfAFoldTellsNothingOfATargetItsCallerLostSightOf(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	caller := testserver.NewBrokerCaller(t)
	architect := apitest.LiveNamedToken(caller.Jkt)
	architect.Session = apitest.ChildStatusArchitect
	rig.Broker.Says("the architect's token", architect)
	owner := apitest.LegionCredential{Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		request := caller.Presenting(t, method, path, "the architect's token", body)
		if method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, method+"-of-"+child)
		}
		return rig.Serve(request)
	}}
	const reason = "Keep the remaining verification in the receiving project."
	carrier, fold := foldIntoAReadableProject(t, rig, owner, child, reason)
	address, done := "/api/v2/issues/"+child, map[string]any{"state": "done"}
	apitest.RequireTaken(t, "the state of the folded child", owner.Send(t, http.MethodPut, apitest.IssueStatePath(child), done), http.StatusOK)
	repeats := func(sees bool) {
		t.Helper()
		for what, repeat := range map[string]*httptest.ResponseRecorder{
			"the fold":                      owner.Send(t, http.MethodPatch, address, fold),
			"the state of the folded child": owner.Send(t, http.MethodPut, apitest.IssueStatePath(child), done),
		} {
			apitest.RequireTaken(t, "the repeat of "+what, repeat, http.StatusOK)
			closed, _ := apitest.DecodeBody[map[string]any](t, repeat)["close"].(map[string]any)
			_, target := closed["folded_into"]
			if !apitest.Replayed(repeat) || closed["disposition"] != "cancelled" || target != sees || (closed["reason"] == reason) != sees ||
				sees && closed["folded_into"] != carrier || strings.Contains(repeat.Body.String(), carrier) != sees {
				t.Errorf("the repeat of %s answers %s (replayed %v), want the target and the reason: %t", what, repeat.Body, apitest.Replayed(repeat), sees)
			}
		}
	}
	repeats(true)
	for _, method := range []string{http.MethodPatch, http.MethodPut} {
		var kept []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select response from request_keys where idempotency_key = $1`, method+"-of-"+child).Scan(&kept); err != nil {
			t.Fatalf("read the kept answer of the %s: %v", method, err)
		}
		if strings.Contains(string(kept), `"close":`) || !strings.Contains(string(kept), child) {
			t.Errorf("the kept answer of the %s is %s, want %s without its close", method, kept, child)
		}
	}
	hideFoldTarget(t, rig, owner, carrier)
	repeats(false)
}

// A child folded into a readable issue, then reopened, is not folded again into the
// same target after the target's project turns private to its architect. The committed close mark
// still names that fold, but the reopened child is no closed child a retry answers, so the target
// check refuses the refold. Control: with the target still readable the refold is taken.
func TestAReopenedChildIsNotRefoldedIntoATargetItsArchitectCannotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		hidden bool
	}{
		{name: "the target turned private", hidden: true},
		{name: "control: the target is still readable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ChildStatusRig(t)
			parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
			child := rig.Issue(t, nil, parent, "testing")
			owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			const reason = "Keep the remaining verification in the receiving project."
			carrier, _ := foldIntoAReadableProject(t, rig, owner, child, reason)
			testserver.SetChildStatusAsPerson(t, rig, child, "testing")
			if tc.hidden {
				hideFoldTarget(t, rig, owner, carrier)
			}
			reopened := issuestatetest.ChildStatusSnapshotOf(t, rig, child)
			refold := owner.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "done", "folded_into": carrier,
				"fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, child)})
			if !tc.hidden {
				apitest.RequireTaken(t, "the refold of the reopened child into the readable target", refold, http.StatusOK)
				return
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refold); refold.Code != http.StatusBadRequest || refusal.Code != "INVALID_ISSUE" {
				t.Fatalf("the refold of the reopened child into the hidden target answered %d %s, want 400 INVALID_ISSUE", refold.Code, refold.Body)
			}
			issuestatetest.RequireChildStatusUnchanged(t, rig, reopened, child)
		})
	}
}

// On the folded child, neither a fold into the same target with another reason nor the exact fold
// body sent by another proven session is a retry of the committed fold. So after the target turns
// private each is refused by the target check, and gets nothing of the committed fold's answer.
// Control: with the target readable each is refused as a closed issue.
func TestAFoldThatIsNoExactRetryIsRefusedAfterItsTargetIsHidden(t *testing.T) {
	t.Parallel()
	folds := []struct{ name, sender, reason string }{
		{name: "another reason", sender: apitest.ChildStatusArchitect, reason: "A different reason."},
		{name: "the exact fold from another session", sender: "ses-not-the-parents-architect"},
	}
	targets := []struct {
		name   string
		hidden bool
		status int
		code   string
	}{
		{name: "the target turned private", hidden: true, status: http.StatusBadRequest, code: "INVALID_ISSUE"},
		{name: "control: the target is still readable", status: http.StatusConflict, code: "ISSUE_CLOSED"},
	}
	for _, tc := range folds {
		for _, target := range targets {
			t.Run(tc.name+"/"+target.name, func(t *testing.T) {
				t.Parallel()
				rig := testserver.ChildStatusRig(t)
				parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
				child := rig.Issue(t, nil, parent, "testing")
				owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
				carrier, fold := foldIntoAReadableProject(t, rig, owner, child, "Keep the remaining verification in the receiving project.")
				sender := owner
				if tc.sender != apitest.ChildStatusArchitect {
					sender = rig.ProvenSession(t, tc.sender)
				}
				if target.hidden {
					hideFoldTarget(t, rig, sender, carrier)
				}
				closed := issuestatetest.ChildStatusSnapshotOf(t, rig, child)
				if tc.reason != "" {
					fold["fold_reason"] = tc.reason
				}
				other := sender.Send(t, http.MethodPatch, "/api/v2/issues/"+child, fold)
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, other); other.Code != target.status || refusal.Code != target.code {
					t.Fatalf("the fold answered %d %s, want %d %s", other.Code, other.Body, target.status, target.code)
				}
				issuestatetest.RequireChildStatusUnchanged(t, rig, closed, child)
			})
		}
	}
}

func TestAFoldAnswersAHiddenTargetLikeAnAbsentOne(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	const project = "FOLD"
	apitest.RequireTaken(t, "create the receiving project", rig.AsPerson(t, http.MethodPost, "/api/v2/projects",
		map[string]any{"key": project, "name": "Receiving work"}), http.StatusCreated)
	hidden := rig.IssueIn(t, project, "", "")
	descendant := rig.IssueIn(t, project, child, "in_progress")
	blocker := rig.IssueIn(t, project, "", "in_progress")
	apitest.RequireTaken(t, "block the child on a receiving issue", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	absent := apitest.NextIssueKey(t, rig.Database, project)
	for _, test := range []struct {
		name, target, held string
		appears, admission bool
	}{
		{name: "hidden", target: hidden, held: hidden},
		{name: "hidden until the fold holds its locks", target: hidden, held: hidden, appears: true},
		{name: "absent", target: absent, held: absent},
		{name: "hidden open descendant", target: descendant, held: descendant},
		{name: "hidden blocker of a checked admission", target: blocker, held: blocker, admission: true},
		{name: "absent beside a locked open descendant", target: absent, held: descendant},
		{name: "absent beside a locked blocker of a checked admission", target: absent, held: blocker, admission: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.SeedExec(t, rig.Database, "make the receiving project private", `update projects set visibility = 'private' where key = $1`, project)
			served, handler, pid := testserver.OneConnectionServerOn(t, (*api.ServerDepsForTest(rig.Served)), rig.Database.Pool.Config())
			if test.appears {
				(*api.ServerAfterIssueLoadForTest(served)) = func(context.Context, string) {
					if _, err := rig.Database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = $1`, project); err != nil {
						t.Errorf("make the receiving project public: %v", err)
					}
				}
			}
			caller := testserver.NewBrokerCaller(t)
			answer := apitest.LiveNamedToken(caller.Jkt)
			answer.Session = apitest.ChildStatusArchitect
			token := "token." + caller.Jkt
			rig.Broker.Says(token, answer)
			fold := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, token, map[string]any{
				"status": "done", "folded_into": test.target, "fold_reason": "The other issue holds the work.",
				"expected_sequence": apitest.IssueLastSeq(t, rig.Database, child), "check_admission": test.admission,
			})
			hold := apitest.HoldKeyOwner(t, rig.Database, test.held)
			defer hold.Release()
			refused := apitest.AnsweredAtOnce(t, hold, handler, pid, fold, "a fold into "+test.target)
			status, code, want := http.StatusBadRequest, "INVALID_ISSUE", "fold target "+test.target+" not found"
			if test.admission {
				status, code, want = http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "can check admission for a slot"
			}
			apitest.RequireRefused(t, refused, status, code)
			if !strings.Contains(refused.Body.String(), want) {
				t.Errorf("the refusal is %s, want %q", refused.Body, want)
			}
		})
	}
}

func TestAFoldRefusesATargetCreatedAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	unborn := apitest.NextIssueKey(t, rig.Database, apitest.BrokerTestProject)
	var created string
	reads := &apitest.StatementHook{Request: "the fold", SQL: "as named(key, position)"}
	reads.After = func() {
		if created != "" {
			return
		}
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "title": "Receiving work", "force": true})
		if created = apitest.DecodeBody[model.Issue](t, response).Key; created != unborn {
			t.Errorf("the project's next issue is %q (%d %s), want %s", created, response.Code, response.Body, unborn)
		}
	}
	config := rig.Database.Pool.Config()
	config.ConnConfig.Tracer = reads
	_, handler, _ := testserver.OneConnectionServerOn(t, (*api.ServerDepsForTest(rig.Served)), config)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = apitest.ChildStatusArchitect
	token := "token." + caller.Jkt
	rig.Broker.Says(token, answer)
	fold := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, token, map[string]any{
		"status": "done", "folded_into": unborn, "fold_reason": "The other issue holds the work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, child),
	})
	response := testwait.Receive(t, "the fold's answer", apitest.StartResultRequest(reads.On(handler), fold))
	if created == "" {
		t.Fatalf("the fold never read whether %s exists", unborn)
	}
	apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_ISSUE", unborn)
}

func TestAFoldRunAgainAfterADeadlockTakesATargetCreatedSinceItsFirstRun(t *testing.T) {
	apitest.ExpectConflict(t)
	rig := testserver.ChildStatusRig(t)
	ctx := context.Background()
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(core.LegionDaemonSessionPrefixForTest+apitest.BrokerTestProject))
	child := rig.Issue(t, []string{"legion"}, parent, "todo")
	caller := testserver.NewBrokerCaller(t)
	token := "token." + caller.Jkt
	rig.Broker.Says(token, testserver.LiveDaemonToken(caller.Jkt))
	deps := *api.ServerDepsForTest(rig.Served)
	_, handler, pid := testserver.OneConnectionServerOn(t, deps, deps.Store.Pool.Config())
	for round := 1; round <= 3; round++ {
		unborn := apitest.NextIssueKey(t, rig.Database, apitest.BrokerTestProject)
		gate, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = gate.Rollback(ctx) })
		if err := store.LockOwner(ctx, gate, store.IssueOwner(child)); err != nil {
			t.Fatal(err)
		}
		fold := apitest.StartResultRequest(handler, caller.Presenting(t, http.MethodPatch, "/api/v1/issues/"+child, token, map[string]any{
			"status": "done", "folded_into": unborn, "fold_reason": "The other issue holds the work.",
			"expected_sequence": apitest.IssueLastSeq(t, rig.Database, child), "check_admission": true,
		}))
		if early, answered := storetest.WaitForQueuedBehind(t, gate, pid, fold); answered {
			t.Fatalf("the fold answered %d %s before it waited for the owner lock of %s", early.Code, early.Body, child)
		}
		if created := rig.Issue(t, nil, "", ""); created != unborn {
			t.Fatalf("the project's next issue is %s, want %s", created, unborn)
		}
		locked := make(chan error, 1)
		go func() {
			locked <- issuekit.LockDeploymentIssueDependenciesForTest(ctx, gate)
		}()
		if err := testwait.Receive(t, "the test's transaction to take the dependency lock", locked); err != nil {
			if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("take the dependency lock: %v", err)
			}
			_ = gate.Rollback(ctx)
			apitest.RequireRefused(t,
				testwait.Receive(t, "the fold's answer", fold), http.StatusBadRequest, "INVALID_ISSUE", unborn)
			t.Logf("round %d: Postgres broke the cycle in the test's transaction; running again", round)
			continue
		}
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		apitest.RequireTaken(t, "the fold after its deadlock", testwait.Receive(t, "the fold's answer", fold), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "done", parent)
		mark, ok := apitest.NewestEventPayload[map[string]any](t, rig.Database, "issue.closed", child)["close"].(map[string]any)
		if !ok || mark["disposition"] != "cancelled" || mark["folded_into"] != unborn {
			t.Fatalf("the stored close has mark %v, want cancelled into %s", mark, unborn)
		}
		return
	}
	t.Fatal("in each of 3 rounds Postgres broke the cycle in the test's transaction, so no round reached the fold's deadlock")
}
