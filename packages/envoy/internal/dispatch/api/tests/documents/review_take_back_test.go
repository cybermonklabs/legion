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

	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "A separately approved document", "Ship behind a flag.")
	standing := apitest.ReviewDocument(t, handler, other.PrimaryArtifactID, "alice", "approved", "")

	type review struct {
		model.ArtifactReview
		WithdrawnAt *time.Time `json:"withdrawn_at"`
	}
	checkDocument := func(t *testing.T, apiVersion int, want *time.Time) {
		t.Helper()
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
			t.Fatalf("history = %+v, want the carry at v%d and two approvals of v%d", rows, carried, version)
		}
		for i, at := range []time.Time{answer, earlier} {
			row := rows[i+1]
			if row.Version != version || row.AskID == nil || *row.AskID != request.ID || !row.CreatedAt.Equal(at) {
				t.Fatalf("review %d = %+v, want approval of v%d from ask %s at %s", i+1, row, version, request.ID, at)
			}
		}
		for i, wantAt := range []*time.Time{want, want, &earlierWithdrawal} {
			got := rows[i].WithdrawnAt
			if (got == nil) != (wantAt == nil) || (wantAt != nil && !got.Equal(*wantAt)) {
				t.Errorf("review %d for document v%d has withdrawn_at %v, want %v", i, rows[i].Version, got, wantAt)
			}
		}
	}
	check := func(t *testing.T, want *time.Time) {
		t.Helper()
		for _, apiVersion := range []int{1, 2} {
			t.Run(fmt.Sprintf("document reviews v%d", apiVersion), func(t *testing.T) {
				checkDocument(t, apiVersion, want)
			})
			t.Run(fmt.Sprintf("my reviews v%d", apiVersion), func(t *testing.T) {
				read := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v%d/me/reviews", apiVersion), nil, "alice")
				apitest.RequireTaken(t, "read my reviews", read, http.StatusOK)
				page := apitest.DecodeBody[struct {
					Items []review `json:"items"`
					Rows  []review `json:"rows"`
					Total int      `json:"total"`
				}](t, read)
				rows := page.Items
				if apiVersion == 1 {
					rows = page.Rows
				}
				if len(rows) != 2 || page.Total != 2 {
					t.Fatalf("my reviews = %s, want the carry and the standing direct review", read.Body)
				}
				if rows[0].ID != standing.ID || rows[0].WithdrawnAt != nil {
					t.Errorf("standing review = %+v, want review %s without withdrawn_at", rows[0], standing.ID)
				}
				carry := rows[1]
				if carry.ArtifactID != artifact || carry.Version != carried ||
					carry.CarriesVersion == nil || *carry.CarriesVersion != version || carry.AskID != nil {
					t.Fatalf("my carried approval = %+v, want the carry of document v%d to v%d", carry, version, carried)
				}
				if got := carry.WithdrawnAt; (got == nil) != (want == nil) || (want != nil && !got.Equal(*want)) {
					t.Errorf("my carried approval has withdrawn_at %v, want %v", got, want)
				}
			})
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
