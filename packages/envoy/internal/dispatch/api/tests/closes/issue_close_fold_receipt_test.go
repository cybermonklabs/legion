//go:build testhooks

package closes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// newestCloseSeq is the sequence of the issue's newest issue.closed event.
func newestCloseSeq(t *testing.T, rig *testserver.LegionStatusRig, key string) float64 {
	t.Helper()
	var seq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'issue.closed'
		order by seq desc limit 1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the newest issue.closed of %s: %v", key, err)
	}
	return float64(seq)
}

// A fold and a managing parent's reasoned cancellation both close a child as cancelled. The daemon
// reads GET /close to learn whether a child it settled was folded, so the read names the request
// the close carries: null for a fold, and the cancellation's own request for a reasoned one.
func TestTheCloseReadNamesNoRequestForAFoldAndTheRequestOfAReasonedCancellation(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	managing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	carrier := rig.Issue(t, nil, "", "in_progress")
	readClose := func(t *testing.T, child string) map[string]any {
		t.Helper()
		response := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
		apitest.RequireTaken(t, "read the close of "+child, response, http.StatusOK)
		return apitest.DecodeBody[map[string]any](t, response)
	}

	folded := rig.Issue(t, nil, parent, "testing")
	apitest.RequireTaken(t, "the managing parent folds a child", managing.Send(t, http.MethodPatch, "/api/v2/issues/"+folded, map[string]any{
		"status": "done", "folded_into": carrier, "fold_reason": "The receiving issue carries the remaining work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, folded),
	}), http.StatusOK)
	fold := readClose(t, folded)
	foldRequest, named := fold["close_request_id"]
	if fold["disposition"] != "cancelled" || fold["folded_into"] != carrier || fold["close_sequence"] != newestCloseSeq(t, rig, folded) {
		t.Fatalf("the fold's close read is %+v, want a cancellation into %s at its close event", fold, carrier)
	}
	if !named || foldRequest != nil {
		t.Fatalf("the fold's close read is %+v, want close_request_id present and null", fold)
	}

	cancelled := rig.Issue(t, nil, parent, "todo")
	path := "/api/v2/issues/" + cancelled + "/close"
	requestID := uuid.NewString()
	body := map[string]any{"request_id": requestID, "expected_revision": apitest.IssueLastSeq(t, rig.Database, cancelled)}
	testserver.WantCloseRefused(t, managing.Send(t, http.MethodPost, path, map[string]any{
		"request_id": uuid.NewString(), "expected_revision": body["expected_revision"],
	}), apicode.CloseDeliveryMissing)
	const reason = "The child will not deliver its work."
	body["reason"] = reason
	stranger := rig.ProvenSession(t, "ses-not-the-parents-architect")
	testserver.WantCloseError(t, stranger.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	testserver.WantCloseError(t, daemon.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	body["request_id"] = "not-a-uuid"
	testserver.WantCloseError(t, managing.Send(t, http.MethodPost, path, body), apicode.CloseInput)
	body["request_id"] = requestID
	first := managing.Send(t, http.MethodPost, path, body)
	if record := testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest); record.Actor != (core.IssueCloseActorForTest{Kind: "session", ID: apitest.ChildStatusArchitect}) ||
		record.RequestID != requestID || record.Reason != reason {
		t.Fatalf("the cancellation answered %+v, want its architect, request %s and reason %q", record, requestID, reason)
	}
	cancellation := readClose(t, cancelled)
	if cancellation["disposition"] != "cancelled" || cancellation["close_sequence"] != newestCloseSeq(t, rig, cancelled) {
		t.Fatalf("the reasoned cancellation's close read is %+v, want a cancellation at its close event", cancellation)
	}
	if _, target := cancellation["folded_into"]; target || cancellation["close_request_id"] != requestID {
		t.Fatalf("the reasoned cancellation's close read is %+v, want close_request_id %s and no folded_into", cancellation, requestID)
	}

	rig.PublishRoles(t, parent, testserver.ArchitectOf("ses-replacement-architect"))
	if again := managing.Send(t, http.MethodPost, path, body); again.Code != http.StatusOK || !sameCloseRecord(again, first) {
		t.Fatalf("the original architect's replay answered %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
	}
	body["request_id"] = uuid.NewString()
	testserver.WantCloseError(t, managing.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
}

// close_request_id names the request of every close that has one: a verified close names its
// request, and a person's ordinary close names none.
func TestTheCloseReadNamesTheRequestOfAVerifiedCloseAndNoneForAnOrdinaryClose(t *testing.T) {
	t.Parallel()
	readClose := func(t *testing.T, rig testserver.CloseRig) map[string]any {
		t.Helper()
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
		return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read the close of "+rig.Issue,
			rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon}, "")), http.StatusOK))
	}

	verified := testserver.NewCloseRig(t, "CRQV")
	verified.ProtectedMerge(t, 70)
	request := uuid.NewString()
	testserver.WantClosed(t, verified.Close(t, verified.Daemon, request, verified.Revision(t)), core.CloseOutcomeClosedForTest)
	if read := readClose(t, verified); read["disposition"] != "verified" || read["close_request_id"] != request {
		t.Fatalf("the verified close read is %+v, want disposition verified and close_request_id %s", read, request)
	}

	ordinary := testserver.NewCloseRig(t, "CRQO")
	ordinary.PatchDone(t, ordinary.Issue)
	read := readClose(t, ordinary)
	named, present := read["close_request_id"]
	if read["disposition"] != "ordinary" || !present || named != nil {
		t.Fatalf("the ordinary close read is %+v, want disposition ordinary and close_request_id present and null", read)
	}
}

