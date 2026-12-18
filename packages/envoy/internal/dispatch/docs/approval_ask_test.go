package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestApprovalAskSummaryRoundTripsTheSharedQuestion(t *testing.T) {
	t.Parallel()
	documents := []model.AskApprovalDocument{{ArtifactID: "artifact-1", Name: "spec.md", Version: 2, RequestedVersion: 2}}
	ask := model.Ask{
		ID:       "approval-1",
		Question: ApprovalQuestion(documents, "Names the rollback plan."),
		Approval: &model.AskApproval{Name: "spec.md", Version: 2, Documents: documents},
	}
	if summary, err := ApprovalAskSummary(ask); err != nil || summary != "Names the rollback plan." {
		t.Fatalf("approval summary = %q, %v", summary, err)
	}
}

// A request naming a spec and its issue's Verification document asks for both, each at its own
// version, and the summary parses back out of that question too.
func TestApprovalAskSummaryRoundTripsATwoDocumentQuestion(t *testing.T) {
	t.Parallel()
	documents := []model.AskApprovalDocument{
		{ArtifactID: "artifact-1", Name: "spec.md", Version: 3, RequestedVersion: 3},
		{ArtifactID: "artifact-2", Name: "verification.md", Version: 2, RequestedVersion: 2},
	}
	question := ApprovalQuestion(documents, "Both describe the live sync.")
	if question != "Approve spec.md (version 3) and verification.md (version 2)? Both describe the live sync." {
		t.Fatalf("two-document question = %q", question)
	}
	ask := model.Ask{ID: "approval-2", Question: question, Approval: &model.AskApproval{Documents: documents}}
	if summary, err := ApprovalAskSummary(ask); err != nil || summary != "Both describe the live sync." {
		t.Fatalf("two-document summary = %q, %v", summary, err)
	}
	// The release before the documents list rewords such a request to name its first document
	// alone; the summary still parses back out, so a move or a hand-back after it keeps working.
	ask.Question = ApprovalQuestion(documents[:1], "Both describe the live sync.")
	if summary, err := ApprovalAskSummary(ask); err != nil || summary != "Both describe the live sync." {
		t.Fatalf("summary after an older release reworded the question = %q, %v", summary, err)
	}
}

// On a build that creates math, an approval request's question is stored as ApprovalQuestionText
// makes it: its prefix as built, then its summary with line feeds alone but in the body of a
// display formula, read where the question holds it, after the documents' names. A name that opens
// a code fence holds the summary's formula in code, whose carriage returns are line feeds; a
// formula on a later line of the summary keeps its body's; a `$$` that starts the summary opens no
// formula, so its carriage returns are line feeds; and a name's CR LF stays in the prefix, which
// the release before reads only as built. ApprovalAskSummary reads each summary back, and also
// reads a question whose prefix's line endings were read, as a renewal reads the stored question.
func TestAnApprovalQuestionReadsItsSummaryWhereTheQuestionHoldsIt(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	const formula = "Lead.\r\n\r\n$$\r\na\r\nb\n$$"
	for _, row := range []struct {
		name, document, summary, question, read string
	}{
		{"a name holding a line feed and a code fence's opener", "notes\n```\nx.md", formula,
			"Approve notes\n```\nx.md (version 2)? Lead.\n\n$$\na\nb\n$$", "Lead.\n\n$$\na\nb\n$$"},
		{"a plain name and a summary whose later line opens a display formula", "spec.md", formula,
			"Approve spec.md (version 2)? Lead.\n\n$$\na\r\nb\n$$", "Lead.\n\n$$\na\r\nb\n$$"},
		{"a summary that starts with $$ after the name", "spec.md", "$$\r\na\r\nb\n$$",
			"Approve spec.md (version 2)? $$\na\nb\n$$", "$$\na\nb\n$$"},
		{"a name holding a CR LF", "notes\r\nx.md", "Ships it.",
			"Approve notes\r\nx.md (version 2)? Ships it.", "Ships it."},
	} {
		t.Run(row.name, func(t *testing.T) {
			documents := []model.AskApprovalDocument{{ArtifactID: "artifact-1", Name: row.document, Version: 2, RequestedVersion: 2}}
			question, err := ApprovalQuestionText(documents, row.summary)
			if err != nil {
				t.Fatalf("ApprovalQuestionText(%q): %v", row.summary, err)
			}
			if question != row.question {
				t.Fatalf("ApprovalQuestionText(%q) = %q, want %q", row.summary, question, row.question)
			}
			ask := model.Ask{ID: "approval-1", Question: question, Approval: &model.AskApproval{Documents: documents}}
			if read, err := ApprovalAskSummary(ask); err != nil || read != row.read {
				t.Errorf("ApprovalAskSummary of the question %q = %q, %v, want %q", question, read, err, row.read)
			}
		})
	}
	t.Run("a later release's question whose prefix it read", func(t *testing.T) {
		documents := []model.AskApprovalDocument{{ArtifactID: "artifact-1", Name: "notes\r\nx.md", Version: 2, RequestedVersion: 2}}
		later := model.Ask{ID: "approval-2", Question: "Approve notes\nx.md (version 2)? Ships it.", Approval: &model.AskApproval{Documents: documents}}
		if read, err := ApprovalAskSummary(later); err != nil || read != "Ships it." {
			t.Errorf("ApprovalAskSummary of the question %q = %q, %v, want %q", later.Question, read, err, "Ships it.")
		}
	})
}

// A rewording in a transaction no ledger joined is refused and changes nothing. With no ledger
// the update would run at once while the ask.edited event the rewording appends reached no ledger
// to publish it, so the request would read differently and nobody watching it would be told; the
// refusal keeps the row and its event together. A settlement's ledger and the block-id backfill's
// are in the context of the writes they own, so the only context refused here is one with no
// ledger at all.
func TestRewritingAnApprovalAskWithNoLedgerIsRefusedAndRewordsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	ctx := context.Background()
	documents := []model.AskApprovalDocument{{ArtifactID: artifactID, Name: "document.md", Version: 1, RequestedVersion: 1}}
	approval, err := EncodeApproval(&model.AskApproval{Documents: documents})
	if err != nil {
		t.Fatalf("encode the approval: %v", err)
	}
	question := ApprovalQuestion(documents, "The first cut.")
	// The request belongs to the document's issue, as every ask on an issue's document does; the
	// document it asks about is the artifact its approval names.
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
	ask, err := OpenApprovalAsk(ctx, tx, artifactID)
	if err != nil || ask == nil {
		t.Fatalf("read the open approval request = %v, %v", ask, err)
	}
	mover := model.Actor{Kind: "user", ID: "alice"}
	// What a version move would reword the request to: its one document at a second version,
	// with the version its agent last handed to the human unchanged.
	moved := []model.AskApprovalDocument{{ArtifactID: artifactID, Name: "document.md", Version: 2, RequestedVersion: 1}}
	if err := RewriteApprovalAsk(ctx, tx, events.NewBroker(), ask, mover, moved, "The second cut.", testOrigins); !errors.Is(err, errUnjoined) {
		t.Fatalf("rewording an approval request with no ledger = %v, want errUnjoined", err)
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
