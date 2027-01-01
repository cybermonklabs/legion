//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// foldRig is a child its current parent's proven architect may cancel by folding, with a
// cross-project grandchild beneath it, a second cross-project grandchild that is closed, and
// another team's root beneath nothing of this tree. A fold is a cancelled close: it records
// `disposition: cancelled` on its issue.closed event without setting the reasoned close's flag,
// which is why these cases drive the fold rather than only the reasoned close.
type foldRig struct {
	rig                                             *testserver.LegionStatusRig
	parent, child, carrier, grandchild, closedGrand string
	outsider                                        string
	fold                                            map[string]any
	owner                                           apitest.LegionCredential
}

func newFoldRig(t *testing.T) foldRig {
	t.Helper()
	// provenSessionsRigOn, not childStatusRigOn: the latter turns on the parent-status rule for
	// this project, and that rule refuses any close of an issue whose child is not done — so under
	// it a cancelled close can never have an open descendant to notify. Measured: with the rule
	// on, the fold of a child with an open cross-project grandchild answered 409
	// PARENT_STATUS_CONFLICT. The rule is per project, so the case that can fan out is the project
	// without it.
	rig := testserver.ProvenSessionsRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
	testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
	f := foldRig{rig: rig}
	f.parent = newFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	f.child = rig.Issue(t, nil, f.parent, "testing")
	f.carrier = rig.Issue(t, nil, "", "in_progress")
	f.grandchild = rig.IssueIn(t, apitest.LegionOtherProject, f.child, "in_progress", "legion")
	f.closedGrand = rig.IssueIn(t, apitest.LegionOtherProject, f.child, "done")
	f.outsider = rig.IssueIn(t, apitest.LegionOtherProject, "", "in_progress", "legion")
	proof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: f.child}
	proof.ApproveVerification(t, apitest.CheckStatesBlock("remaining-check", apitest.CiCheckOrdinary, "The command exits successfully."))
	proof.ProtectedMerge(t, 71)
	// The source's sequence is driven past every recipient's, as in the backlog cases: where the
	// two meet, a by_seq read from the recipient's row reads as correct.
	for range 4 {
		if moved := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+f.child, map[string]any{"title": rig.Title()}); moved.Code != http.StatusOK {
			t.Fatalf("drive the sequence of %s: status=%d body=%s", f.child, moved.Code, moved.Body.String())
		}
	}
	f.fold = map[string]any{"status": "done", "folded_into": f.carrier, "fold_reason": "The carrier now holds the unfinished checks.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, f.child)}
	f.owner = rig.ProvenSession(t, apitest.ChildStatusArchitect)
	return f
}

func (f foldRig) foldChild(t *testing.T) {
	t.Helper()
	apitest.RequireTaken(t, "the current parent's proven architect cancels the child by folding",
		f.owner.Send(t, http.MethodPatch, "/api/v2/issues/"+f.child, f.fold), http.StatusOK)
}

// TestACancelledCloseByFoldFansOutToTheCrossProjectDescendants is the cancelled-close trigger,
// with the reach boundary beside it: another team's root and a closed grandchild are not notified.
func TestACancelledCloseByFoldFansOutToTheCrossProjectDescendants(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("premise: the rig holds stop notifications %+v before the fold, want none", notices)
	}
	f.foldChild(t)

	// The premise of what follows: the write really was a cancelled close.
	payload := apitest.NewestEventPayload[map[string]any](t, f.rig.Database, "issue.closed", f.child)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != "cancelled" {
		t.Fatalf("premise: the fold of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
	}
	notices := stopNotices(t, f.rig)
	if got, want := reachedBy(notices), []string{f.grandchild}; !slices.Equal(got, want) {
		t.Fatalf("the fold of %s notified %v, want exactly %v: %s is closed and %s is another team's root",
			f.child, got, want, f.closedGrand, f.outsider)
	}
	source := f.rig.LastSeqOf(t, f.child)
	got := notices[0]
	if got.by != f.child || got.cause != contracts.DispatchStopCauseCancelled || got.bySeq != source {
		t.Fatalf("the notification on %s = by %q, cause %q, by_seq %d; want %s, %s, %d",
			got.issue, got.by, got.cause, got.bySeq, f.child, contracts.DispatchStopCauseCancelled, source)
	}
	if got.seq == got.bySeq {
		t.Fatalf("the notification on %s carries by_seq %d, also its own sequence: this case cannot tell the two apart", got.issue, got.bySeq)
	}
}

