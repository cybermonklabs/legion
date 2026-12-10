package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// A queued restore is still closed in storage. Merge it with ordinary open candidates before
// choosing the newest row, but keep document membership, kind and the caller's RLS on both sets.
func TestOpenApprovalAskAmongMergesOnlyVisibleMatchingRestores(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := createDocument(t, database, "# Target")
	other := createDocument(t, database, "# Other")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('HIDDEN-1', 'HIDDEN', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("create the hidden approval owner: %v", err)
	}
	const (
		openID       = "00000000-0000-4000-8000-000000000001"
		olderID      = "00000000-0000-4000-8000-000000000002"
		newerID      = "00000000-0000-4000-8000-000000000003"
		tiedID       = "00000000-0000-4000-8000-000000000004"
		unrelatedID  = "00000000-0000-4000-8000-000000000005"
		hiddenOpen   = "00000000-0000-4000-8000-000000000006"
		hiddenClosed = "00000000-0000-4000-8000-000000000007"
		unqueuedID   = "00000000-0000-4000-8000-000000000008"
	)
	for _, row := range []struct {
		id, owner, document, state string
		hour                       int
	}{
		{openID, "DOC-1", document, "open", 2},
		{olderID, "DOC-1", document, "resolved", 1},
		{newerID, "DOC-1", document, "resolved", 3},
		{tiedID, "DOC-1", document, "resolved", 3},
		{unrelatedID, "DOC-1", other, "resolved", 4},
		{hiddenOpen, "HIDDEN-1", document, "open", 5},
		{hiddenClosed, "HIDDEN-1", document, "resolved", 6},
		{unqueuedID, "DOC-1", document, "resolved", 7},
	} {
		approval, err := EncodeApproval(&model.AskApproval{Documents: []model.AskApprovalDocument{
			{ArtifactID: row.document, Name: "document.md", Version: 1, RequestedVersion: 1},
		}})
		if err != nil {
			t.Fatalf("encode the approval: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into asks (id, issue_key, author, question, kind, approval, state, answer, resolution, created_at)
			values ($1, $2, '{"kind":"session","id":"planner"}', 'Approve document.md?', 'approval', $3, $4,
			        case when $4 = 'open' then null else '{"text":"old"}'::jsonb end,
			        case when $4 = 'open' then null else '{"kind":"withdrawn","reason":"closed","actor":{"kind":"user","id":"alice"},"at":"2026-01-01T00:00:00Z"}'::jsonb end,
			        '2026-01-01T00:00:00Z'::timestamptz + $5 * interval '1 hour')
		`, row.id, row.owner, approval, row.state, row.hour); err != nil {
			t.Fatalf("insert approval %s: %v", row.id, err)
		}
	}
	tx, err := storetest.Request(t, database).Pool.Begin(store.WithViewer(ctx, model.Viewer{Sees: []string{"DOC"}, AnyPrivate: true}))
	if err != nil {
		t.Fatalf("begin the approval request transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, test := range []struct {
		name     string
		restored []string
		want     string
	}{
		{"ordinary open", nil, openID},
		{"open newer than restore", []string{olderID, unrelatedID, hiddenClosed}, openID},
		{"restore newer than open", []string{newerID, unrelatedID, hiddenClosed}, newerID},
		{"id breaks creation tie", []string{newerID, tiedID, unrelatedID, hiddenClosed}, tiedID},
	} {
		t.Run(test.name, func(t *testing.T) {
			ask, err := openApprovalAskAmong(ctx, tx, []string{document}, test.restored)
			if err != nil || ask == nil {
				t.Fatalf("read the newest approval: %v, %v", ask, err)
			}
			if ask.ID != test.want || ask.State != "open" || ask.Answer != nil || ask.Resolution != nil ||
				ask.Author != (model.Actor{Kind: "session", ID: "planner"}) {
				t.Fatalf("newest approval = %+v, want %s projected open with its author unchanged", ask, test.want)
			}
		})
	}
	if ask, err := openApprovalAskAmong(ctx, tx, []string{"00000000-0000-4000-8000-000000000099"}, []string{newerID, unrelatedID, hiddenClosed}); err != nil || ask != nil {
		t.Fatalf("unmatched document = %v, %v, want nil, nil", ask, err)
	}
	var state string
	if err := tx.QueryRow(ctx, `select state from asks where id = $1`, newerID).Scan(&state); err != nil || state != "resolved" {
		t.Fatalf("queued restore in storage = %q, %v, want still resolved", state, err)
	}
}
