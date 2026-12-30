//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func requireCarriedTo(t *testing.T, handler http.Handler, artifactID string, from, number int, what string) {
	t.Helper()
	read := apitest.ReadApproval(t, handler, artifactID)
	if read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != number ||
		read.Approval.Version == nil || *read.Approval.Version != number || read.Approval.By == nil || read.Approval.By.ID != "alice" ||
		read.Approval.CarriesVersion == nil || *read.Approval.CarriesVersion != from {
		t.Fatalf("%s: the spec's approval = %s, want approved by alice at version %d, carrying version %d",
			what, apitest.DescribeApproval(read), number, from)
	}
}

func TestWhileTwoBuildsServeAnAnswerKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler, database, documentService := testserver.SettlingCarryDocuments(t, time.Hour)
	apitest.RegisterTwoBuilds(t, database)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An answer while two builds serve", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		testserver.AwaitSettled(t, database, spec)
	}
	settle("the spec")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	settle("the spec's block written in step")
	approved := apitest.LatestVersion(t, database, spec).Number
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")

	apitest.AnswerDecisionBlock(t, handler, apitest.RequireBlockAsk(t, handler, issue.Key, spec, "reopen-decision"), "alice", []string{"Yes"}, "Now it is.", nil)
	settle("the answered spec")
	answered := apitest.LatestVersion(t, database, spec).Number
	if _, written := testserver.DocumentTexts(t, handler, spec); answered != approved+1 || !strings.Contains(written, `state="answered" answered_by="alice"`) {
		t.Fatalf("the answered spec is at version %d reading:\n%s\nwant version %d holding the answer the roll window wrote", answered, written, approved+1)
	}
	requireCarriedTo(t, handler, spec, approved, answered, "after the answer")
}

func TestWhileTwoBuildsServeAReopenThatRestoresAnAskKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler, database, documentService := testserver.SettlingCarryDocuments(t, time.Hour)
	apitest.RegisterTwoBuilds(t, database)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen while two builds serve", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		testserver.AwaitSettled(t, database, spec)
	}
	settle("the spec")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	settle("the spec's block written in step")

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	closed := apitest.LatestVersion(t, database, spec).Number
	if _, written := testserver.DocumentTexts(t, handler, spec); !strings.Contains(written, `#reopen-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the closed issue's spec at version %d reads:\n%s\nwant the withdrawn decision resolved", closed, written)
	}
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if review := apitest.ReviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != closed {
		t.Fatalf("alice's approval reviews version %d, want %d, the closed issue's version", review.Version, closed)
	}
	settle("the reopened issue's spec")
	reopened := apitest.LatestVersion(t, database, spec).Number
	if _, written := testserver.DocumentTexts(t, handler, spec); reopened != closed+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false" state="open"`) {
		t.Fatalf("the reopened issue's spec is at version %d reading:\n%s\nwant version %d showing the restored decision open", reopened, written, closed+1)
	}
	requireCarriedTo(t, handler, spec, closed, reopened, "after the reopen")
}
