package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestApprovalAskSummaryRoundTripsTheSharedQuestion(t *testing.T) {
	t.Parallel()
	documents := []model.AskApprovalDocument{{ArtifactID: "artifact-1", Name: "spec.md", Version: 2, RequestedVersion: 2}}
	ask := asks.Ask{
		ID:       "approval-1",
		Question: asks.ApprovalQuestion(documents, "Names the rollback plan."),
		Approval: &model.AskApproval{Name: "spec.md", Version: 2, Documents: documents},
	}
	if summary, err := asks.ApprovalSummary(ask); err != nil || summary != "Names the rollback plan." {
		t.Fatalf("approval summary = %q, %v", summary, err)
	}
}

func TestApprovalAskSummaryRoundTripsATwoDocumentQuestion(t *testing.T) {
	t.Parallel()
	documents := []model.AskApprovalDocument{
		{ArtifactID: "artifact-1", Name: "spec.md", Version: 3, RequestedVersion: 3},
		{ArtifactID: "artifact-2", Name: "verification.md", Version: 2, RequestedVersion: 2},
	}
	question := asks.ApprovalQuestion(documents, "Both describe the live sync.")
	if question != "Approve spec.md (version 3) and verification.md (version 2)? Both describe the live sync." {
		t.Fatalf("two-document question = %q", question)
	}
	ask := asks.Ask{ID: "approval-2", Question: question, Approval: &model.AskApproval{Documents: documents}}
	if summary, err := asks.ApprovalSummary(ask); err != nil || summary != "Both describe the live sync." {
		t.Fatalf("two-document summary = %q, %v", summary, err)
	}
	ask.Question = asks.ApprovalQuestion(documents[:1], "Both describe the live sync.")
	if summary, err := asks.ApprovalSummary(ask); err != nil || summary != "Both describe the live sync." {
		t.Fatalf("summary after an older release reworded the question = %q, %v", summary, err)
	}
}

func TestMovingAnApprovalAskWithNoLedgerIsRefusedAndRewordsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	ctx := context.Background()
	documents := []model.AskApprovalDocument{{ArtifactID: artifactID, Name: "document.md", Version: 1, RequestedVersion: 1}}
	approval, err := json.Marshal(&model.AskApproval{Documents: documents})
	if err != nil {
		t.Fatalf("encode the approval: %v", err)
	}
	question := asks.ApprovalQuestion(documents, "The first cut.")
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question, kind, approval)
		values ('DOC-1', '{"kind":"session","id":"planner"}', $1, 'approval', $2)
	`, question, approval); err != nil {
		t.Fatalf("open the approval request: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction no ledger joined: %v", err)
	}
	defer tx.Rollback(ctx)
	ask, err := asks.OpenRequestUnchecked(ctx, tx, artifactID)
	if err != nil || ask == nil {
		t.Fatalf("read the open approval request = %v, %v", ask, err)
	}
	mover := model.Actor{Kind: "user", ID: "alice"}
	if err := MoveApprovalAsk(ctx, tx, events.NewBroker(), artifactID, model.Version{Number: 2}, "# Second", mover, true); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("moving an approval request with no ledger = %v, want writequeue.ErrNoQueue", err)
	}
	var stored string
	var version int
	var editedAt *time.Time
	if err := tx.QueryRow(ctx, `
		select question, (approval->'documents'->0->>'version')::int, edited_at from asks where id = $1::uuid
	`, ask.ID).Scan(&stored, &version, &editedAt); err != nil {
		t.Fatalf("read the approval request back: %v", err)
	}
	if stored != question || version != 1 || editedAt != nil {
		t.Fatalf("the approval request after the refused rewording = %q at version %d, edited at %v; want %q at version 1, never edited",
			stored, version, editedAt, question)
	}
}