func closeWithReason(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, key, reason string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	requestID := uuid.NewString()
	return as.Send(t, http.MethodPost, "/api/v2/issues/"+key+"/close", map[string]any{
		"request_id": requestID, "expected_revision": apitest.IssueLastSeq(t, rig.Database, key), "reason": reason,
	}), requestID
}

// TestTheNearestTreeArchitectCancelsEndedWorkWithAReason: the proven architect of a grandparent
// that manages a child whose parent has no architect closes the child's ended work with a reason
// on the close route, although the child has a merged pull request and a Verification check with a
// recorded failure and no standing pass. Dispatch records a cancelled close with the request and
// the reason, keeps the check results, and records no pass. A person's ordinary close of the child
// is refused for its checks. A session with no architect role in the chain and the child's own
// architect are refused, and so is the grandparent's architect while the child has an architect of
// its own. A reason of zero-width, soft-hyphen, control or blank filler characters alone is refused
// CLOSE_INPUT, since it shows nothing to the person who reads the close.
func TestTheNearestTreeArchitectCancelsEndedWorkWithAReason(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
	grandparent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	parent := rig.Issue(t, nil, grandparent, "testing")
	child := rig.Issue(t, nil, parent, "testing")
	const childArchitect = "ses-architect-of-the-ended-child"
	rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect))
	proof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: child}
	const check = "ended-check"
	proof.ApproveVerification(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	proof.ProtectedMerge(t, 71)
	recorded := rig.AsPerson(t, http.MethodPost, apitest.ResultPath(child), apitest.ResultFor(child, apitest.ResultBody(check, "fail", apitest.HeadCommit, nil)))
	apitest.RequireTaken(t, "a person records a failure of the check", recorded, http.StatusCreated)
	failure := apitest.DecodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID
	if failure == "" {
		t.Fatalf("the recorded failure answered %s, want its id", recorded.Body)
	}
	proof.PassStands(t, check, model.PassStandsNo)

	ordinary := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "done"})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, ordinary); ordinary.Code != http.StatusConflict || refusal.Code != "ISSUE_CHECKS_NOT_PASSING" {
		t.Fatalf("a person's ordinary close answered %d %s, want 409 ISSUE_CHECKS_NOT_PASSING", ordinary.Code, ordinary.Body)
	}
	const reason = "The work ended without delivery: the product dropped the feature."
	keys := []string{grandparent, parent, child}
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
	ancestor := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	for _, refused := range []apitest.LegionCredential{rig.ProvenSession(t, "ses-no-architect-in-the-chain"), rig.ProvenSession(t, childArchitect), ancestor} {
		response, _ := closeWithReason(t, rig, refused, child, reason)
		testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, keys...)

	rig.PublishRoles(t, child)
	for _, unseen := range []string{"\u200b", "\u00ad", "\u0007\u001b", "\u200b \u00ad\t\u2060", "\u3164", "\u2800"} {
		response, _ := closeWithReason(t, rig, ancestor, child, unseen)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusBadRequest || refusal.Code != "CLOSE_INPUT" {
			t.Errorf("the grandparent's architect's close with the reason %q answered %d %s, want 400 CLOSE_INPUT", unseen, response.Code, response.Body)
		}
	}
	testserver.RuleRig{Database: rig.Database}.RequireIssue(t, child, "testing", parent)
	response, requestID := closeWithReason(t, rig, ancestor, child, reason)
	if record := testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest); record.Actor != (core.IssueCloseActorForTest{Kind: "session", ID: apitest.ChildStatusArchitect}) ||
		record.RequestID != requestID || record.Reason != reason {
		t.Fatalf("the grandparent's architect's close answered %+v, want its session, request %s and reason %q", record, requestID, reason)
	}
	testserver.RuleRig{Database: rig.Database}.RequireIssue(t, child, "done", parent)
	if mark := proof.ClosedMark(t); mark == nil || mark.Disposition != "cancelled" || mark.Reason != reason || mark.FoldedInto != "" ||
		mark.RequestID == nil || *mark.RequestID != requestID || mark.Actor.ID != apitest.ChildStatusArchitect {
		t.Fatalf("the close event holds the mark %+v, want cancelled by the grandparent's architect with request %s, reason %q and no folded_into", mark, requestID, reason)
	}
	read := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
	apitest.RequireTaken(t, "read the close", read, http.StatusOK)
	state := apitest.DecodeBody[map[string]any](t, read)
	if _, carried := state["folded_into"]; carried || state["disposition"] != "cancelled" || state["close_request_id"] != requestID ||
		state["close_sequence"] != newestCloseSeq(t, rig, child) {
		t.Fatalf("the close read is %+v, want a cancellation with close_request_id %s at its close event and no folded_into", state, requestID)
	}
	kept := false
	for _, result := range apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, child), check).Results {
		kept = kept || result.ID == failure && result.Verdict == "fail" && result.Retracted == nil
	}
	var rows int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results where id::text = $1`, failure).Scan(&rows); err != nil {
		t.Fatalf("read the record of result %s: %v", failure, err)
	}
	if !kept || rows != 1 {
		t.Fatalf("after the close the failure %s is in the results read: %t, and its record has %d rows, want it unretracted and one row", failure, kept, rows)
	}
	proof.PassStands(t, check, model.PassStandsNo)
}

// TestAReasonedCloseStopsAtTheTreeRootTheIssueReports: the walk to the nearest architect stops at
// the tree root that the daemon reports. An outer root's architect may not cancel a reparented
// Legion root that reports itself as its tree root and has no architect, nor a child of that root,
// while the root has an architect of its own or after that architect left. The outer architect's
// cancellation of a grandchild whose parent has no architect is the control that the walk reaches
// past one level, and the reparented root's architect cancels its own child. With no Legion label on
// the chain, the architect of an ancestor that still reports itself as a tree root may not cancel.
func TestAReasonedCloseStopsAtTheTreeRootTheIssueReports(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	outer := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	const reason = "The work ended without delivery."
	read := testserver.RuleRig{Database: rig.Database}
	root := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	middle := rig.Issue(t, nil, root, "testing")
	leaf := rig.Issue(t, nil, middle, "testing")
	response, _ := closeWithReason(t, rig, outer, leaf, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, leaf, "done", middle)

	reparented := rig.Issue(t, []string{"legion"}, middle, "testing")
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, reparented, legion.FieldTree, fmt.Sprintf("%q", reparented), time.Now())
	below := rig.Issue(t, nil, reparented, "testing")
	response, _ = closeWithReason(t, rig, outer, reparented, reason)
	testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	const ownArchitect = "ses-architect-of-the-reparented-root"
	rig.PublishRoles(t, reparented, testserver.ArchitectOf(ownArchitect))
	response, _ = closeWithReason(t, rig, outer, below, reason)
	testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	rig.PublishRoles(t, reparented)
	response, _ = closeWithReason(t, rig, outer, below, reason)
	testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	read.RequireIssue(t, reparented, "testing", middle)
	read.RequireIssue(t, below, "testing", reparented)

	rig.PublishRoles(t, reparented, testserver.ArchitectOf(ownArchitect))
	response, _ = closeWithReason(t, rig, rig.ProvenSession(t, ownArchitect), below, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, below, "done", reparented)

	const formerArchitect = "ses-architect-of-a-root-that-lost-its-label"
	unlabelled := issuestatetest.NewFoldParentAtTesting(t, rig, formerArchitect)
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, unlabelled, legion.FieldTree, fmt.Sprintf("%q", unlabelled), time.Now())
	between := rig.Issue(t, nil, unlabelled, "testing")
	orphan := rig.Issue(t, nil, between, "testing")
	apitest.LegionExec(t, rig.Database, `update issues set labels = '{}' where key = $1`, unlabelled)
	response, _ = closeWithReason(t, rig, rig.ProvenSession(t, formerArchitect), orphan, reason)
	testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	read.RequireIssue(t, orphan, "testing", between)
}

// TestAReasonedCloseStopsBeforeAnIssueOfAnotherTree: a child at work in one tree, which a person
// moves under an issue of another tree whose parent holds that tree's architect, still reports its
// first tree, so the other tree's architect may not cancel it. Once the daemon reports the child in
// the other tree, the same request closes it. An issue between a child and its tree's root that the
// daemon reports in no tree does not stop the walk, so the root's architect cancels the child.
func TestAReasonedCloseStopsBeforeAnIssueOfAnotherTree(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	const reason = "The work moved and ended without delivery."
	first := issuestatetest.NewFoldParentAtTesting(t, rig, "ses-architect-of-the-first-tree")
	child := rig.Issue(t, nil, first, "in_progress")
	const otherArchitect = "ses-architect-of-the-other-tree"
	other := issuestatetest.NewFoldParentAtTesting(t, rig, otherArchitect)
	under := rig.Issue(t, nil, other, "testing")
	reported := time.Now().Add(-time.Minute)
	for _, key := range []string{other, under} {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, key, legion.FieldTree, fmt.Sprintf("%q", other), reported)
	}
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, child, legion.FieldTree, fmt.Sprintf("%q", first), reported)
	apitest.RequireTaken(t, "a person moves the child under the other tree", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"parent": under}), http.StatusOK)
	read := testserver.RuleRig{Database: rig.Database}
	read.RequireIssue(t, child, "in_progress", under)

	architect := rig.ProvenSession(t, otherArchitect)
	response, _ := closeWithReason(t, rig, architect, child, reason)
	testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	read.RequireIssue(t, child, "in_progress", under)

	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, child, legion.FieldTree, fmt.Sprintf("%q", other), time.Now())
	response, _ = closeWithReason(t, rig, architect, child, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, child, "done", under)

	const rootArchitect = "ses-architect-of-a-tree-with-an-unobserved-parent"
	root := issuestatetest.NewFoldParentAtTesting(t, rig, rootArchitect)
	unobserved := rig.Issue(t, nil, root, "testing")
	leaf := rig.Issue(t, nil, unobserved, "in_progress")
	for _, key := range []string{root, leaf} {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, key, legion.FieldTree, fmt.Sprintf("%q", root), time.Now())
	}
	response, _ = closeWithReason(t, rig, rig.ProvenSession(t, rootArchitect), leaf, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, leaf, "done", unobserved)
}

// TestAReasonedCloseStaysInsideTheTreeTheIssueRunsIn: an issue's tree is the one the daemon reports
// for the issue or, where it reports none, for its nearest ancestor that reports one. A person moves
// the running issue P of tree X under tree Y. Y's architect may not cancel P, P's child that reports
// tree X, nor P's child that reports no tree yet. A running issue that still reports tree X, moved
// directly under Y's root, and an issue that reports itself as a tree root directly under Y's root,
// are not cancelled by Y's architect as their direct parent's architect either. Y's architect still
// cancels its own direct child that reports tree Y, and an issue that reports no tree under an issue
// of tree Y.
func TestAReasonedCloseStaysInsideTheTreeTheIssueRunsIn(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	const reason = "The work was superseded."
	past := time.Now().Add(-time.Minute)
	report := func(key, tree string) {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, key, legion.FieldTree, fmt.Sprintf("%q", tree), past)
	}
	move := func(key, parent string) {
		apitest.RequireTaken(t, "a person moves "+key+" under "+parent, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"parent": parent}), http.StatusOK)
	}
	read := testserver.RuleRig{Database: rig.Database}
	y := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	refused := func(key, what string) {
		t.Helper()
		response, _ := closeWithReason(t, rig, y, key, reason)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusForbidden || refusal.Code != "CLOSE_CALLER_FORBIDDEN" {
			t.Errorf("tree Y's architect's close of %s, %s, answered %d %s, want 403 CLOSE_CALLER_FORBIDDEN", key, what, response.Code, response.Body)
		}
	}
	treeX := issuestatetest.NewFoldParentAtTesting(t, rig, "ses-architect-of-tree-x")
	treeY := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	report(treeX, treeX)
	report(treeY, treeY)
	middle := rig.Issue(t, nil, treeY, "testing")
	report(middle, treeY)

	p := rig.Issue(t, nil, treeX, "in_progress")
	report(p, treeX)
	planned := rig.Issue(t, nil, p, "todo")
	working := rig.Issue(t, nil, p, "in_progress")
	report(working, treeX)
	move(p, middle)
	refused(p, "the moved issue that reports tree X")
	refused(working, "the moved issue's child that reports tree X")
	refused(planned, "the moved issue's child that reports no tree")
	read.RequireIssue(t, p, "in_progress", middle)
	read.RequireIssue(t, working, "in_progress", p)
	read.RequireIssue(t, planned, "todo", p)

	moved := rig.Issue(t, nil, treeX, "in_progress")
	report(moved, treeX)
	move(moved, treeY)
	independent := rig.Issue(t, []string{"legion"}, treeY, "in_progress")
	report(independent, independent)
	refused(moved, "its direct child that reports tree X")
	refused(independent, "its direct child that reports itself as a tree root")
	read.RequireIssue(t, moved, "in_progress", treeY)
	read.RequireIssue(t, independent, "in_progress", treeY)

	inside := rig.Issue(t, nil, treeY, "in_progress")
	report(inside, treeY)
	response, _ := closeWithReason(t, rig, y, inside, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, inside, "done", treeY)
	unreported := rig.Issue(t, nil, middle, "testing")
	response, _ = closeWithReason(t, rig, y, unreported, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, unreported, "done", middle)
}

// TestAReasonedCloseReadsTheTreeOfAnArchitectsIssueThatReportsNone: an issue that reports no tree
// takes the tree of its nearest ancestor that reports one. A person moves P, which reports tree X
// with its child C, under A, an issue of tree Y with an architect of its own and no report. A's
// architect may not cancel C, nor D, an issue of tree X moved directly under A, while A reports no
// tree, and still may not cancel C once A reports tree Y. A's architect cancels its own child that
// reports no tree.
func TestAReasonedCloseReadsTheTreeOfAnArchitectsIssueThatReportsNone(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	const reason = "The work was superseded."
	past := time.Now().Add(-time.Minute)
	report := func(key, tree string) {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, key, legion.FieldTree, fmt.Sprintf("%q", tree), past)
	}
	move := func(key, parent string) {
		apitest.RequireTaken(t, "a person moves "+key+" under "+parent, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"parent": parent}), http.StatusOK)
	}
	read := testserver.RuleRig{Database: rig.Database}
	const aArchitect = "ses-architect-of-an-issue-with-no-report"
	a := rig.ProvenSession(t, aArchitect)
	refused := func(key, what string) {
		t.Helper()
		response, _ := closeWithReason(t, rig, a, key, reason)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusForbidden || refusal.Code != "CLOSE_CALLER_FORBIDDEN" {
			t.Errorf("A's architect's close of %s, %s, answered %d %s, want 403 CLOSE_CALLER_FORBIDDEN", key, what, response.Code, response.Body)
		}
	}
	treeX := issuestatetest.NewFoldParentAtTesting(t, rig, "ses-architect-of-tree-x")
	treeY := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	report(treeX, treeX)
	report(treeY, treeY)
	issueA := rig.Issue(t, nil, treeY, "testing")
	rig.PublishRoles(t, issueA, testserver.ArchitectOf(aArchitect))
	p := rig.Issue(t, nil, treeX, "in_progress")
	c := rig.Issue(t, nil, p, "in_progress")
	d := rig.Issue(t, nil, treeX, "in_progress")
	for _, key := range []string{p, c, d} {
		report(key, treeX)
	}
	move(p, issueA)
	move(d, issueA)

	refused(c, "a grandchild of tree X, while A reports no tree")
	refused(d, "a direct child of tree X, while A reports no tree")
	read.RequireIssue(t, c, "in_progress", p)
	read.RequireIssue(t, d, "in_progress", issueA)
	own := rig.Issue(t, nil, issueA, "testing")
	response, _ := closeWithReason(t, rig, a, own, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, own, "done", issueA)

	report(issueA, treeY)
	refused(c, "a grandchild of tree X, once A reports tree Y")
	read.RequireIssue(t, c, "in_progress", p)
}

// TestAReasonedCloseCountsAnAncestorOfUnknownTreeAsAnotherTree: while the closed issue's tree is
// known, an ancestor whose tree is unknown, as neither it nor any issue above it reports one, counts
// as another tree. C and its parent P, and D, report tree X, and a person moves P and D under A. A's
// architect may not cancel C, two levels below A, nor D, directly below it, where A is a Legion root
// that has not reported, a Legion root whose report is null, or an issue below a Legion root Y where
// neither A nor Y has reported; nor may Y's architect cancel C or D moved under another issue of Y
// that has no architect. An ancestor whose key is the closed issue's tree counts as reporting that
// tree: where a leaf reports its root's tree R and neither R nor the issue between them has
// reported, R's architect cancels the leaf and a direct child that reports R. Such an ancestor is
// also that tree's root, so the walk stops at it. Where C under R under A, C and A report R, and R
// has not reported, A's architect may not cancel C, nor R itself; when R has an architect too, A's
// architect still may not cancel C and R's architect cancels it. A's architect may not cancel its
// direct child that has not reported and that A reports as its tree. Where nobody on the chain has
// reported, the issue's tree is unknown and stops nothing: the root's architect cancels a
// grandchild and a direct child.
func TestAReasonedCloseCountsAnAncestorOfUnknownTreeAsAnotherTree(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	const reason = "The work was superseded."
	past := time.Now().Add(-time.Minute)
	observe := func(key, value string) {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, key, legion.FieldTree, value, past)
	}
	report := func(key, tree string) { observe(key, fmt.Sprintf("%q", tree)) }
	read := testserver.RuleRig{Database: rig.Database}
	treeX := issuestatetest.NewFoldParentAtTesting(t, rig, "ses-architect-of-tree-x")
	report(treeX, treeX)
	moveUnder := func(a string) (p, c, d string) {
		t.Helper()
		p = rig.Issue(t, nil, treeX, "in_progress")
		c = rig.Issue(t, nil, p, "in_progress")
		d = rig.Issue(t, nil, treeX, "in_progress")
		for _, key := range []string{p, c, d} {
			report(key, treeX)
		}
		for _, key := range []string{p, d} {
			apitest.RequireTaken(t, "a person moves "+key+" under "+a, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key,
				map[string]any{"parent": a}), http.StatusOK)
		}
		return p, c, d
	}
	refused := func(architect, key, what string) {
		t.Helper()
		response, _ := closeWithReason(t, rig, rig.ProvenSession(t, architect), key, reason)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusForbidden || refusal.Code != "CLOSE_CALLER_FORBIDDEN" {
			t.Errorf("%s's close of %s, %s, answered %d %s, want 403 CLOSE_CALLER_FORBIDDEN", architect, key, what, response.Code, response.Body)
		}
	}
	closes := func(architect, key, parent, what string) {
		t.Helper()
		response, _ := closeWithReason(t, rig, rig.ProvenSession(t, architect), key, reason)
		if response.Code != http.StatusOK {
			t.Errorf("%s's close of %s, %s, answered %d %s, want 200 closed", architect, key, what, response.Code, response.Body)
			return
		}
		testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		read.RequireIssue(t, key, "done", parent)
	}

	const unreported = "ses-architect-of-a-root-that-has-not-reported"
	a := issuestatetest.NewFoldParentAtTesting(t, rig, unreported)
	p, c, d := moveUnder(a)
	refused(unreported, c, "two levels below a Legion root that has not reported")
	refused(unreported, d, "directly below a Legion root that has not reported")
	read.RequireIssue(t, c, "in_progress", p)
	read.RequireIssue(t, d, "in_progress", a)

	const nullReport = "ses-architect-of-a-root-whose-report-is-null"
	a = issuestatetest.NewFoldParentAtTesting(t, rig, nullReport)
	observe(a, "null")
	p, c, d = moveUnder(a)
	refused(nullReport, c, "two levels below a Legion root whose report is null")
	refused(nullReport, d, "directly below a Legion root whose report is null")
	read.RequireIssue(t, c, "in_progress", p)
	read.RequireIssue(t, d, "in_progress", a)

	const silentY, silentA = "ses-architect-of-a-silent-tree-y", "ses-architect-of-an-issue-in-a-silent-tree"
	y := issuestatetest.NewFoldParentAtTesting(t, rig, silentY)
	a = rig.Issue(t, nil, y, "testing")
	rig.PublishRoles(t, a, testserver.ArchitectOf(silentA))
	p, c, d = moveUnder(a)
	refused(silentA, c, "two levels below an issue of a tree in which nothing has reported")
	refused(silentA, d, "directly below an issue of a tree in which nothing has reported")
	read.RequireIssue(t, c, "in_progress", p)
	read.RequireIssue(t, d, "in_progress", a)
	a = rig.Issue(t, nil, y, "testing")
	p, c, d = moveUnder(a)
	refused(silentY, c, "three levels below a Legion root in which nothing has reported, past an issue with no architect")
	refused(silentY, d, "two levels below a Legion root in which nothing has reported, past an issue with no architect")
	read.RequireIssue(t, c, "in_progress", p)
	read.RequireIssue(t, d, "in_progress", a)

	const rootR = "ses-architect-of-a-root-r-that-has-not-reported"
	r := issuestatetest.NewFoldParentAtTesting(t, rig, rootR)
	between := rig.Issue(t, nil, r, "testing")
	leaf := rig.Issue(t, nil, between, "in_progress")
	direct := rig.Issue(t, nil, r, "in_progress")
	report(leaf, r)
	report(direct, r)
	closes(rootR, leaf, between, "a leaf that reports R below an issue and R that have not reported")
	closes(rootR, direct, r, "a direct child that reports R, which has not reported")

	const aboveR = "ses-architect-above-a-root-r-that-has-not-reported"
	a = issuestatetest.NewFoldParentAtTesting(t, rig, aboveR)
	r = rig.Issue(t, nil, a, "testing")
	c = rig.Issue(t, nil, r, "in_progress")
	report(c, r)
	report(a, r)
	refused(aboveR, c, "below R, which has not reported and has no architect, where it and A report R")
	refused(aboveR, r, "R itself, which has not reported, where A reports R")
	read.RequireIssue(t, c, "in_progress", r)
	read.RequireIssue(t, r, "testing", a)

	const aboveArchitectR, architectR = "ses-architect-above-a-root-r-with-an-architect", "ses-architect-of-a-root-r-below-another-architect"
	a = issuestatetest.NewFoldParentAtTesting(t, rig, aboveArchitectR)
	r = rig.Issue(t, nil, a, "testing")
	rig.PublishRoles(t, r, testserver.ArchitectOf(architectR))
	c = rig.Issue(t, nil, r, "in_progress")
	report(c, r)
	report(a, r)
	refused(aboveArchitectR, c, "below R, which has not reported and has an architect, where it and A report R")
	read.RequireIssue(t, c, "in_progress", r)
	closes(architectR, c, r, "a child that reports R, where R has not reported and A above it reports R")

	const parentOfOwnRoot = "ses-architect-of-a-root-that-reports-its-child-as-its-tree"
	a = issuestatetest.NewFoldParentAtTesting(t, rig, parentOfOwnRoot)
	direct = rig.Issue(t, nil, a, "in_progress")
	report(a, direct)
	refused(parentOfOwnRoot, direct, "a direct child, which has not reported, that A reports as its tree")
	read.RequireIssue(t, direct, "in_progress", a)

	const noReport = "ses-architect-of-a-tree-with-no-report"
	r = issuestatetest.NewFoldParentAtTesting(t, rig, noReport)
	between = rig.Issue(t, nil, r, "testing")
	leaf = rig.Issue(t, nil, between, "in_progress")
	direct = rig.Issue(t, nil, r, "in_progress")
	closes(noReport, leaf, between, "a grandchild where nobody on the chain has reported")
	closes(noReport, direct, r, "a direct child where nobody on the chain has reported")
}

// TestAReasonedCloseByTheTreeArchitectWaitsForEachDirectChild: the nearest tree architect's
// reasoned close of an issue with a direct child that is not done is refused 409 CLOSE_CHILD_OPEN,
// naming the child. Once that architect cancels the child, the same close is taken.
func TestAReasonedCloseByTheTreeArchitectWaitsForEachDirectChild(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	const reason = "The parent work was dropped."
	root := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	middle := rig.Issue(t, nil, root, "testing")
	issue := rig.Issue(t, nil, middle, "testing")
	open := rig.Issue(t, nil, issue, "testing")
	response, _ := closeWithReason(t, rig, architect, issue, reason)
	testserver.WantCloseRefused(t, response, apicode.CloseChildOpen, open)
	read := testserver.RuleRig{Database: rig.Database}
	read.RequireIssue(t, issue, "testing", middle)
	read.RequireIssue(t, open, "testing", issue)

	response, _ = closeWithReason(t, rig, architect, open, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	response, _ = closeWithReason(t, rig, architect, issue, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, issue, "done", middle)
}

// TestAReasonedCloseTakesTheNearestArchitectAbove: the direct parent's proven architect cancels a
// child that has an architect of its own, and the grandparent's architect is refused while the
// parent has an architect.
func TestAReasonedCloseTakesTheNearestArchitectAbove(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	const reason = "The work was superseded."
	grandparent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	parent := rig.Issue(t, nil, grandparent, "testing")
	const parentArchitect = "ses-architect-of-the-parent"
	rig.PublishRoles(t, parent, testserver.ArchitectOf(parentArchitect))
	child := rig.Issue(t, nil, parent, "testing")
	rig.PublishRoles(t, child, testserver.ArchitectOf("ses-architect-of-the-child"))
	sibling := rig.Issue(t, nil, parent, "testing")
	read := testserver.RuleRig{Database: rig.Database}

	response, _ := closeWithReason(t, rig, rig.ProvenSession(t, apitest.ChildStatusArchitect), sibling, reason)
	testserver.WantCloseError(t, response, apicode.CloseCallerForbidden)
	read.RequireIssue(t, sibling, "testing", parent)
	response, _ = closeWithReason(t, rig, rig.ProvenSession(t, parentArchitect), child, reason)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	read.RequireIssue(t, child, "done", parent)
}
