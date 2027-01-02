//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func TestReviewHistoryMarksTheTakenBackApprovalAndItsCarry(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Taken-back reviews in history", "# Plan\n\nThe service ships behind a flag.\n")
	artifact := issue.PrimaryArtifactID
	blocks := apitest.InsertDecisionBlocks(t, handler, issue.Key, artifact, apitest.WaveAsk, 2,
		map[string]string{"wave": "How many regions take the first wave?"})
	testserver.AwaitSettled(t, database, artifact)
	request := apitest.RequestApproval(t, handler, artifact)
	path := "/api/v2/asks/" + request.ID + "/state"
	approve := func(note string) time.Time {
		t.Helper()
		approved := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{
			"state": "answered", "selected": []string{"Approve"}, "text": note, "expected_edited_at": nil,
		}, "alice")
		apitest.RequireTaken(t, "approve the version", approved, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.AskWriteV2](t, approved).Answer
		if answer == nil {
			t.Fatal("approval request was answered without an answer")
		}
		return answer.At
	}
	takeBack := func(answerAt time.Time) time.Time {
		t.Helper()
		withdrawn := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{
			"state": "open", "expected_answer_at": apiform.Timestamp(answerAt),
		}, "alice")
		apitest.RequireTaken(t, "take back the approval", withdrawn, http.StatusOK)
		return reviewWithdrawalTime(t, handler, issue.Key, request.ID, answerAt)
	}

	earlier := approve("My first approval.")
	earlierWithdrawal := takeBack(earlier)
	answer := approve("Ship it.")
	apitest.AnswerDecisionBlock(t, handler, blocks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
	version := request.Approval.Version
	carried := testserver.RequireStateVersionsPast(t, handler, database, artifact, version, 1)

	type review struct {
		model.ArtifactReview
		WithdrawnAt *time.Time `json:"withdrawn_at"`
	}
	check := func(t *testing.T, want *time.Time) {
		t.Helper()
		for _, apiVersion := range []int{1, 2} {
			read := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v%d/artifacts/%s/reviews", apiVersion, artifact), nil, "alice")
			apitest.RequireTaken(t, "read artifact reviews", read, http.StatusOK)
			var rows []review
			if apiVersion == 1 {
				rows = apitest.DecodeBody[[]review](t, read)
			} else {
				rows = apitest.DecodeBody[struct {
					Items []review `json:"items"`
				}](t, read).Items
			}
			if len(rows) != 3 || rows[0].Version != carried || rows[0].CarriesVersion == nil ||
				*rows[0].CarriesVersion != version {
				t.Fatalf("v%d history = %+v, want the carry at v%d and two approvals of v%d", apiVersion, rows, carried, version)
			}
			for i, at := range []time.Time{answer, earlier} {
				row := rows[i+1]
				if row.Version != version || row.AskID == nil || *row.AskID != request.ID || !row.CreatedAt.Equal(at) {
					t.Fatalf("v%d review %d = %+v, want approval of v%d from ask %s at %s", apiVersion, i+1, row, version, request.ID, at)
				}
			}
			for i, wantAt := range []*time.Time{want, want, &earlierWithdrawal} {
				got := rows[i].WithdrawnAt
				if (got == nil) != (wantAt == nil) || (wantAt != nil && !got.Equal(*wantAt)) {
					t.Errorf("v%d review %d for document v%d has withdrawn_at %v, want %v", apiVersion, i, rows[i].Version, got, wantAt)
				}
			}
		}
	}
	t.Run("standing", func(t *testing.T) { check(t, nil) })
	at := takeBack(answer)
	t.Run("taken back", func(t *testing.T) { check(t, &at) })
}

func reviewWithdrawalTime(t *testing.T, handler http.Handler, issue, ask string, answerAt time.Time) time.Time {
	t.Helper()
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil, "alice")
	apitest.RequireTaken(t, "read the take-back event", events, http.StatusOK)
	for _, event := range apitest.DecodeBody[[]struct {
		Type      string          `json:"type"`
		CreatedAt time.Time       `json:"created_at"`
		Payload   json.RawMessage `json:"payload"`
	}](t, events) {
		if event.Type != "ask.opened" {
			continue
		}
		var payload model.AskOpenedEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ID == ask && payload.WithdrawnAnswer != nil && payload.WithdrawnAnswer.At.Equal(answerAt) {
			return event.CreatedAt
		}
	}
	t.Fatalf("no ask.opened event records taking back the approval at %s", answerAt)
	return time.Time{}
}