// TestARefusedFoldNotifiesNobody is the acceptance counterpart turned around: the same fold sent
// by a caller the fold refuses writes no cancellation, so it must notify nobody. A producer that
// fanned out before its write's authorization would fail here.
func TestARefusedFoldNotifiesNobody(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	stranger := f.rig.ProvenSession(t, "ses-not-the-parents-architect")
	requireChildStatusRefusal(t, stranger.Send(t, http.MethodPatch, "/api/v2/issues/"+f.child, f.fold), "STATUS_WRITE_NOT_PERMITTED", "")
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("a refused fold notified %+v, want nobody", notices)
	}
	// And the same rig does notify on the permitted fold, so the silence above is the refusal's.
	f.foldChild(t)
	if notices := stopNotices(t, f.rig); len(notices) == 0 {
		t.Fatal("the permitted fold in the same rig notified nobody: the case above proves nothing")
	}
}

// TestARepeatedFoldDoesNotFanOutAgain is REPLAY at the producer: the exact retry of a fold
// returns the already closed issue (issue_patch.go's retry path) and must write no second
// notification. The receiver's fence is the second line against a replay; this is the first.
func TestARepeatedFoldDoesNotFanOutAgain(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.foldChild(t)
	first := stopNotices(t, f.rig)
	if len(first) != 1 {
		t.Fatalf("premise: the fold notified %+v, want one notification", first)
	}
	f.foldChild(t)
	if again := stopNotices(t, f.rig); len(again) != len(first) {
		t.Fatalf("the repeated fold left %d notifications, want the first fold's %d alone: %+v", len(again), len(first), again)
	}
}

// TestAnOrdinaryCloseIsNotACancellation pins the predicate's other side: a close that records any
// disposition but cancelled stops nothing and notifies nobody. It closes an issue with no merged
// pull request and no Verification document, which is what lets a person's plain close through —
// the fold rig's child has a merged pull request whose checks do not pass, and a person's close of
// it answered 409 ISSUE_CHECKS_NOT_PASSING.
func TestAnOrdinaryCloseIsNotACancellation(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	plain := f.rig.Issue(t, []string{"legion"}, "", "in_progress")
	beneath := f.rig.IssueIn(t, apitest.LegionOtherProject, plain, "in_progress", "legion")
	// The tree the pass-through walk reaches into: a closed child with an open issue beneath it.
	// A pass-through that leaked into non-cancellations would notify the issue beneath it here.
	closedChild := f.rig.IssueIn(t, apitest.LegionOtherProject, plain, "in_progress", "legion")
	underClosed := f.rig.IssueIn(t, apitest.LegionOtherProject, closedChild, "in_progress", "legion")
	f.rig.MoveAsPerson(t, closedChild, "done")
	if closed := f.rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+plain, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
		t.Fatalf("a person's ordinary close of %s: status=%d body=%s", plain, closed.Code, closed.Body.String())
	}
	payload := apitest.NewestEventPayload[map[string]any](t, f.rig.Database, "issue.closed", plain)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] == "cancelled" {
		t.Fatalf("premise: the person's close of %s recorded close %v, want a disposition other than cancelled", plain, payload["close"])
	}
	// The premise that makes this a discriminating negative: open cross-project recipients exist
	// at the moment of the close, one directly beneath and one beneath a closed child. Without
	// them, a predicate that fanned out on EVERY issue.closed would also notify nobody.
	for _, key := range []string{beneath, underClosed} {
		if open := f.rig.IssueStatus(t, key); open == "done" {
			t.Fatalf("premise: %s stands %s at the close, want it open so a wrong predicate has someone to notify", key, open)
		}
	}
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("an ordinary close notified %+v, want nobody", notices)
	}
}

func (f foldRig) reasonedClose(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return f.owner.Send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, f.rig.Database, f.child),
		"reason": "The parent cancels the unfinished checks; the work is no longer wanted.",
	})
}

