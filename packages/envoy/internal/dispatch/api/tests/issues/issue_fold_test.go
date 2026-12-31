//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newFoldParentAtTesting(t *testing.T, rig *testserver.LegionStatusRig, session string) string {
	t.Helper()
	parent := rig.Issue(t, []string{"legion"}, "", "triage")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(session))
	architect := rig.ProvenSession(t, session)
	apitest.RequireTaken(t, "the parent issue's architect sets Testing", architect.Send(t, http.MethodPatch,
		"/api/v1/issues/"+parent, map[string]any{"status": "testing"}), http.StatusOK)
	return parent
}

func TestTheCurrentParentCanCancelAVerifyingChildByFoldingIt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
				if base == "main" && head == apitest.MergeCommit {
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			}))
			testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
			const formerArchitect = "ses-former-parent-architect"
			previous := newFoldParentAtTesting(t, rig, formerArchitect)
			parent := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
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
			before := childStatusSnapshotOf(t, rig, keys...)
			requireChildStatusRefusal(t, former.Send(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusRefusal(t, rig.ProvenSession(t, childArchitect).Send(t, http.MethodPatch, path, fold),
				"STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusRefusal(t, lookalike(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
				"STATUS_WRITE_NOT_PERMITTED", "")
			for _, invalid := range []map[string]any{
				{"status": "done", "folded_into": carrier, "fold_reason": "   ", "expected_sequence": originalSeq},
				{"status": "done", "folded_into": child, "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": "BRK-99999", "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "testing", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason, "parent": previous, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason, "labels": []string{"legion"}, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason},
			} {
				response := owner.Send(t, http.MethodPatch, path, invalid)
				if response.Code != http.StatusBadRequest {
					t.Errorf("invalid fold %v answered %d %s, want 400", invalid, response.Code, response.Body)
				}
			}
			requireChildStatusUnchanged(t, rig, before, keys...)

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
			afterMove := childStatusSnapshotOf(t, rig, keys...)
			apitest.RequireTaken(t, "retry returns the committed fold after the parent architect releases its role",
				owner.Send(t, http.MethodPatch, path, fold), http.StatusOK)
			requireChildStatusUnchanged(t, rig, afterMove, keys...)
			changed := owner.Send(t, http.MethodPatch, path,
				map[string]any{"status": "done", "folded_into": carrier, "fold_reason": "A different reason.", "expected_sequence": originalSeq})
			if changed.Code != http.StatusConflict {
				t.Errorf("retry with a different reason answered %d %s, want 409", changed.Code, changed.Body)
			}
			requireChildStatusUnchanged(t, rig, afterMove, keys...)
			state := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
			apitest.RequireTaken(t, "read back the committed disposition", state, http.StatusOK)
			answer := apitest.DecodeBody[map[string]any](t, state)
			if answer["disposition"] != "cancelled" || answer["folded_into"] != carrier || answer["reason"] != reason || answer["close_sequence"] != float64(closeSeq) {
				t.Fatalf("close read is %+v, want cancellation into %s with reason %q at %d", answer, carrier, reason, closeSeq)
			}
			testserver.SetChildStatusAsPerson(t, rig, child, "testing")
			reopened := childStatusSnapshotOf(t, rig, keys...)
			retry := owner.Send(t, http.MethodPatch, path, fold)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, retry); retry.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" {
				t.Fatalf("the delayed retry after reopening answered %d %s, want 409 ISSUE_CHANGED", retry.Code, retry.Body)
			}
			originalFold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq}
			fold["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
			requireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, reopened, keys...)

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
			withClaim := childStatusSnapshotOf(t, rig, keys...)
			requireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
				"STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, withClaim, keys...)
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
			refold := apitest.DecodeBody[api.IssueCloseStateForTest](t, refoldClose)
			if refold.CloseSequence <= int64(closeSeq) || refold.CloseSequence >= refold.Revision ||
				proof.Events(t, "issue.closed") != 2 || proof.CloseRecords(t) != 0 {
				t.Fatalf("second fold receipt %+v, want one newer cancellation before the claim release and no verified close request", refold)
			}
			rig.PublishRoles(t, parent)
			refolded := childStatusSnapshotOf(t, rig, keys...)
			stale := owner.Send(t, http.MethodPatch, path, originalFold)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, stale); stale.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" {
				t.Errorf("the original request after reopening and identical refold returned %d %s, want 409 ISSUE_CHANGED", stale.Code, stale.Body)
			}
			apitest.RequireTaken(t, "the exact retry of the second fold still reads the committed close after the role ends",
				owner.Send(t, http.MethodPatch, path, fold), http.StatusOK)
			requireChildStatusUnchanged(t, rig, refolded, keys...)
			for _, check := range checks {
				proof.PassStands(t, check, model.PassStandsNo)
			}
		})
	}
}

