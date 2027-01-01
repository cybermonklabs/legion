package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func clearAnswersOfRows(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		alter table asks drop constraint if exists asks_answer_state_check, drop constraint if exists asks_resolution_state_check;
		alter table asks disable trigger user;
		update asks set answer = null, resolution = null;
		alter table asks enable trigger user`); err != nil {
		t.Fatalf("clear the answers of the rows: %v", err)
	}
}

func TestApproverAnswerFromTheGraph(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		scopes  []string
		carries bool
	}{
		{name: "an agent that may approve", scopes: []string{model.ScopePerson, model.ScopeApprove}, carries: true},
		{name: "an agent that may not approve", scopes: []string{model.ScopePerson}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			service, artifactID := seedIndexedShipAsk(t, "ship")
			database := service.store
			approved := latestVersionNumber(t, service, artifactID)
			approveStoredVersion(t, database, artifactID, approved, "alice")
			var approvedAt time.Time
			if err := database.Pool.QueryRow(ctx, `select created_at from artifact_reviews where artifact_id = $1`, artifactID).Scan(&approvedAt); err != nil {
				t.Fatalf("read when alice approved: %v", err)
			}
			text, err := service.Text(ctx, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := joinedReplaceText(service, artifactID, text+"\n"+waveBlock, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}); err != nil {
				t.Fatalf("add the block: %v", err)
			}
			settleCurrentGeneration(t, service, artifactID)

			answerActAsk(t, service, artifactID, "wave", model.AskAnswer{User: "alice", Selected: []string{"One"}, At: approvedAt.Add(time.Second),
				Act: &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "planner", Scopes: test.scopes}})
			clearAnswersOfRows(t, database)
			settleCurrentGeneration(t, service, artifactID)

			if reviews, approvals := carriedReviews(t, database, artifactID); (reviews == 2) != test.carries || (approvals == 1) != test.carries {
				t.Errorf("%d reviews and %d events of a carried approval, want the approval of version %d carried: %t", reviews, approvals, approved, test.carries)
			}
		})
	}
}
