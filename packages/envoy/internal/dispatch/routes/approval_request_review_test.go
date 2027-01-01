//go:build testhooks

package routes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConditionalApprovalRequestReview(t *testing.T) {
	t.Parallel()
	rig := newAgentBearerRig(t, nil)
	token := rig.mint(t, "approval reviewer", "person", "approve")
	const session = "session-0123456789abcdef"
	const reason = "Review from the judging session."

	readAsk := func(t *testing.T, id string) model.Ask {
		t.Helper()
		return approvalResponse[struct {
			Ask model.Ask `json:"ask"`
		}](t, rig.cookieRequest(t, http.MethodGet, "/api/v1/asks/"+id, nil), http.StatusOK).Ask
	}
	openApproval := func(t *testing.T, spec string) model.Ask {
		t.Helper()
		return approvalResponse[struct {
			Ask model.Ask `json:"ask"`
		}](t, rig.cookieRequest(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests",
			map[string]bool{"include_verification": true}), http.StatusCreated).Ask
	}
	fixture := func(t *testing.T) (spec, sibling, ask string, revise func()) {
		t.Helper()
		issue := approvalResponse[model.Issue](t, rig.cookieRequest(t, http.MethodPost, "/api/v1/issues",
			map[string]string{"project": agentBearerProject, "title": t.Name(), "spec": "One spec.", "assignee": agentBearerOwner}), http.StatusCreated)
		owner := "/api/v1/issues/" + issue.Key
		upload := func(body map[string]any) model.Artifact {
			return approvalResponse[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, rig.cookieRequest(t, http.MethodPost, owner+"/artifacts", body), http.StatusCreated).Artifact
		}
		spec = issue.PrimaryArtifactID
		sibling = upload(map[string]any{"name": "verification.md", "content": "# Verification\n\nOne.\n"}).ID
		opened := openApproval(t, spec)
		if opened.ID == "" || opened.Approval == nil || len(opened.Approval.Documents) != 2 ||
			opened.Approval.Documents[0].ArtifactID != spec || opened.Approval.Documents[0].Version != 1 ||
			opened.Approval.Documents[1].ArtifactID != sibling || opened.Approval.Documents[1].Version != 1 {
			t.Fatalf("opened ask = %+v, want the two planted documents at version 1", opened)
		}
		return spec, sibling, opened.ID, func() {
			text := approvalResponse[struct {
				Token string `json:"token"`
			}](t, rig.cookieRequest(t, http.MethodGet, "/api/v1/artifacts/"+sibling+"/text", nil), http.StatusOK)
			upload(map[string]any{"name": "verification.md", "content": "# Verification\n\nTwo.\n",
				"precondition": map[string]string{"document": text.Token}})
			current := readAsk(t, opened.ID)
			if current.Approval == nil || current.Approval.Document(spec) == nil || current.Approval.Document(sibling) == nil ||
				current.Approval.Document(spec).Version != 1 || current.Approval.Document(sibling).Version != 2 {
				t.Fatalf("approval documents after revising only the sibling = %+v", current.Approval)
			}
			t.Log("Open approval names spec version 1 and Verification version 2 after the sibling edit.")
		}
	}
	document := func(artifact string, version int) map[string]any {
		return map[string]any{"artifact_id": artifact, "version": version}
	}
	guarded := func(spec, ask string, documents ...map[string]any) *httptest.ResponseRecorder {
		return rig.serve(rig.bearerRequest(http.MethodPost, "/api/v2/artifacts/"+spec+"/approval-request-reviews", token.Token, map[string]any{
			"ask_id": ask, "documents": documents, "state": "approved", "reason": reason,
			"expected_waiting_on_person": agentBearerOwner,
			"actor":                      map[string]string{"kind": "session", "id": session},
		}))
	}
	listReviews := func(t *testing.T, artifact string) []model.ArtifactReview {
		t.Helper()
		return approvalResponse[struct {
			Items []model.ArtifactReview `json:"items"`
		}](t, rig.cookieRequest(t, http.MethodGet, "/api/v2/artifacts/"+artifact+"/reviews", nil), http.StatusOK).Items
	}
	wantReview := func(t *testing.T, artifact, ask string, version int) model.ArtifactReview {
		t.Helper()
		reviews := listReviews(t, artifact)
		if len(reviews) != 1 || reviews[0].Version != version || reviews[0].State != "approved" ||
			reviews[0].AskID == nil || *reviews[0].AskID != ask || reviews[0].Actor.ID != agentBearerOwner {
			t.Fatalf("reviews of %s = %+v, want one owner approval at version %d on %s", artifact, reviews, version, ask)
		}
		return reviews[0]
	}
	wantRefusal := func(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status || refusalCode(response) != code {
			t.Fatalf("conditional review = %d %s, want %d %s", response.Code, response.Body, status, code)
		}
	}
	wantNoReviews := func(t *testing.T, spec, sibling, ask string) {
		t.Helper()
		for _, artifact := range []string{spec, sibling} {
			if reviews := listReviews(t, artifact); len(reviews) != 0 {
				t.Errorf("reviews of %s after refusal = %+v, want none", artifact, reviews)
			}
		}
		if current := readAsk(t, ask); current.State != "open" || current.Answer != nil {
			t.Errorf("ask after refusal = %+v, want it still open and unanswered", current)
		}
	}
	handOff := func(t *testing.T, id string) model.Ask {
		t.Helper()
		before := readAsk(t, id)
		if before.State != "open" || before.WaitingOnPerson != agentBearerOwner {
			t.Fatalf("ask before handoff = %+v, want it waiting for %s", before, agentBearerOwner)
		}
		moved := rig.cookieRequest(t, http.MethodPut, "/api/v1/asks/"+id+"/asked-of",
			map[string]string{"asked_of": agentBearerOther})
		if moved.Code != http.StatusOK {
			t.Fatalf("handoff = %d %s, want 200", moved.Code, moved.Body)
		}
		after := readAsk(t, id)
		if after.State != "open" || after.WaitingOnPerson != agentBearerOther ||
			!sameReviewFixtureEditVersion(before.EditedAt, after.EditedAt) {
			t.Fatalf("handoff changed the wrong fields: before=%+v after=%+v", before, after)
		}
		return before
	}

	t.Run("guard refuses an approval after handoff", func(t *testing.T) {
		spec, sibling, ask, _ := fixture(t)
		before := handOff(t, ask)
		response := rig.serve(rig.bearerRequest(http.MethodPost, "/api/v2/artifacts/"+spec+"/approval-request-reviews", token.Token, map[string]any{
			"ask_id": ask, "documents": []map[string]any{document(spec, 1), document(sibling, 1)},
			"state": "approved", "reason": reason, "expected_waiting_on_person": before.WaitingOnPerson,
			"actor": map[string]string{"kind": "session", "id": session},
		}))
		wantRefusal(t, response, http.StatusConflict, "ASK_WAITING_PERSON_CHANGED")
		wantNoReviews(t, spec, sibling, ask)
	})
	t.Run("guard refuses a question answer after handoff", func(t *testing.T) {
		issue := approvalResponse[model.Issue](t, rig.cookieRequest(t, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": agentBearerProject, "title": t.Name(), "spec": "One spec.", "assignee": agentBearerOwner,
		}), http.StatusCreated)
		question := approvalResponse[model.Ask](t, rig.cookieRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
			map[string]string{"question": "Is the scratch release scheduled?"}), http.StatusCreated)
		before := handOff(t, question.ID)
		response := rig.serve(rig.bearerRequest(http.MethodPost, "/api/v1/asks/"+question.ID+"/answer", token.Token, map[string]any{
			"expected_edited_at": before.EditedAt, "expected_waiting_on_person": before.WaitingOnPerson,
			"text": "The release has a confirmed window.", "actor": map[string]string{"kind": "session", "id": session},
		}))
		wantRefusal(t, response, http.StatusConflict, "ASK_WAITING_PERSON_CHANGED")
		current := readAsk(t, question.ID)
		if current.State != "open" || current.Answer != nil || current.WaitingOnPerson != agentBearerOther {
			t.Errorf("question after refusal = %+v, want it open and unanswered for %s", current, agentBearerOther)
		}
	})

	t.Run("legacy guard accepts changed sibling", func(t *testing.T) {
		spec, sibling, ask, revise := fixture(t)
		revise()
		response := rig.cookieRequest(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/versions/1/reviews", map[string]string{"state": "approved"})
		if response.Code != http.StatusCreated {
			t.Fatalf("existing versioned review = %d %s, want 201", response.Code, response.Body)
		}
		wantReview(t, spec, ask, 1)
		wantReview(t, sibling, ask, 2)
		t.Log("The old route returned 201 and recorded a review of Verification version 2.")
	})
	t.Run("guard refuses changed sibling", func(t *testing.T) {
		spec, sibling, ask, revise := fixture(t)
		revise()
		response := guarded(spec, ask, document(spec, 1), document(sibling, 1))
		wantRefusal(t, response, http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantNoReviews(t, spec, sibling, ask)
		t.Logf("Guarded review returned %d %s", response.Code, response.Body)
	})
	t.Run("guard waits for the sibling room and refuses its unsettled edit", func(t *testing.T) {
		spec, sibling, ask, _ := fixture(t)
		ctx := t.Context()
		versioned := docs.NewPgVersioned(rig.database)
		loaded, err := versioned.LoadDocument(ctx, sibling)
		if err != nil || loaded.Doc == nil {
			t.Fatalf("load the Verification room: %v", err)
		}
		defer loaded.Doc.Destroy()
		peer := &documentPeer{Peer: &docstest.Peer{Peer: &docspeer.Peer{Doc: loaded.Doc}}}
		update := typedUpdate(t, peer, "The sibling changed after judgement.")
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := versioned.AppendUpdateTx(ctx, tx, sibling, update, true); err != nil {
			t.Fatal(err)
		}
		var holderPID int32
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
			t.Fatalf("read the sibling room lock holder's backend PID: %v", err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- guarded(spec, ask, document(spec, 1), document(sibling, 1)) }()
		testwait.Until(t, "the review to wait on the sibling room's lock", func() (bool, bool) {
			select {
			case early := <-answered:
				t.Fatalf("review answered before waiting on the sibling room: %d %s", early.Code, early.Body)
			default:
			}
			var pending bool
			if err := rig.database.Pool.QueryRow(ctx, `select exists (
				select 1 from pg_stat_activity where datname = current_database() and $1::integer = any(pg_blocking_pids(pid))
			)`, holderPID).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return pending, pending
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		response := testwait.Receive(t, "the review to answer after the sibling room commits", answered)
		wantRefusal(t, response, http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantNoReviews(t, spec, sibling, ask)
	})
	t.Run("guard checks exact set and answers once", func(t *testing.T) {
		spec, sibling, ask, _ := fixture(t)
		wantRefusal(t, guarded(spec, ask, document(spec, 1)), http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantRefusal(t, guarded(spec, ask, document(sibling, 1)), http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantRefusal(t, guarded(spec, ask, document(spec, 1), document(sibling, 1), document("00000000-0000-0000-0000-000000000001", 1)), http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantRefusal(t, guarded(spec, ask, document(spec, 1), document(spec, 1)), http.StatusBadRequest, "INVALID_REVIEW")
		wantRefusal(t, guarded(spec, "00000000-0000-0000-0000-000000000001", document(spec, 1), document(sibling, 1)), http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantNoReviews(t, spec, sibling, ask)
		written := approvalResponse[struct {
			model.ArtifactReview
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, guarded(spec, ask, document(sibling, 1), document(spec, 1)), http.StatusCreated)
		if written.ID == "" || written.ArtifactID != spec || written.Version != 1 || written.AskID == nil || *written.AskID != ask {
			t.Fatalf("conditional review response = %+v, want the cited document's review", written)
		}
		current := readAsk(t, ask)
		if current.State != "answered" || current.Answer == nil {
			t.Fatalf("ask after approval = %+v, want answered", current)
		}
		matches := 0
		for _, eventID := range written.Recipients.EventIDs {
			path := fmt.Sprintf("/api/v2/events/%d?assignee=me&kind=approval&project=%s", eventID, agentBearerProject)
			reply := rig.cookieRequest(t, http.MethodGet, path, nil)
			if reply.Code == http.StatusNotFound {
				continue
			}
			event := approvalResponse[struct {
				ID      int64       `json:"id"`
				Type    string      `json:"type"`
				Project string      `json:"project"`
				Actor   model.Actor `json:"actor"`
				Payload struct {
					ID     string          `json:"id"`
					Answer model.AskAnswer `json:"answer"`
				} `json:"payload"`
			}](t, reply, http.StatusOK)
			if event.Type != "ask.answered" {
				continue
			}
			matches++
			answer := event.Payload.Answer
			if event.ID != eventID || event.Project != agentBearerProject || event.Payload.ID != ask ||
				event.Actor.Kind != "user" || event.Actor.ID != agentBearerOwner || event.Actor.Act == nil ||
				event.Actor.Act.Session != session || event.Actor.Act.TokenID != token.ID ||
				answer.User != agentBearerOwner || !answer.At.Equal(current.Answer.At) ||
				answer.Text == nil || *answer.Text != reason || answer.Act == nil ||
				answer.Act.Session != session || answer.Act.TokenID != token.ID {
				t.Fatalf("exact answer event %d does not match the guarded write: %+v", eventID, event)
			}
		}
		if matches != 1 {
			t.Fatalf("write event IDs %v yielded %d exact ask answers, want one", written.Recipients.EventIDs, matches)
		}
		wantRefusal(t, guarded(spec, ask, document(spec, 1), document(sibling, 1)), http.StatusConflict, "REVIEW_VERSION_MOVED")
		for _, artifact := range []string{spec, sibling} {
			review := wantReview(t, artifact, ask, 1)
			if review.Reason == nil || *review.Reason != reason || review.Actor.Act == nil ||
				review.Actor.Act.Session != session || review.Actor.Act.TokenID != token.ID || review.Actor.Act.SessionProven {
				t.Errorf("review of %s lacks the reason and attribution from this call: %+v (act %+v)", artifact, review, review.Actor.Act)
			}
		}
	})
	t.Run("guard refuses replaced request with the same versions", func(t *testing.T) {
		spec, sibling, ask, _ := fixture(t)
		resolved := rig.cookieRequest(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve",
			map[string]string{"kind": "retracted", "reason": "Refile the request."})
		if resolved.Code != http.StatusOK {
			t.Fatalf("retract approval request: %d %s", resolved.Code, resolved.Body)
		}
		replacement := openApproval(t, spec)
		if replacement.ID == "" || replacement.ID == ask || replacement.Approval == nil || len(replacement.Approval.Documents) != 2 ||
			replacement.Approval.Documents[0].Version != 1 || replacement.Approval.Documents[1].Version != 1 {
			t.Fatalf("replacement approval ask = %+v, want a new ask for the same versions", replacement)
		}
		wantRefusal(t, guarded(spec, ask, document(spec, 1), document(sibling, 1)), http.StatusConflict, "REVIEW_VERSION_MOVED")
		wantNoReviews(t, spec, sibling, replacement.ID)
	})
}

func sameReviewFixtureEditVersion(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func approvalResponse[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var result T
	if err := json.Unmarshal(response.Body.Bytes(), &result); response.Code != status || err != nil {
		t.Fatalf("response = %d %s (%v), want %d", response.Code, response.Body, err, status)
	}
	return result
}
