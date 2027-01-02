//go:build testhooks

package closes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type postedComment struct {
	Author string
	Body   string
}

func commentsOn(t *testing.T, rig *testserver.LegionStatusRig, key string) []postedComment {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `select author->>'id', body from comments where issue_key = $1 order by created_at`, key)
	if err != nil {
		t.Fatalf("read the comments of %s: %v", key, err)
	}
	posted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[postedComment])
	if err != nil {
		t.Fatalf("read the comments of %s: %v", key, err)
	}
	return posted
}

func verifiedCloseBody(t *testing.T, rig *testserver.LegionStatusRig, key string, more map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, key)}
	maps.Copy(body, more)
	return body
}

func sendClose(t *testing.T, as apitest.LegionCredential, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return as.Send(t, http.MethodPost, "/api/v2/issues/"+key+"/close", body)
}

func deliveredWorkRig(t *testing.T) *testserver.LegionStatusRig {
	t.Helper()
	rig := testserver.ChildStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
	return rig
}

func deliver(t *testing.T, rig *testserver.LegionStatusRig, key string, number int) testserver.CloseRig {
	t.Helper()
	proof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: key}
	proof.ProtectedMerge(t, number)
	return proof
}

// An architect closes its own issue with its own login, and an architect above it in the tree does
// too. Dispatch judges the close on the same verified basis as the daemon's, and posts the
// architect's words with it once.
func TestAnArchitectClosesAnIssueOfItsTreeOnTheVerifiedBasis(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	const childArchitect = "ses-architect-of-the-delivered-child"
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	middle := rig.Issue(t, nil, root, "in_progress")
	architectOfTheRoot, architectOfTheChild := rig.ProvenSession(t, apitest.ChildStatusArchitect), rig.ProvenSession(t, childArchitect)
	deliver(t, rig, root, 80)

	refused := sendClose(t, architectOfTheRoot, root, verifiedCloseBody(t, rig, root, map[string]any{"comment": "The root is delivered."}))
	testserver.WantCloseRefused(t, refused, apicode.CloseChildOpen)
	if posted := commentsOn(t, rig, root); len(posted) != 0 {
		t.Fatalf("the refused close posted %+v, want no comment", posted)
	}

	for at, tc := range []struct {
		name, status, comment string
		holders               []issues.IssueRoleHolderForTest
		by                    apitest.LegionCredential
		session               string
		key                   string
	}{
		{name: "its own architect", status: "testing", comment: "Every check passed; the work is on main.",
			holders: []issues.IssueRoleHolderForTest{testserver.ArchitectOf(childArchitect)}, by: architectOfTheChild, session: childArchitect},
		{name: "its own architect, which says nothing", status: "in_progress",
			holders: []issues.IssueRoleHolderForTest{testserver.ArchitectOf(childArchitect)}, by: architectOfTheChild, session: childArchitect},
		{name: "its own architect, of an issue that waits in backlog", status: "backlog", comment: "The merge already delivered it.",
			holders: []issues.IssueRoleHolderForTest{testserver.ArchitectOf(childArchitect)}, by: architectOfTheChild, session: childArchitect},
		{name: "the root's architect, two levels above", status: "testing", comment: "The child's architect left.", by: architectOfTheRoot, session: apitest.ChildStatusArchitect},
		{name: "the root's architect, above an issue with an architect of its own", status: "testing", comment: "The child is delivered.",
			holders: []issues.IssueRoleHolderForTest{testserver.ArchitectOf(childArchitect)}, by: architectOfTheRoot, session: apitest.ChildStatusArchitect},
	} {
		child := rig.Issue(t, nil, middle, tc.status)
		rig.PublishRoles(t, child, tc.holders...)
		proof := deliver(t, rig, child, 81+at)
		words := map[string]any{}
		var want []postedComment
		if tc.comment != "" {
			words["comment"], want = tc.comment, []postedComment{{Author: tc.session, Body: tc.comment}}
		}
		body := verifiedCloseBody(t, rig, child, words)
		first := sendClose(t, tc.by, child, body)
		record := testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
		if record.Actor != (core.IssueCloseActorForTest{Kind: "session", ID: tc.session}) || record.RequestID != body["request_id"] || record.Reason != "" {
			t.Fatalf("%s: the close answered %+v, want session %s, request %s and no reason", tc.name, record, tc.session, body["request_id"])
		}
		if mark := proof.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified || mark.Actor.ID != tc.session {
			t.Fatalf("%s: the close event holds the mark %+v, want verified by %s", tc.name, mark, tc.session)
		}
		if status := rig.IssueStatus(t, child); status != "done" {
			t.Fatalf("%s: the close left %s %s, want done", tc.name, child, status)
		}
		after := apitest.IssueLastSeq(t, rig.Database, child)
		if again := sendClose(t, tc.by, child, body); again.Code != http.StatusOK || !sameCloseRecord(again, first) {
			t.Fatalf("%s: the repeated close answered %d %s, want the first answer %s", tc.name, again.Code, again.Body, first.Body)
		}
		done := sendClose(t, tc.by, child, verifiedCloseBody(t, rig, child, map[string]any{"comment": "Sent after the close."}))
		if again := apitest.DecodeBody[core.IssueCloseRecordForTest](t, done); done.Code != http.StatusOK || again.Outcome != "already_closed" {
			t.Fatalf("%s: a second close answered %d %s, want already_closed", tc.name, done.Code, done.Body)
		}
		if posted := commentsOn(t, rig, child); fmt.Sprint(posted) != fmt.Sprint(want) {
			t.Fatalf("%s: the three closes posted %+v, want %+v", tc.name, posted, want)
		}
		if moved := apitest.IssueLastSeq(t, rig.Database, child); moved != after {
			t.Fatalf("%s: the repeats moved %s from event %d to %d", tc.name, child, after, moved)
		}
	}

	deliver(t, rig, middle, 90)
	testserver.WantClosed(t, sendClose(t, architectOfTheRoot, middle, verifiedCloseBody(t, rig, middle, nil)), core.CloseOutcomeClosedForTest)
	testserver.WantClosed(t, sendClose(t, architectOfTheRoot, root, verifiedCloseBody(t, rig, root, map[string]any{"comment": "The root is delivered."})), core.CloseOutcomeClosedForTest)
	if posted := commentsOn(t, rig, root); len(posted) != 1 || posted[0].Author != apitest.ChildStatusArchitect {
		t.Fatalf("the root's close posted %+v, want its architect's one comment", posted)
	}
}