// TestTheArchitectOfAManagingAncestorClosesEndedWorkAsCancelled: the proven architect of a
// grandparent that manages a child closes the child's ended work in one write, status done with
// fold_reason and no folded_into, although the child has a merged pull request and Verification
// checks with no standing pass and a recorded failure. Dispatch records the close as cancelled with
// the reason and no carrier, keeps the check results and the failure's record, and does not record a
// pass. A person's ordinary close of the same child is refused for its checks, a session with no
// architect role in the chain and the child's own architect are refused, and the grandparent's
// architect is refused while the child has an architect of its own. A fold still needs the current
// parent's architect.
func TestTheArchitectOfAManagingAncestorClosesEndedWorkAsCancelled(t *testing.T) {
	t.Parallel()
	rig := childStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
	grandparent := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	parent := rig.Issue(t, nil, grandparent, "testing")
	child := rig.Issue(t, nil, parent, "testing")
	sibling := rig.Issue(t, nil, parent, "testing")
	carrier := rig.Issue(t, nil, "", "in_progress")
	const childArchitect = "ses-architect-of-the-ended-child"
	rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect))
	proof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: child}
	checks := []string{"ended-check", "other-ended-check"}
	proof.ApproveVerification(t, apitest.CheckStatesBlock(checks[0], apitest.CiCheckOrdinary, "The first command exits successfully.")+
		"\n"+apitest.CheckStatesBlock(checks[1], apitest.CiCheckOrdinary, "The second command exits successfully."))
	proof.ProtectedMerge(t, 71)
	recorded := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+child+"/results", apitest.ResultBody(checks[0], "fail", apitest.HeadCommit, nil))
	apitest.RequireTaken(t, "a person records a failure of the first check", recorded, http.StatusCreated)
	failure := apitest.DecodeBody[struct {
		Result struct {
			ID      string `json:"id"`
			Verdict string `json:"verdict"`
		} `json:"result"`
	}](t, recorded).Result
	if failure.ID == "" || failure.Verdict != "fail" {
		t.Fatalf("the recorded failure answered %s, want a fail result with its id", recorded.Body)
	}
	for _, check := range checks {
		proof.PassStands(t, check, model.PassStandsNo)
	}
	path := "/api/v2/issues/" + child

	ordinary := rig.AsPerson(t, http.MethodPatch, path, map[string]any{"status": "done"})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, ordinary); ordinary.Code != http.StatusConflict || refusal.Code != "ISSUE_CHECKS_NOT_PASSING" {
		t.Fatalf("a person's ordinary close answered %d %s, want 409 ISSUE_CHECKS_NOT_PASSING", ordinary.Code, ordinary.Body)
	}

	const reason = "The work ended without delivery: the product dropped the feature."
	ended := map[string]any{"status": "done", "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, child)}
	keys := []string{grandparent, parent, child}
	before := childStatusSnapshotOf(t, rig, keys...)
	ancestor := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	requireChildStatusRefusal(t, rig.ProvenSession(t, "ses-no-architect-in-the-chain").Send(t, http.MethodPatch, path, ended),
		"STATUS_WRITE_NOT_PERMITTED", "")
	requireChildStatusRefusal(t, rig.ProvenSession(t, childArchitect).Send(t, http.MethodPatch, path, ended),
		"STATUS_WRITE_NOT_PERMITTED", "")
	requireChildStatusRefusal(t, ancestor.Send(t, http.MethodPatch, path, ended), "STATUS_WRITE_NOT_PERMITTED", "no other proven architect")
	requireChildStatusUnchanged(t, rig, before, keys...)

	rig.PublishRoles(t, child)
	ended["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
	apitest.RequireTaken(t, "the grandparent's proven architect closes the ended child once it has no architect of its own",
		ancestor.Send(t, http.MethodPatch, path, ended), http.StatusOK)
	read := testserver.RuleRig{Database: rig.Database}
	read.RequireIssue(t, child, "done", parent)
	mark, ok := apitest.NewestEventPayload[map[string]any](t, rig.Database, "issue.closed", child)["close"].(map[string]any)
	requestID, present := mark["request_id"]
	_, carried := mark["folded_into"]
	actor, proven := mark["actor"].(map[string]any)
	if !ok || mark["disposition"] != "cancelled" || mark["reason"] != reason || carried || !present || requestID != nil ||
		!proven || actor["id"] != apitest.ChildStatusArchitect || actor["proven"] != true {
		t.Fatalf("the ended close has mark %v, want cancelled with %q, no folded_into, a null request_id and the ancestor's proven session", mark, reason)
	}
	var closedSeq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`,
		child).Scan(&closedSeq); err != nil {
		t.Fatalf("read the issue.closed of %s: %v", child, err)
	}
	state := rig.AsPerson(t, http.MethodGet, path+"/close", nil)
	apitest.RequireTaken(t, "read the ended close", state, http.StatusOK)
	answer := apitest.DecodeBody[map[string]any](t, state)
	closeRequest, named := answer["close_request_id"]
	if _, carried := answer["folded_into"]; answer["disposition"] != "cancelled" || answer["reason"] != reason || !named || closeRequest != nil ||
		answer["close_sequence"] != float64(closedSeq) || carried {
		t.Fatalf("the close read is %+v, want a cancellation with reason %q, close_request_id null, close_sequence %d and no carrier", answer, reason, closedSeq)
	}
	for _, check := range checks {
		proof.PassStands(t, check, model.PassStandsNo)
	}
	kept := false
	for _, result := range apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, child), checks[0]).Results {
		kept = kept || result.ID == failure.ID && result.Verdict == "fail" && result.Retracted == nil
	}
	var rows int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results where id::text = $1`, failure.ID).Scan(&rows); err != nil {
		t.Fatalf("read the record of result %s: %v", failure.ID, err)
	}
	if !kept || rows != 1 {
		t.Fatalf("after the ended close the failure %s is in the results read: %v, and its record has %d rows, want it unretracted and one row", failure.ID, kept, rows)
	}
	if records := proof.CloseRecords(t); records != 0 {
		t.Fatalf("the ended close made %d verified close requests, want none", records)
	}

	fold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": "The carrier takes over the sibling's work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, sibling)}
	requireChildStatusRefusal(t, ancestor.Send(t, http.MethodPatch, "/api/v2/issues/"+sibling, fold), "STATUS_WRITE_NOT_PERMITTED", "current parent's proven architect")
	const parentArchitect = "ses-architect-of-the-parent"
	rig.PublishRoles(t, parent, testserver.ArchitectOf(parentArchitect))
	fold["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, sibling)
	apitest.RequireTaken(t, "the parent's proven architect folds the sibling",
		rig.ProvenSession(t, parentArchitect).Send(t, http.MethodPatch, "/api/v2/issues/"+sibling, fold), http.StatusOK)
	read.RequireIssue(t, sibling, "done", parent)
}

// TestAnEndedCloseWaitsForEachDirectChild: an ended close of an issue with a direct child that is
// not done is refused 409 CLOSE_CHILD_OPEN, naming the child, on /api/v1 and /api/v2, in a project
// the parent-status rule lists and in one it does not; once the child is done, the same close is
// taken. The verified close's reasoned cancellation is the control that the child holds a close.
func TestAnEndedCloseWaitsForEachDirectChild(t *testing.T) {
	t.Parallel()
	for _, project := range []struct {
		name string
		rig  func(t *testing.T) *testserver.LegionStatusRig
	}{
		{"a project the parent-status rule does not list", func(t *testing.T) *testserver.LegionStatusRig {
			return testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
		}},
		{"a project the parent-status rule lists", childStatusRig},
	} {
		t.Run(project.name, func(t *testing.T) {
			t.Parallel()
			rig := project.rig(t)
			root := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
			issue := rig.Issue(t, nil, root, "testing")
			open := rig.Issue(t, nil, issue, "testing")
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			const reason = "The parent work was dropped."
			control := architect.Send(t, http.MethodPost, "/api/v2/issues/"+issue+"/close", map[string]any{
				"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, issue), "reason": reason,
			})
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, control); control.Code != http.StatusConflict || refusal.Code != "CLOSE_CHILD_OPEN" {
				t.Fatalf("the reasoned verified close with an open child answered %d %s, want 409 CLOSE_CHILD_OPEN", control.Code, control.Body)
			}
			read := testserver.RuleRig{Database: rig.Database}
			for _, version := range []string{"v1", "v2"} {
				ended := architect.Send(t, http.MethodPatch, "/api/"+version+"/issues/"+issue, map[string]any{
					"status": "done", "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, issue),
				})
				refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, ended)
				if ended.Code != http.StatusConflict || refusal.Code != "CLOSE_CHILD_OPEN" || !strings.Contains(refusal.Error, open) {
					t.Fatalf("the %s ended close of %s with its open child %s answered %d %s, want 409 CLOSE_CHILD_OPEN naming the child",
						version, issue, open, ended.Code, ended.Body)
				}
				read.RequireIssue(t, issue, "testing", root)
				read.RequireIssue(t, open, "testing", issue)
			}
			apitest.RequireTaken(t, "the root's architect closes the open child as ended", architect.Send(t, http.MethodPatch, "/api/v2/issues/"+open,
				map[string]any{"status": "done", "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, open)}), http.StatusOK)
			apitest.RequireTaken(t, "the root's architect closes the issue as ended once its child is done", architect.Send(t, http.MethodPatch, "/api/v2/issues/"+issue,
				map[string]any{"status": "done", "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, issue)}), http.StatusOK)
			read.RequireIssue(t, issue, "done", root)
		})
	}
}

// TestAnEndedCloseTakesTheNearestArchitectOfItsOwnTree: an ended close takes the proven architect
// of the nearest issue above, within the issue's Legion tree, that has one. A grandparent's
// architect ends a child whose parent has no architect, and a session with no architect role is
// refused. An outer root's architect cannot end a reparented root that the daemon reports as its own
// tree root, nor a child of that root: not while the root has its own architect, and not once that
// architect left, since the walk stops at the reported root. This holds also where the outer root
// is the reported root's direct Dispatch parent. The reparented root's architect ends its child.
func TestAnEndedCloseTakesTheNearestArchitectOfItsOwnTree(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	outer := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	endedBody := func(key string) map[string]any {
		return map[string]any{"status": "done", "fold_reason": "The work ended without delivery.", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, key)}
	}
	read := testserver.RuleRig{Database: rig.Database}

	root := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	middle := rig.Issue(t, nil, root, "testing")
	leaf := rig.Issue(t, nil, middle, "testing")
	requireChildStatusRefusal(t, rig.ProvenSession(t, "ses-no-architect-in-the-chain").Send(t, http.MethodPatch, "/api/v2/issues/"+leaf, endedBody(leaf)),
		"STATUS_WRITE_NOT_PERMITTED", "")
	apitest.RequireTaken(t, "the grandparent's architect ends a child whose parent has no architect",
		outer.Send(t, http.MethodPatch, "/api/v2/issues/"+leaf, endedBody(leaf)), http.StatusOK)
	read.RequireIssue(t, leaf, "done", middle)

	unclaimed := rig.Issue(t, nil, root, "testing")
	reparented := rig.Issue(t, []string{"legion"}, unclaimed, "testing")
	const ownArchitect = "ses-architect-of-the-reparented-root"
	rig.PublishRoles(t, reparented, testserver.ArchitectOf(ownArchitect))
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, reparented, legion.FieldTree, fmt.Sprintf("%q", reparented), time.Now())
	below := rig.Issue(t, nil, reparented, "testing")
	requireChildStatusRefusal(t, outer.Send(t, http.MethodPatch, "/api/v2/issues/"+reparented, endedBody(reparented)), "STATUS_WRITE_NOT_PERMITTED", "")
	requireChildStatusRefusal(t, outer.Send(t, http.MethodPatch, "/api/v2/issues/"+below, endedBody(below)), "STATUS_WRITE_NOT_PERMITTED", "")
	rig.PublishRoles(t, reparented)
	requireChildStatusRefusal(t, outer.Send(t, http.MethodPatch, "/api/v2/issues/"+below, endedBody(below)), "STATUS_WRITE_NOT_PERMITTED", "")
	read.RequireIssue(t, reparented, "testing", unclaimed)
	read.RequireIssue(t, below, "testing", reparented)
	rig.PublishRoles(t, reparented, testserver.ArchitectOf(ownArchitect))
	apitest.RequireTaken(t, "the reparented root's architect ends its child",
		rig.ProvenSession(t, ownArchitect).Send(t, http.MethodPatch, "/api/v2/issues/"+below, endedBody(below)), http.StatusOK)
	read.RequireIssue(t, below, "done", reparented)

	direct := rig.Issue(t, []string{"legion"}, root, "testing")
	rig.PublishRoles(t, direct, testserver.ArchitectOf("ses-architect-of-the-root-under-its-direct-parent"))
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, direct, legion.FieldTree, fmt.Sprintf("%q", direct), time.Now())
	requireChildStatusRefusal(t, outer.Send(t, http.MethodPatch, "/api/v2/issues/"+direct, endedBody(direct)), "STATUS_WRITE_NOT_PERMITTED", "")
	read.RequireIssue(t, direct, "testing", root)
}

func TestAFoldLetsTheDaemonCloseTheVerifyingChildsGrant(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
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
	requireChildStatusRefusal(t, owner.Send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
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
	beforeRelease := childStatusSnapshotOf(t, rig, child)
	stale := daemon.Send(t, http.MethodPost, path+"/tasks/work/release/close",
		map[string]any{"team_run": team, "attempt": grant.Attempt})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, stale); stale.Code != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the old grant's release returned %d %s, want 409 RUN_REPORT_CONFLICT", stale.Code, stale.Body)
	}
	requireChildStatusUnchanged(t, rig, beforeRelease, child)
	workflow, current := read()
	attempt := workflow.Attempt(replacement.Attempt)
	if !workflow.Open || current.Attempt != replacement.Attempt || current.TeamRun != team || current.ClosedAt != nil ||
		attempt == nil || attempt.Report != nil || attempt.PassStands {
		t.Fatalf("stale release left the replacement grant %+v and attempt %+v, want open without a report or pass", current, attempt)
	}
}

func TestAFoldKeepsTheCloseVisibleWhenTheReceivingProjectIsHidden(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	owner := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	const project = "FOLD"
	apitest.RequireTaken(t, "create a visible receiving project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": "Receiving work"}), http.StatusCreated)
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Receiving work"})
	apitest.RequireTaken(t, "create a receiving issue", created, http.StatusCreated)
	carrier := apitest.DecodeBody[model.Issue](t, created).Key
	if carrier == "" {
		t.Fatal("the receiving issue has no key")
	}
	readPath := "/api/v2/issues/" + child + "/close"
	const reason = "Keep the remaining verification in the receiving project."
	expected := apitest.IssueLastSeq(t, rig.Database, child)
	apitest.RequireTaken(t, "the parent architect folds into a readable issue in another project",
		owner.Send(t, http.MethodPatch, "/api/v2/issues/"+child,
			map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": expected}), http.StatusOK)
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

	apitest.SeedExec(t, rig.Database, "make the receiving project private", `update projects set visibility = 'private' where key = $1`, project)
	if got := owner.Send(t, http.MethodGet, "/api/v2/issues/"+carrier, nil); got.Code == http.StatusOK {
		t.Fatalf("the source-project credential can still read the receiving issue: %s", got.Body)
	}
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
	before := childStatusSnapshotOf(t, rig, otherChild)
	denied := owner.Send(t, http.MethodPatch, "/api/v2/issues/"+otherChild,
		map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, otherChild)})
	if denied.Code != http.StatusBadRequest {
		t.Fatalf("unreadable fold target answered %d %s, want 400", denied.Code, denied.Body)
	}
	requireChildStatusUnchanged(t, rig, before, otherChild)
}

