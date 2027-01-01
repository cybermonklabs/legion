package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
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

func TestDecisionReturnFromTheGraph(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const spec = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	issue := newRestoreIssue(t, spec+removedRestoreAsk("q-store", "Which store holds the corpus?"))
	ask := issue.answer(issue.spec, "q-store", "The database.")
	issue.replace(issue.spec, spec)
	version := latestVersionNumber(t, issue.service, issue.spec)
	declined := func(author string) bool {
		t.Helper()
		if _, err := issue.database.Pool.Exec(ctx, `update artifact_versions set authors = jsonb_build_array($3::jsonb), created_at = now() + interval '1 second' where artifact_id = $1 and number = $2`,
			issue.spec, version, actorJSON(t, model.Actor{Kind: "user", ID: author})); err != nil {
			t.Fatalf("name who wrote version %d: %v", version, err)
		}
		declined, err := ReturnDeclined(ctx, issue.database.Pool, graphcensus.RestoreWork{
			Shape: graphcensus.RestoreReturns, Issue: "DOC-1", Ask: ask, BlockID: "q-store", Spec: issue.refKey(issue.spec),
		})
		if err != nil {
			t.Fatal(err)
		}
		return declined
	}
	if declined("alice") || !declined("carol") {
		t.Fatal("before the rows lose their answers, a version of the answerer's own answer removes the block, or one of another person does not")
	}
	clearAnswersOfRows(t, issue.database)
	if declined("alice") {
		t.Error("the version that alice's own answer wrote reads as her removal of the block")
	}
	if !declined("carol") {
		t.Error("the version that carol wrote does not read as her removal of the block")
	}
}
