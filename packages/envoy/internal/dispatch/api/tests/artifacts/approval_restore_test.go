//go:build testhooks

package artifacts_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func restoreCarriedSentence(approved, restored int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is version %d's, unchanged, which that approval was carried to.", approved, restored)
}

type approvedDocument struct {
	issueKey, artifactID string
	asks                 map[string]string
}

func approveThenChange(t *testing.T, handler http.Handler, title, extra string, blocks map[string]string) approvedDocument {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, apitest.RestoreSpec+extra)
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, blocks)
	if review := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want an approval of version 1", review)
	}
	testserver.AgentEdit(t, handler, issue.PrimaryArtifactID, 2, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
	return approvedDocument{issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, asks: asks}
}

var waveBlock = map[string]string{"wave": "How many regions take the first wave?"}

func TestAVersionRestoringTheApprovedTextCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	document := approveThenChange(t, handler, "Restore the approved text", "", nil)
	artifactID := document.artifactID

	advice := testserver.AgentEdit(t, handler, artifactID, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
	if restored, approved := testserver.VersionMarkdown(t, handler, artifactID, 3), testserver.VersionMarkdown(t, handler, artifactID, 1); restored != approved {
		t.Fatalf("version 3 = %q, want version 1's text %q", restored, approved)
	}
	apitest.RequireReviewCarriedWith(t, handler, artifactID, 3, 1, apitest.RestoreSentence(1), nil)
	if reviews := apitest.DocumentReviews(t, handler, artifactID); len(reviews) != 2 {
		t.Fatalf("reviews = %+v, want the approval and its carry", reviews)
	}
	if advice.SupersededApproval != nil {
		t.Fatalf("the undo's superseded_approval = %#v, want none: its version carries the approval", advice.SupersededApproval)
	}

	approvedSeq, versionSeq := 0, 0
	for _, event := range apitest.CarryEvents(t, handler, document.issueKey) {
		switch event.Type {
		case "artifact.approved":
			payload := apitest.DecodePayload[struct {
				Version int     `json:"version"`
				Reason  *string `json:"reason"`
				AskID   *string `json:"ask_id"`
			}](t, event)
			if payload.Version == 3 {
				if event.Actor != (model.Actor{Kind: "user", ID: "alice", Proven: true}) || payload.Reason == nil || *payload.Reason != apitest.RestoreSentence(1) || payload.AskID != nil {
					t.Fatalf("restored artifact.approved = actor %#v payload %s", event.Actor, event.Payload)
				}
				approvedSeq = event.Seq
			}
		case "artifact.version":
			if apitest.DecodePayload[struct {
				Version model.Version `json:"version"`
			}](t, event).Version.Number == 3 {
				versionSeq = event.Seq
			}
		}
	}
	if approvedSeq == 0 || versionSeq == 0 || approvedSeq >= versionSeq {
		t.Fatalf("artifact.approved seq %d, artifact.version seq %d, want both for version 3 with the approval first", approvedSeq, versionSeq)
	}

	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusOK || !strings.Contains(requested.Body.String(), `"ask":null`) || !strings.Contains(requested.Body.String(), `"state":"approved"`) {
		t.Fatalf("request after the undo: status=%d body=%s, want the approval at version 3 and no ask", requested.Code, requested.Body.String())
	}
}

func TestAnOpenApprovalRequestIsAnsweredByTheVersionRestoringTheApprovedText(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	artifactID := approveThenChange(t, handler, "Request open at the undo", "", nil).artifactID
	request := apitest.RequestApproval(t, handler, artifactID)
	if request.Approval.Version != 2 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at version 2 following the approval of version 1", request.Approval)
	}

	testserver.AgentEdit(t, handler, artifactID, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
	apitest.RequireReviewCarriedWith(t, handler, artifactID, 3, 1, apitest.RestoreSentence(1), &request.ID)
	answered := testserver.ReadBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "alice" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{"Approve"}) || answered.Answer.Text == nil || *answered.Answer.Text != apitest.RestoreSentence(1) {
		t.Fatalf("request after the undo = state %q answer %#v, want Approve by alice with the restore's reason", answered.State, answered.Answer)
	}
	if answered.Approval == nil || answered.Approval.Version != 3 {
		t.Fatalf("request after the undo names version %#v, want 3", answered.Approval)
	}
}

func TestANamedVersionThatChangesNothingKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Name an unchanged version", apitest.RestoreSpec)
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")

	named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "nothing changed"}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
	apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 2, 1, apitest.RestoreSentence(1), nil)
}

func TestAnUploadOfTheApprovedTextCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	document := approveThenChange(t, handler, "Upload the approved text again", "", nil)

	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+document.issueKey+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md", "content": testserver.VersionMarkdown(t, handler, document.artifactID, 1),
		"precondition": apitest.UploadBase(t, handler, document.artifactID),
	})
	advice := testserver.AdviceFromResponse(t, uploaded.Code, uploaded.Body.String())
	apitest.WaitForArtifactVersion(t, handler, document.artifactID, 3)
	if restored, approved := testserver.VersionMarkdown(t, handler, document.artifactID, 3), testserver.VersionMarkdown(t, handler, document.artifactID, 1); restored != approved {
		t.Fatalf("version 3 = %q, want version 1's text %q", restored, approved)
	}
	apitest.RequireReviewCarriedWith(t, handler, document.artifactID, 3, 1, apitest.RestoreSentence(1), nil)
	if advice.SupersededApproval != nil {
		t.Fatalf("the upload's superseded_approval = %#v, want none: its version carries the approval", advice.SupersededApproval)
	}
}

const respellSpec = "# Plan\n\nThe service ships behind a flag.\n\n- first\n\n- second\n\n- third\n"

func TestAnUploadOfAnApprovedTextAnotherRendererVersionStoredCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Upload a text another renderer version stored", respellSpec)
	artifactID := issue.PrimaryArtifactID
	testserver.AwaitSettled(t, database, artifactID)
	written := testserver.VersionMarkdown(t, handler, artifactID, 1)
	another := pmdoc.RendererVersion - 1
	approved := apitest.RespellVersion(t, database, artifactID, 1, &another)
	if review := apitest.ReviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want an approval of version 1", review)
	}
	testserver.AgentEdit(t, handler, artifactID, 2, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
	apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")
	request := apitest.RequestApproval(t, handler, artifactID)
	if request.Approval.Version != 2 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at version 2 following the approval of version 1", request.Approval)
	}

	upload := func(number int, content string) {
		t.Helper()
		uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
			"actor": apitest.SessionActor(), "name": "spec.md", "content": content,
			"precondition": apitest.UploadBase(t, handler, artifactID),
		})
		testserver.AdviceFromResponse(t, uploaded.Code, uploaded.Body.String())
		apitest.WaitForArtifactVersion(t, handler, artifactID, number)
	}
	upload(3, strings.Replace(approved, "- third\n", "- fourth\n", 1))
	apitest.RequireNoCarry(t, handler, artifactID, 1, "awaiting")
	if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "open" {
		t.Fatalf("approval request after version 3 = state %q answer %#v, want it still open", ask.State, ask.Answer)
	}

	upload(4, approved)
	if restored := testserver.VersionMarkdown(t, handler, artifactID, 4); restored != written || restored == approved {
		t.Fatalf("version 4 = %q, want this build's spelling %q of version 1's stored text %q", restored, written, approved)
	}
	apitest.RequireReviewCarriedWith(t, handler, artifactID, 4, 1, apitest.RestoreSentence(1), &request.ID)
	answered := testserver.ReadBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "alice" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("request after version 4 = state %q answer %#v, want Approve by alice", answered.State, answered.Answer)
	}
}

func TestANamedVersionKeepsCurrentAnApprovalOfATextAnotherRendererVersionStored(t *testing.T) {
	t.Parallel()
	another := pmdoc.RendererVersion - 1
	for _, test := range []struct {
		name  string
		stamp *int
	}{
		{"stamped with another renderer version", &another},
		{"stamped with none", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Name a version of a text another renderer version stored", respellSpec)
			artifactID := issue.PrimaryArtifactID
			testserver.AwaitSettled(t, database, artifactID)
			written := testserver.VersionMarkdown(t, handler, artifactID, 1)
			approved := apitest.RespellVersion(t, database, artifactID, 1, test.stamp)
			if review := apitest.ReviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}

			named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/versions",
				map[string]string{"summary": "nothing changed"}, "alice")
			if named.Code != http.StatusCreated {
				t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
			}
			apitest.WaitForArtifactVersion(t, handler, artifactID, 2)
			if version := testserver.VersionMarkdown(t, handler, artifactID, 2); version != written || version == approved {
				t.Fatalf("version 2 = %q, want this build's spelling %q of version 1's stored text %q", version, written, approved)
			}
			apitest.RequireReviewCarriedWith(t, handler, artifactID, 2, 1, apitest.RestoreSentence(1), nil)
		})
	}
}

