//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const removedInBatchSpec = "Intro.\n\n- old one\n- old two\n\nAfter.\n"

func TestAnOperationWhoseBlockAnEarlierOperationRemovedIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "BATCH", "Removed in the batch", removedInBatchSpec)
	list := testserver.ParagraphIDOf(t, handler, issue.PrimaryArtifactID, "- old one\n- old two")
	before, versions := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
	status, code, refusal := testserver.PostEdits(t, handler, issue.PrimaryArtifactID, []map[string]any{
		{"op": "replace", "find": "Intro.", "with": "Opening."},
		{"op": "delete", "block": list},
		{"op": "insert", "after": "block:" + list, "markdown": "- new"},
	})
	if status != http.StatusNotFound || code != "TARGET_NOT_FOUND" {
		t.Fatalf("insert after a block the batch deleted: status=%d code=%q error=%q, want 404 TARGET_NOT_FOUND", status, code, refusal)
	}
	if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("document after the refused batch = %q, want %q unchanged", after, before)
	}
	if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != versions {
		t.Fatalf("versions after the refused batch = %d, want %d", after, versions)
	}
}

func TestAListInsertedAfterAListTheSameEditDeletesIsKept(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BATCH", "Kept in the batch", removedInBatchSpec)
	list := testserver.ParagraphIDOf(t, handler, issue.PrimaryArtifactID, "- old one\n- old two")
	if edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{
			{"op": "insert", "after": "block:" + list, "markdown": "- new one\n- new two"},
			{"op": "delete", "block": list},
		},
		"actor":        apitest.SessionActor(),
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}); edited.Code != http.StatusOK {
		t.Fatalf("insert after a list, then delete it: status=%d body=%s, want 200", edited.Code, edited.Body.String())
	}
	if after, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "Intro.\n\n- new one\n- new two\n\nAfter.\n"; after != want {
		t.Fatalf("document after the batch = %q, want %q", after, want)
	}
}

func TestADeleteNamingBothABlockAndAFindIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BATCH", "Both fields", removedInBatchSpec)
	status, code, refusal := testserver.PostEdits(t, handler, issue.PrimaryArtifactID, []map[string]any{
		{"op": "delete", "block": "gone", "find": "Intro."},
	})
	if status != http.StatusBadRequest || code != "INVALID_OP" {
		t.Fatalf("a delete naming both fields: status=%d code=%q error=%q, want 400 INVALID_OP", status, code, refusal)
	}
}
