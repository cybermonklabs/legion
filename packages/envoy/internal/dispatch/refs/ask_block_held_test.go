package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func indexOwedAsk(t *testing.T, tx pgx.Tx, askID string) {
	t.Helper()
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"ask " + askID}) {
		t.Fatalf("the forms queue owes %v, want the ask alone", owed)
	}
	drainOwedFrom(t, tx, RefsFormsOwed, "ask", askID)
}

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
	isHeld, err := AskBlockHeld(ctx, tx, held)
	if err != nil {
		t.Fatalf("resolve whether the paragraph holds the ask: %v", err)
	}
	if isHeld {
		t.Fatal("a paragraph carrying the ask's block id holds the ask, want it held by an ask block alone")
	}
}