func TestACommentKeepsCurrentAnApprovalOfATextThatAnotherRendererVersionWroteOtherwise(t *testing.T) {
	t.Parallel()
	older, newer := pmdoc.RendererVersion-1, pmdoc.RendererVersion+1
	for _, test := range []struct {
		name  string
		stamp *int
	}{
		{"an older renderer version", &older},
		{"a newer renderer version", &newer},
		{"no renderer version", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Comment on a text another renderer version wrote", "# Plan\n\nThe service ships behind a flag.\n\n- [x] Announce the dates.\n")
			artifactID := issue.PrimaryArtifactID
			testserver.AwaitSettled(t, database, artifactID)
			approved := "# Plan\n\nThe service ships behind a flag.\n\n- Announce the dates.\n"
			apitest.StoreVersionAs(t, database, artifactID, 1, approved, test.stamp)
			if review := apitest.ReviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}

			commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "Which flag?", "anchor": map[string]any{"artifact": "spec", "quote": "behind a flag"},
			}, "bob")
			if commented.Code != http.StatusCreated {
				t.Fatalf("comment on the document: status=%d body=%s", commented.Code, commented.Body.String())
			}
			if comment := apitest.DecodeBody[model.Comment](t, commented); comment.Anchor == nil || comment.Anchor.Version != 1 {
				t.Errorf("the comment's anchor = %#v, want it at version 1", comment.Anchor)
			}
			requireNoVersionPast(t, handler, database, artifactID, 1)
			if stored := testserver.VersionMarkdown(t, handler, artifactID, 1); stored != approved {
				t.Errorf("version 1 = %q, want the approved text %q", stored, approved)
			}
			apitest.RequireNoCarry(t, handler, artifactID, 1, "approved")

			testserver.AgentEdit(t, handler, artifactID, 2, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
			apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")
		})
	}
}

func approveThenOthersAnswer(t *testing.T, handler http.Handler, database *store.Store, title string) approvedDocument {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, apitest.RestoreSpec+"\n"+apitest.WaveAsk)
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, waveBlock)
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "bob", []string{"Two"}, "", nil)
	testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 1, 1)
	requireCarriedByTheAttributeCase(t, handler, issue.PrimaryArtifactID, "alice", 1, 2)
	deleteWave := map[string]any{"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "delete", "block": "wave"}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID)}
	if refused := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", deleteWave); refused.Code != http.StatusConflict ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.AnsweredAskKept.Name() {
		t.Fatalf("the agent deletes the block bob answered: status=%d body=%s, want 409 %s", refused.Code, refused.Body.String(), apicode.AnsweredAskKept.Name())
	}
	requireNoVersionPast(t, handler, database, issue.PrimaryArtifactID, 2)
	if deleted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", deleteWave, "bob"); deleted.Code != http.StatusOK {
		t.Fatalf("bob deletes the block he answered: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 2, "stale")
	return approvedDocument{issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, asks: asks}
}

func requireApprovedTextRestored(t *testing.T, handler http.Handler, database *store.Store, document approvedDocument) {
	t.Helper()
	apitest.WaitForArtifactVersion(t, handler, document.artifactID, 4)
	if restored, approved := testserver.VersionMarkdown(t, handler, document.artifactID, 4), testserver.VersionMarkdown(t, handler, document.artifactID, 1); restored != approved {
		t.Fatalf("version 4 = %q, want version 1's text %q", restored, approved)
	}
	latest := testserver.RequireStateVersionsPast(t, handler, database, document.artifactID, 4, 1)
	if kept, answered := testserver.VersionMarkdown(t, handler, document.artifactID, latest), testserver.VersionMarkdown(t, handler, document.artifactID, 2); kept != answered {
		t.Fatalf("version %d = %q, want version 2's text %q, the block showing bob's answer's kept state", latest, kept, answered)
	}
	requireCarriedByTheAttributeCase(t, handler, document.artifactID, "alice", 1, latest)
	if ask := testserver.ReadBlockAsk(t, handler, document.asks["wave"]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "bob" {
		t.Fatalf("the restored block's ask = state %q answer %#v, want bob's answer kept", ask.State, ask.Answer)
	}
}

func TestTheApprovedTextOverABlockDecidedSinceCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenOthersAnswer(t, handler, database, "Approved text over a decided block")
	request := apitest.RequestApproval(t, handler, document.artifactID)

	testserver.AgentEdit(t, handler, document.artifactID, 4, map[string]string{"op": "insert", "after": "end", "markdown": apitest.WaveAsk})
	requireApprovedTextRestored(t, handler, database, document)
	if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "answered" {
		t.Fatalf("approval request after version 4 = state %q answer %#v, want it answered by the carry", ask.State, ask.Answer)
	}
}