// TestARefusedReasonedCloseNotifiesNobody is the owner's accepted empty case: no write, because the
// close was refused. The route refuses a reasoned cancellation while any child is open, 409
// CLOSE_CHILD_OPEN — its own documentation says it "permits cancellation when verification finds
// unfinished work and no child is open".
func TestARefusedReasonedCloseNotifiesNobody(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	testserver.WantCloseRefused(t, f.reasonedClose(t), apicode.CloseChildOpen, f.grandchild)
	if status := f.rig.IssueStatus(t, f.child); status == "done" {
		t.Fatalf("the refused close left %s done, want it open with %s beneath it", f.child, f.grandchild)
	}
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("a refused reasoned close notified %+v, want nobody", notices)
	}
}

// TestAReasonedCancelledCloseReachesTheOpenGrandchildBeneathAClosedChild is the owner's required
// case, through the close route: a successful reasoned cancellation, its child Y closed, and Y's
// child Z open in another project. Z receives the stop; the closed Y is passed through and is not
// notified itself.
func TestAReasonedCancelledCloseReachesTheOpenGrandchildBeneathAClosedChild(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	closedChild := f.rig.IssueIn(t, apitest.LegionOtherProject, f.child, "in_progress", "legion")
	openUnderClosed := f.rig.IssueIn(t, apitest.LegionOtherProject, closedChild, "in_progress", "legion")
	// Every direct child closed, or the route refuses the cancellation (the case above).
	for _, key := range []string{f.grandchild, closedChild} {
		f.rig.MoveAsPerson(t, key, "done")
	}
	cancelled := f.reasonedClose(t)
	record := testserver.WantClosed(t, cancelled, core.CloseOutcomeClosedForTest)
	payload := apitest.NewestEventPayload[map[string]any](t, f.rig.Database, "issue.closed", f.child)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != "cancelled" {
		t.Fatalf("premise: the reasoned close of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
	}
	notices := stopNotices(t, f.rig)
	if got, want := reachedBy(notices), []string{openUnderClosed}; !slices.Equal(got, want) {
		t.Fatalf("the reasoned cancellation of %s notified %v, want exactly %v: %s beneath the closed %s, and not the closed %s itself",
			f.child, got, want, openUnderClosed, closedChild, closedChild)
	}
	source := f.rig.LastSeqOf(t, f.child)
	if got := notices[0]; got.by != f.child || got.cause != contracts.DispatchStopCauseCancelled || got.bySeq != source || got.seq == got.bySeq {
		t.Fatalf("the notification on %s = by %q, cause %q, by_seq %d at its own sequence %d; want %s, %s, %d, and two different sequences",
			got.issue, got.by, got.cause, got.bySeq, got.seq, f.child, contracts.DispatchStopCauseCancelled, source)
	}
	replay := f.owner.Send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", map[string]any{
		"request_id": record.RequestID, "expected_revision": record.ExpectedRevision, "reason": record.Reason,
	})
	if replay.Code != http.StatusOK || !sameCloseRecord(replay, cancelled) {
		t.Fatalf("the repeated reasoned close answered %d %s, want the first answer %s", replay.Code, replay.Body.String(), cancelled.Body.String())
	}
	f.requireCancelledNotices(t, "the repeated reasoned cancellation", []string{openUnderClosed})
}

