//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var closeReasonIssueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[0-9]+\b`)

// TestAParentWithOneUnfinishedChildClosesOnlyAfterItsReasonedCancellation gives a parent one
// complete child and one unfinished child. The parent's close is refused for the unfinished child
// alone. The unfinished child has no delivery and no pass, so its close without a reason changes
// nothing, by the close route, by a plain done or by a fold with a blank reason. The parent's
// architect then cancels it with a reason, and Dispatch records that cancellation with no pass or
// delivery. After that the parent's verified close commits.
func TestAParentWithOneUnfinishedChildClosesOnlyAfterItsReasonedCancellation(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
	apitest.SeedExec(t, rig.Database, "the default branch of "+apitest.CloseRepo,
		storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`), apitest.CloseRepo)
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	complete := rig.Issue(t, nil, parent, "in_progress")
	rig.MoveAsPerson(t, complete, "done")
	unfinished := rig.Issue(t, nil, parent, "testing")
	carrier := rig.Issue(t, nil, "", "in_progress")
	parentProof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: parent}
	parentProof.ProtectedMerge(t, 73)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	// A verified close is the project daemon's or a person's; a reasoned cancellation is the
	// current parent's proven architect's.
	closeBody := func(key string, body map[string]any) (string, map[string]any) {
		t.Helper()
		body["request_id"], body["expected_revision"] = uuid.NewString(), apitest.IssueLastSeq(t, rig.Database, key)
		return "/api/v2/issues/" + key + "/close", body
	}
	verifiedClose := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		path, body := closeBody(key, map[string]any{})
		return rig.AsPerson(t, http.MethodPost, path, body)
	}
	reasonedClose := func(key, reason string) *httptest.ResponseRecorder {
		t.Helper()
		path, body := closeBody(key, map[string]any{"reason": reason})
		return architect.Send(t, http.MethodPost, path, body)
	}
	requireStatus := func(when, key, want string) {
		t.Helper()
		if got := rig.IssueStatus(t, key); got != want {
			t.Fatalf("%s: %s stands %s, want %s", when, key, got, want)
		}
	}

	refused := testserver.WantCloseRefused(t, verifiedClose(parent), apicode.CloseChildOpen, unfinished)
	if named := closeReasonIssueKey.FindAllString(refused.Reason, -1); slices.Contains(named, complete) || !slices.Contains(named, unfinished) {
		t.Fatalf("the parent's refused close names %v in %q, want %s and not the complete child %s", named, refused.Reason, unfinished, complete)
	}
	requireStatus("after the parent's refused close", parent, "testing")

	testserver.WantCloseRefused(t, verifiedClose(unfinished), apicode.CloseDeliveryMissing, unfinished)
	issuestatetest.RequireChildStatusRefusal(t, architect.Send(t, http.MethodPatch, "/api/v2/issues/"+unfinished, map[string]any{"status": "done"}),
		"STATUS_WRITE_NOT_PERMITTED", "")
	blank := architect.Send(t, http.MethodPatch, "/api/v2/issues/"+unfinished, map[string]any{"status": "done", "folded_into": carrier,
		"fold_reason": "   ", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, unfinished)})
	if blank.Code != http.StatusBadRequest {
		t.Fatalf("a fold of %s with a blank reason answered %d %s, want 400", unfinished, blank.Code, blank.Body.String())
	}
	requireStatus("after its closes without a reason", unfinished, "testing")

	const reason = "The parent no longer wants this work; nothing of it was delivered."
	testserver.WantClosed(t, reasonedClose(unfinished, reason), core.CloseOutcomeClosedForTest)
	requireStatus("after its reasoned cancellation", unfinished, "done")
	payload := apitest.NewestEventPayload[map[string]any](t, rig.Database, "issue.closed", unfinished)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != string(model.IssueCloseCancelled) || mark["reason"] != reason {
		t.Fatalf("the reasoned close of %s recorded close %v, want disposition cancelled with %q", unfinished, payload["close"], reason)
	}

	testserver.WantClosed(t, verifiedClose(parent), core.CloseOutcomeClosedForTest)
	requireStatus("after the parent's verified close", parent, "done")
	if mark := parentProof.ClosedMark(t); mark == nil || mark.Disposition == model.IssueCloseCancelled {
		t.Fatalf("the parent's close recorded %+v, want a verified close, not a cancellation", mark)
	}
}
