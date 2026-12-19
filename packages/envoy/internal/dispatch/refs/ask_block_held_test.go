package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// indexOwedAsk drains the ask's row of the forms queue as the forms duty does (ReindexOwed),
// requiring that the queue owes the ask and nothing else.
func indexOwedAsk(t *testing.T, tx pgx.Tx, askID string) {
	t.Helper()
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"ask " + askID}) {
		t.Fatalf("the forms queue owes %v, want the ask alone", owed)
	}
	drainOwedFrom(t, tx, RefsFormsOwed, "ask", askID)
}

// The document's block index decides whether a block holds an ask (AskBlockHeld): an ask whose
// block the index holds writes no edge for its question, the document's index owning it, and one
// whose block the index dropped writes its question's edge again. A change of the index owes the
// ask a new index (migration 20261219031708): the delete of the block's row owes it, and so does
// the insert that puts the row back, and the forms drain then writes the edges the rule gives. The
// ask's row keeps its block_id throughout; only the index moves. The rebuild's read of the ask's
// text (sourceRead) reads the same rule.
//
// The control takes the trigger away: the block's row goes and nothing owes the ask, so it keeps
// writing no edge for a question no document holds any more, which is the mention with no source
// the rule exists to prevent.
func TestTheDocumentsBlockIndexDecidesWhetherABlockHoldsTheAsk(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		trigger bool
	}{
		{"with the trigger", true},
		{"control without the trigger", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tx := formsOwedFixture(t)
			ctx := context.Background()
			document, refKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
			var ask string
			if err := tx.QueryRow(ctx, `
				insert into asks (issue_key, author, question, block_id, block_artifact_id)
				values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-2?', 'q1', $1)
				returning id::text`, document).Scan(&ask); err != nil {
				t.Fatalf("write the block ask: %v", err)
			}
			if !row.trigger {
				execAll(t, tx, nil,
					`drop trigger document_blocks_asks_refs_forms_added on document_blocks`,
					`drop trigger document_blocks_asks_refs_forms_gone on document_blocks`)
			}
			holdBlock := func() {
				t.Helper()
				execAll(t, tx, []any{document, refKey + "#q1"}, `
					insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
					values ($1::uuid, 'q1', $2, 'ask', '', 'Which way for CORE-2?', 1, now())`)
			}
			holdBlock()
			settleFormsQueue(t, tx)
			execAll(t, tx, []any{ask}, `insert into refs_forms_owed (kind, id) values ('ask', $1::uuid)`)
			indexOwedAsk(t, tx, ask)
			if edges := edgesFrom(t, tx, "ask", ask); len(edges) != 0 {
				t.Fatalf("the ask whose block its document holds writes the edges %v, want none", edges)
			}
			read, err := sourceRead("ask", ask)
			if err != nil {
				t.Fatal(err)
			}
			readText := func() string {
				t.Helper()
				var text string
				if err := tx.QueryRow(ctx, read, ask).Scan(&text, nil, nil); err != nil {
					t.Fatalf("read the ask's text as the rebuild does: %v", err)
				}
				return text
			}
			if text := readText(); text != "" {
				t.Fatalf("the rebuild reads %q of the ask whose block its document holds, want nothing", text)
			}

			execAll(t, tx, []any{document}, `delete from document_blocks where artifact_id = $1::uuid and block_id = 'q1'`)
			if text := readText(); text != "Which way for CORE-2?" {
				t.Fatalf("the rebuild reads %q of the ask whose block left, want its question", text)
			}
			if !row.trigger {
				if owed := formsOwed(t, tx); len(owed) != 0 {
					t.Fatalf("without the trigger the forms queue owes %v, want nothing", owed)
				}
				if edges := edgesFrom(t, tx, "ask", ask); len(edges) != 0 {
					t.Fatalf("without the trigger the ask writes %v, want it left writing none", edges)
				}
				return
			}
			indexOwedAsk(t, tx, ask)
			if edges := edgesFrom(t, tx, "ask", ask); !slices.Equal(edges, []string{"issue CORE-2"}) {
				t.Fatalf("the ask whose block left writes the edges %v, want its question's edge to CORE-2", edges)
			}

			holdBlock()
			indexOwedAsk(t, tx, ask)
			if edges := edgesFrom(t, tx, "ask", ask); len(edges) != 0 {
				t.Fatalf("the ask whose block came back writes the edges %v, want none again", edges)
			}
		})
	}
}

// A block of another type carrying the ask's block id does not hold the ask: the rule reads the
// index for an ask block (AskBlockType), in Go (ResolveAskBlockHeld), in SQL (askBlockHeldSQL)
// and in the trigger (migration 20261219031708), so the ask writes its question's edge while its
// own block is gone, whatever block took its id, and the trigger owes the ask nothing for that
// block's write. The control is the rule that reads the index by id alone: it leaves the ask
// writing no edge for a question no ask block holds.
func TestABlockOfAnotherTypeWithTheAsksBlockIDDoesNotHoldIt(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	ctx := context.Background()
	document, refKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
	var ask string
	if err := tx.QueryRow(ctx, `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-2?', 'q1', $1)
		returning id::text`, document).Scan(&ask); err != nil {
		t.Fatalf("write the block ask: %v", err)
	}
	settleFormsQueue(t, tx)
	// A paragraph of the same document carrying the ask's block id, which no writer of this
	// build makes: the index records a block's type with its row, and only an ask block's holds
	// an ask's question.
	execAll(t, tx, []any{document, refKey + "#q1"}, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'q1', $2, 'paragraph', '', 'Which way for CORE-2?', 1, now())`)
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the paragraph's write owes the forms queue %v, want nothing: it holds no ask's question", owed)
	}

	execAll(t, tx, []any{ask}, `insert into refs_forms_owed (kind, id) values ('ask', $1::uuid)`)
	indexOwedAsk(t, tx, ask)

	if edges := edgesFrom(t, tx, "ask", ask); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("the ask whose id a paragraph carries writes the edges %v, want its question's edge to CORE-2", edges)
	}
	read, err := sourceRead("ask", ask)
	if err != nil {
		t.Fatal(err)
	}
	var body string
	if err := tx.QueryRow(ctx, read, ask).Scan(&body, nil, nil); err != nil {
		t.Fatalf("read the ask's text as the rebuild does: %v", err)
	}
	if body != "Which way for CORE-2?" {
		t.Fatalf("the rebuild reads %q of the ask whose id a paragraph carries, want its question", body)
	}
	block := "q1"
	held := model.Ask{ID: ask, BlockID: &block, BlockArtifactID: &document}
	if err := ResolveAskBlockHeld(ctx, tx, &held); err != nil {
		t.Fatalf("resolve whether the paragraph holds the ask: %v", err)
	}
	if AskBlockHeld(held) {
		t.Fatal("a paragraph carrying the ask's block id holds the ask, want it held by an ask block alone")
	}
}