func TestAnUploadOfTheApprovedTextOverABlockDecidedSinceCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenOthersAnswer(t, handler, database, "Uploaded approved text over a decided block")

	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+document.issueKey+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md", "content": testserver.VersionMarkdown(t, handler, document.artifactID, 1),
		"precondition": apitest.UploadBase(t, handler, document.artifactID),
	})
	if advice := testserver.AdviceFromResponse(t, uploaded.Code, uploaded.Body.String()); advice.SupersededApproval != nil {
		t.Fatalf("the upload's superseded_approval = %#v, want none: the approval was already stale", advice.SupersededApproval)
	}
	requireApprovedTextRestored(t, handler, database, document)
}

func TestAVersionOneCharacterFromTheApprovedTextLeavesTheApprovalStale(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	artifactID := approveThenChange(t, handler, "Nearly restore the approved text", "", nil).artifactID

	advice := testserver.AgentEdit(t, handler, artifactID, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag!"))
	approved, nearly := testserver.VersionMarkdown(t, handler, artifactID, 1), testserver.VersionMarkdown(t, handler, artifactID, 3)
	if want := strings.Replace(approved, "behind a flag.", "behind a flag!", 1); nearly != want || len(nearly) != len(approved) {
		t.Fatalf("version 3 = %q, want version 1 with one character changed, %q", nearly, want)
	}
	apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")
	if advice.SupersededApproval != nil {
		t.Fatalf("the near undo's superseded_approval = %#v, want none: the approval was already stale", advice.SupersededApproval)
	}
	request := apitest.RequestApproval(t, handler, artifactID)
	if request.Approval.Version != 3 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at version 3 following the approval of version 1", request.Approval)
	}
}

func TestARestoredTextAroundADecisionBlockTheAgentRewordedLeavesTheApprovalStale(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	artifactID := approveThenChange(t, handler, "Restore around a reworded block", "\n"+apitest.WaveAsk, waveBlock).artifactID

	testserver.AgentEdit(t, handler, artifactID, 3,
		apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."),
		apitest.ReplaceOp("How many regions take the first wave?", "How many regions go in the first wave?"))
	requireRestoredAroundAChangedBlock(t, handler, artifactID, 3)
	apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")
}

func TestARestoredTextAroundTheApproversOwnAnswerIsTheApprovedText(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenChange(t, handler, "Restore around her answer", "\n"+apitest.WaveAsk, waveBlock)
	artifactID := document.artifactID

	apitest.AnswerDecisionBlock(t, handler, document.asks["wave"], "alice", []string{"Two"}, "", nil)
	testserver.RequireStateVersionsPast(t, handler, database, artifactID, 2, 1)
	apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")

	testserver.AgentEdit(t, handler, artifactID, 4, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
	restored, approved := testserver.VersionMarkdown(t, handler, artifactID, 4), testserver.VersionMarkdown(t, handler, artifactID, 1)
	if apitest.AskServerAttribute.ReplaceAllString(restored, "") != approved || !strings.Contains(restored, ` state="answered" answered_by="alice" answered_at="`) {
		t.Fatalf("version 4 = %q, want version 1's text %q but for the block's kept state of her answer", restored, approved)
	}
	apitest.RequireReviewCarriedWith(t, handler, artifactID, 4, 1, apitest.AttributeRemovalSentence(1), nil)
	if ask := testserver.ReadBlockAsk(t, handler, document.asks["wave"]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
		t.Fatalf("the block's ask = state %q answer %#v, want alice's answer on it", ask.State, ask.Answer)
	}
}

func requireRestoredAroundAChangedBlock(t *testing.T, handler http.Handler, artifactID string, number int) {
	t.Helper()
	approved, restored := testserver.VersionMarkdown(t, handler, artifactID, 1), testserver.VersionMarkdown(t, handler, artifactID, number)
	if cutAskBlocks(t, restored) != cutAskBlocks(t, approved) || restored == approved {
		t.Fatalf("version %d = %q, want version 1's text %q outside a changed ask block", number, restored, approved)
	}
}

func cutAskBlocks(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	kept := tree.Children[:0]
	for _, child := range tree.Children {
		if child.Type != "ask" {
			kept = append(kept, child)
		}
	}
	tree.Children = kept
	cut, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render %q without its ask blocks: %v", markdown, err)
	}
	return cut
}