// TestAVerifiedCloseIsNotACancellation is the verified-close negative, on the tree the pass-through
// reaches into: the verified issue's child closed and an open issue beneath that child in another
// project. A verified close refuses while a direct child is open, so the child is closed first; the
// open issue beneath it is the recipient a leaking pass-through would notify.
func TestAVerifiedCloseIsNotACancellation(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLX")
	rig.ProtectedMerge(t, 70)
	child := testserver.IssueInRepository(t, rig.Handler, "VCLY", apitest.CloseRepo, "A cross-project child of the verified issue")
	grandchild := testserver.IssueInRepository(t, rig.Handler, "VCLZ", apitest.CloseRepo, "An open issue beneath the closed child")
	for _, edge := range []struct{ key, parent, status string }{
		{child.Key, rig.Issue, "in_progress"}, {grandchild.Key, child.Key, "in_progress"}, {child.Key, "", "done"},
	} {
		body := map[string]any{"status": edge.status}
		if edge.parent != "" {
			body["parent"] = edge.parent
		}
		if moved := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+edge.key, body, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("premise: move %s to %v: status=%d body=%s", edge.key, body, moved.Code, moved.Body.String())
		}
	}
	answer := rig.Close(t, testserver.TourPerson("alice"), uuid.NewString(), rig.Revision(t))
	var count int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1`, contracts.DispatchIssueStopped).Scan(&count); err != nil {
		t.Fatalf("count the stop notifications: %v", err)
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("the verified close of %s, its child %s closed and %s open beneath it, answered %d %s; want 200 so the negative has a recipient",
			rig.Issue, child.Key, grandchild.Key, answer.Code, answer.Body.String())
	}
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition == model.IssueCloseCancelled {
		t.Fatalf("premise: the verified close recorded %+v, want a disposition other than cancelled", mark)
	}
	if count != 0 {
		t.Fatalf("a verified close with %s open beneath its closed child notified %d issues, want none", grandchild.Key, count)
	}
}

// TestAFoldReachesTheOpenGrandchildBeneathAClosedChild is the fold counterpart of the reasoned
// case: the folded child's own child closed, and an open issue beneath that in another project. It
// is reached, and so is the open grandchild directly beneath the folded child.
func TestAFoldReachesTheOpenGrandchildBeneathAClosedChild(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	closedChild := f.rig.IssueIn(t, apitest.BrokerTestProject, f.child, "in_progress", "legion")
	openUnderClosed := f.rig.IssueIn(t, apitest.LegionOtherProject, closedChild, "in_progress", "legion")
	f.rig.MoveAsPerson(t, closedChild, "done")
	if got := f.rig.IssueStatus(t, openUnderClosed); got == "done" {
		t.Fatalf("premise: %s stands %s, want it open beneath the closed %s", openUnderClosed, got, closedChild)
	}
	// Adding children wrote events on the child, so the sequence the fold read at seed time is
	// stale: the fold must carry the current one, or it is refused 409 ISSUE_CHANGED.
	f.fold["expected_sequence"] = apitest.IssueLastSeq(t, f.rig.Database, f.child)
	f.foldChild(t)
	want := []string{f.grandchild, openUnderClosed}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, f.rig)); !slices.Equal(got, want) {
		t.Fatalf("the fold of %s notified %v, want exactly %v: %s beneath the closed %s, %s directly beneath, and not the closed %s itself",
			f.child, got, want, openUnderClosed, closedChild, f.grandchild, closedChild)
	}
}

// TestTheWalkPassesAClosedIntermediateInEveryProject is the Dispatch twin of
// TestTheLocalStopPassesAClosedIntermediate (daemon/internal/workflow): the same shape, root X
// stopped, a closed child, an open issue beneath it. The two halves live in two Go modules, so they
// are two test files. Every open row beneath a closed child gets a notice, whatever its project:
//   - beneath a closed child of X's own project, an open issue of X's project, which X's own daemon
//     also reaches through the closed child (the local twin measures that walk);
//   - beneath the same closed child, an open issue of another project;
//   - beneath a closed child of ANOTHER project, an open issue of that project.
//
// The closed children are passed through and not notified.
func TestTheWalkPassesAClosedIntermediateInEveryProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
	root := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	closedLocal := rig.IssueIn(t, apitest.BrokerTestProject, root, "in_progress", "legion")
	localUnder := rig.IssueIn(t, apitest.BrokerTestProject, closedLocal, "in_progress", "legion")
	foreignUnder := rig.IssueIn(t, apitest.LegionOtherProject, closedLocal, "in_progress", "legion")
	closedForeign := rig.IssueIn(t, apitest.LegionOtherProject, root, "in_progress", "legion")
	foreignUnderForeign := rig.IssueIn(t, apitest.LegionOtherProject, closedForeign, "in_progress", "legion")
	for _, key := range []string{closedLocal, closedForeign} {
		rig.MoveAsPerson(t, key, "done")
	}
	rig.MoveAsPerson(t, root, "backlog")
	want := []string{localUnder, foreignUnder, foreignUnderForeign}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
		t.Fatalf("the backlog of %s notified %v, want exactly %v: every open row beneath the closed %s and %s, and not those closed children",
			root, got, want, closedLocal, closedForeign)
	}
}