func TestAVerifiedCloseRefusesASessionThatLeadsNoIssueOfTheTree(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	const (
		childArchitect    = "ses-architect-of-the-child"
		replacedArchitect = "ses-replaced-architect"
		implementer       = "ses-implementer-of-the-child"
		siblingArchitect  = "ses-architect-of-the-sibling"
		strangerArchitect = "ses-architect-of-another-tree"
	)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, root, "testing")
	rig.PublishRoles(t, child, testserver.ArchitectOf(replacedArchitect))
	rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect), issues.IssueRoleHolderForTest{Role: "implementer", Session: implementer})
	sibling := rig.Issue(t, nil, root, "in_progress")
	rig.PublishRoles(t, sibling, testserver.ArchitectOf(siblingArchitect))
	other := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, other, testserver.ArchitectOf(strangerArchitect))
	deliver(t, rig, child, 91)

	keys := []string{root, child, sibling, other}
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
	for _, refused := range []struct {
		name string
		as   apitest.LegionCredential
	}{
		{name: "a session with no role", as: rig.ProvenSession(t, "ses-without-a-role")},
		{name: "the child's implementer", as: rig.ProvenSession(t, implementer)},
		{name: "the architect that another one replaced", as: rig.ProvenSession(t, replacedArchitect)},
		{name: "the architect of a sibling", as: rig.ProvenSession(t, siblingArchitect)},
		{name: "the architect of another tree", as: rig.ProvenSession(t, strangerArchitect)},
		{name: "the architect's session with a token of another project", as: rig.BrokerCredential(t, "a token of another project", func(answer *ciphertoken.Introspection) {
			answer.Session, answer.Projects = childArchitect, []string{"OTHER"}
		})},
	} {
		response := sendClose(t, refused.as, child, verifiedCloseBody(t, rig, child, map[string]any{"comment": "Close it."}))
		if got := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusForbidden || got.Code != apicode.CloseCallerForbidden.Name() {
			t.Errorf("a close by %s answered %d %s, want 403 %s", refused.name, response.Code, response.Body, apicode.CloseCallerForbidden.Name())
		}
	}
	ofTheChild := rig.ProvenSession(t, childArchitect)
	testserver.WantCloseError(t, sendClose(t, ofTheChild, root, verifiedCloseBody(t, rig, root, nil)), apicode.CloseCallerForbidden)
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, keys...)
	if posted := commentsOn(t, rig, child); len(posted) != 0 {
		t.Fatalf("the refused closes posted %+v, want no comment", posted)
	}
	testserver.WantClosed(t, sendClose(t, ofTheChild, child, verifiedCloseBody(t, rig, child, nil)), core.CloseOutcomeClosedForTest)
}

