//go:build testhooks

package documents_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every path that carries an approval records the carry: each writes, through writeCarriedReview,
// a review whose carries_version is the version the person approved, on the reviews reads and in
// its artifact.approved payload. The inventory is the callers of carryNewestApproval, which hands
// writeCarriedReview the reason and the version it names: a version write (carryApproval), whose
// text is the approved text, or that of a version an approval was carried to, or whose every
// difference is one of the carry cases; an upload (CarryUploadedApproval); and the follow of a
// closed issue's versions at its reopen (FollowClosedIssueVersions, followVersion).
func TestACarriedApprovalIsRecordedAsACarryOnEachCarryPath(t *testing.T) {
	t.Parallel()
	for _, path := range approvalCarryPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			carried := path.carry(t)
			apitest.RequireReviewCarriedWith(t, carried.handler, carried.artifactID, carried.version, carried.from, carried.reason, nil)
			requireRecordedCarry(t, carried.handler, carried.issueKey, carried.artifactID, carried.version, "artifact.approved", "person", strconv.Itoa(carried.carries))
		})
	}
}

type approvalCarryPath struct {
	name  string
	carry func(t *testing.T) carriedPath
}

func approvalCarryPaths() []approvalCarryPath {
	return []approvalCarryPath{
		{name: "an edit whose text is the approved text (carryApproval, restoreReason)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "Carried by an edit", "", nil)
			testserver.AgentEdit(t, handler, document.artifactID, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, database: database, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: apitest.RestoreSentence(1), carries: 1}
		}},
		{name: "an edit whose text is that of a version an approval was carried to (carryApproval, restoreCarriedReason)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "Carried twice by edits", "", nil)
			testserver.AgentEdit(t, handler, document.artifactID, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
			apitest.RequireReviewCarriedWith(t, handler, document.artifactID, 3, 1, apitest.RestoreSentence(1), nil)
			testserver.AgentEdit(t, handler, document.artifactID, 4, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
			testserver.AgentEdit(t, handler, document.artifactID, 5, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, database: database, issueKey: document.issueKey, artifactID: document.artifactID, version: 5, from: 3, reason: restoreCarriedSentence(1, 3), carries: 1}
		}},
		{name: "an answer while two builds serve, whose version differs in the server-owned ask attributes alone (carryApproval, the carry cases)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			apitest.RegisterTwoBuilds(t, database)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Carried by the attributes' case", "Context\n\n"+apitest.WaveAsk)
			asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, waveBlock)
			testserver.AwaitVersionText(t, handler, issue.PrimaryArtifactID, "the block written in step with its open ask",
				apitest.Contains(`:::ask{#wave urgency="med" multiple="false" state="open"}`))
			testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
			approved := apitest.LatestVersion(t, database, issue.PrimaryArtifactID).Number
			apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", approved)
			apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
			apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, approved+1)
			return carriedPath{handler: handler, database: database, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, version: approved + 1, from: approved, reason: apitest.AttributeRemovalSentence(approved), carries: approved}
		}},
		{name: "an upload that restores the text (CarryUploadedApproval)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "Carried by an upload", "", nil)
			uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
				"actor": apitest.SessionActor(), "name": "spec.md", "content": testserver.VersionMarkdown(t, handler, document.artifactID, 1),
				"precondition": apitest.UploadBase(t, handler, document.artifactID),
			})
			if uploaded.Code != http.StatusOK && uploaded.Code != http.StatusCreated {
				t.Fatalf("upload the approved text again: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			apitest.WaitForArtifactVersion(t, handler, document.artifactID, 3)
			return carriedPath{handler: handler, database: database, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: apitest.RestoreSentence(1), carries: 1}
		}},
		{name: "the follow of a closed issue's versions (followVersion)", carry: func(t *testing.T) carriedPath {
			handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Carried by a reopen's follow", "Context\n")
			f := apitest.ClosedEditFixture{Handler: handler, Database: database, Documents: documentService, Spec: issue.PrimaryArtifactID, Clocks: []*clocktest.Fake{settles}}
			apitest.SettleNow(t, documentService, database, f.Spec, settles)
			approved := apitest.ReviewDocument(t, handler, f.Spec, "alice", "approved", "")
			f.Peer = apitest.ConnectBrowserPeer(t, documentService, f.Spec)
			stored := apitest.StoredUpdateCount(t, database, f.Spec)
			f.Peer.Edit(t, apitest.ReplaceFirstParagraph("Context", "Context, changed while open"))
			f.Peer.Barrier(t)
			apitest.AwaitStoredUpdates(t, database, f.Spec, stored+1)
			testserver.AwaitSettledVersionHolding(t, handler, database, f.Spec, "changed while open", settles)
			apitest.CloseArtifactIssue(t, handler, issue.Key)
			apitest.SettleNow(t, documentService, database, f.Spec, settles)
			closed := apitest.SettleClosedEdit(t, f, apitest.ReplaceFirstParagraph("Context, changed while open", "Context"))
			if read := apitest.ReadApproval(t, handler, f.Spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != closed {
				t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: such a settlement carries nothing", apitest.DescribeApproval(read), closed)
			}
			apitest.ReopenAndSettle(t, f, issue.Key)
			return carriedPath{handler: handler, database: database, issueKey: issue.Key, artifactID: f.Spec, version: closed, from: approved.Version, reason: apitest.RestoreSentence(approved.Version), carries: approved.Version}
		}},
	}
}

type carriedPath struct {
	handler              http.Handler
	database             *store.Store
	issueKey, artifactID string
	version, from        int
	reason               string
	carries              int
}