func TestAFoldAnswersAHiddenTargetLikeAnAbsentOne(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	const project = "FOLD"
	apitest.RequireTaken(t, "create the receiving project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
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
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "testing")
	unborn := apitest.NextIssueKey(t, rig.Database, apitest.BrokerTestProject)
	served, handler, _ := testserver.OneConnectionServerOn(t, (*api.ServerDepsForTest(rig.Served)), rig.Database.Pool.Config())
	(*api.ServerAfterIssueLoadForTest(served)) = func(context.Context, string) {
		created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "title": "Receiving work", "force": true})
		if key := apitest.DecodeBody[model.Issue](t, created).Key; key != unborn {
			t.Errorf("the project's next issue is %q (%d %s), want %s", key, created.Code, created.Body, unborn)
		}
	}
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = apitest.ChildStatusArchitect
	token := "token." + caller.Jkt
	rig.Broker.Says(token, answer)
	fold := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, token, map[string]any{
		"status": "done", "folded_into": unborn, "fold_reason": "The other issue holds the work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, child),
	})
	apitest.RequireRefused(t, <-apitest.StartResultRequest(handler, fold), http.StatusBadRequest, "INVALID_ISSUE")
}

func TestAFoldRunAgainAfterADeadlockRefusesATargetCreatedSinceItsFirstRead(t *testing.T) {
	rig := childStatusRig(t)
	ctx := context.Background()
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(core.LegionDaemonSessionPrefixForTest+apitest.BrokerTestProject))
	child := rig.Issue(t, []string{"legion"}, parent, "todo")
	caller := testserver.NewBrokerCaller(t)
	token := "token." + caller.Jkt
	rig.Broker.Says(token, testserver.LiveDaemonToken(caller.Jkt))
	handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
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
			locked <- core.LockDeploymentIssueDependenciesForTest(ctx, gate)
		}()
		if err := testwait.Receive(t, "the test's transaction to take the dependency lock", locked); err != nil {
			if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("take the dependency lock: %v", err)
			}
			_ = gate.Rollback(ctx)
			apitest.RequireRefusedNaming(t, "the fold whose cycle Postgres broke in the test's transaction",
				testwait.Receive(t, "the fold's answer", fold), http.StatusBadRequest, "INVALID_ISSUE", unborn)
			t.Logf("round %d: Postgres broke the cycle in the test's transaction; running again", round)
			continue
		}
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		apitest.RequireRefusedNaming(t, "the fold after its deadlock",
			testwait.Receive(t, "the fold's answer", fold), http.StatusBadRequest, "INVALID_ISSUE", unborn)
		return
	}
	t.Fatal("in each of 3 rounds Postgres broke the cycle in the test's transaction, so no round reached the fold's deadlock")
}