// A repeat of a refused close that Dispatch judges again asks anew who the caller is: the architect
// that another one replaced since then closes nothing with it.
func TestAReplacedArchitectsRepeatOfARefusedCloseClosesNothing(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	const replacement = "ses-replacement-architect"
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, root, "testing")
	body := verifiedCloseBody(t, rig, child, map[string]any{"comment": "The child is delivered."})
	testserver.WantCloseRefused(t, sendClose(t, rig.ProvenSession(t, apitest.ChildStatusArchitect), child, body), apicode.CloseDeliveryMissing)

	rig.PublishRoles(t, root, testserver.ArchitectOf(replacement))
	deliver(t, rig, child, 93)
	if revision := apitest.IssueLastSeq(t, rig.Database, child); fmt.Sprint(revision) != fmt.Sprint(body["expected_revision"]) {
		t.Fatalf("the child moved from revision %v to %d, so the repeat would be refused as stale", body["expected_revision"], revision)
	}
	testserver.WantCloseError(t, sendClose(t, rig.ProvenSession(t, apitest.ChildStatusArchitect), child, body), apicode.CloseCallerForbidden)
	if status, posted := rig.IssueStatus(t, child), commentsOn(t, rig, child); status != "testing" || len(posted) != 0 {
		t.Fatalf("the replaced architect's repeat left the child %s with the comments %+v, want testing and none", status, posted)
	}
	testserver.WantClosed(t, sendClose(t, rig.ProvenSession(t, replacement), child, verifiedCloseBody(t, rig, child, nil)), core.CloseOutcomeClosedForTest)
}

func TestACloseRefusesACommentItCannotPost(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	deliver(t, rig, root, 92)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, root)
	for _, tc := range []struct {
		name string
		more map[string]any
		code apicode.Code
	}{
		{name: "no visible character", more: map[string]any{"comment": " \u200b\n"}, code: apicode.CloseInput},
		{name: "a comment beside a reason", more: map[string]any{"comment": "It is delivered.", "reason": "The work ended."}, code: apicode.CloseInput},
		{name: "one character past the bound", more: map[string]any{"comment": strings.Repeat("a", contracts.DispatchEventBodyMax+1)}, code: apicode.CapExceeded},
		{name: "an ask block", more: map[string]any{"comment": ":::ask{#close-it urgency=\"med\" multiple=\"false\"}\nMay this close?\n\n- Yes\n- No\n:::\n"}, code: apicode.DecisionBlockInBody},
	} {
		response := sendClose(t, architect, root, verifiedCloseBody(t, rig, root, tc.more))
		if got := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusBadRequest || got.Code != tc.code.Name() {
			t.Errorf("a close with %s answered %d %s, want 400 %s", tc.name, response.Code, response.Body, tc.code.Name())
		}
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, root)
	longest := strings.Repeat("a", contracts.DispatchEventBodyMax)
	testserver.WantClosed(t, sendClose(t, architect, root, verifiedCloseBody(t, rig, root, map[string]any{"comment": longest})), core.CloseOutcomeClosedForTest)
	if posted := commentsOn(t, rig, root); len(posted) != 1 || posted[0].Body != longest {
		t.Fatalf("the close posted %d comments, want the one at the bound", len(posted))
	}
}

func TestTheTreeArchitectsAreTheNewestProvenOnesNearestFirst(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	const childArchitect = "ses-architect-of-the-child"
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, root, "in_progress")
	rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect))
	waiting := rig.Issue(t, nil, child, "todo")
	bare := rig.Issue(t, nil, "", "in_progress")
	rig.PublishRoles(t, bare, issues.IssueRoleHolderForTest{Role: "implementer", Session: "ses-implementer"})

	requireArchitects := func(what, key string, want ...core.TreeArchitect) {
		t.Helper()
		got, err := core.ReadTreeArchitects(t.Context(), rig.Database.Pool, key)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: the architects of %s and above it are %+v (%v), want %+v", what, key, got, err, want)
		}
	}
	ofRoot := core.TreeArchitect{Issue: root, Session: apitest.ChildStatusArchitect}
	ofChild := core.TreeArchitect{Issue: child, Session: childArchitect}
	requireArchitects("the root", root, ofRoot)
	requireArchitects("a child with its own architect", child, ofChild, ofRoot)
	requireArchitects("a waiting issue below it", waiting, ofChild, ofRoot)
	requireArchitects("an issue that no architect leads", bare)

	apitest.SeedExec(t, rig.Database, "a newer architect of the child that the daemon has not proven",
		`insert into issue_role_session_holders (issue_key, role, session, recorded_at, daemon_proven)
		values ($1, 'architect', 'ses-unproven', now() + interval '1 minute', false)`, child)
	requireArchitects("a child whose newest architect is not proven", waiting, ofRoot)

	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, child, legion.FieldTree, fmt.Sprintf("%q", child), time.Now())
	requireArchitects("a child that reports itself as its tree's root", waiting)
}
