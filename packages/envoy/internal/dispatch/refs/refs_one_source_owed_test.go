package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// settleOneSourceAsTheReleaseBeforeDoes runs the release before's two settlement statements: it
// deletes the whole grammar's and the forms row, then clears the Decisions, store forms and result
// forms rows that delete relays. It knows nothing of the one source queue.
func settleOneSourceAsTheReleaseBeforeDoes(t *testing.T, tx pgx.Tx, kind, id string) {
	t.Helper()
	execAll(t, tx, []any{kind, id}, `
		with grammar as (delete from refs_grammar_owed where kind = $1 and id = $2::uuid)
		delete from refs_forms_owed where kind = $1 and id = $2::uuid`, `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = $1 and id = $2::uuid),
		     decisions as (delete from refs_decisions_forms_owed where kind = $1 and id = $2::uuid),
		     store as (delete from refs_store_forms_owed where kind = $1 and id = $2::uuid)
		delete from refs_result_forms_owed where kind = $1 and id = $2::uuid`)
	for _, queue := range []OwedQueue{RefsFormsOwed, RefsDecisionsFormsOwed, RefsDecisionsFormsSeedOwed, RefsStoreFormsOwed, RefsResultFormsOwed} {
		if owed := queuedRows(t, tx, queue); len(owed) != 0 {
			t.Fatalf("%s holds %v after the release before's settle, want it empty", queue.Table(), owed)
		}
	}
}

// The release before edits a comment and indexes it by its own rule: the key the comment writes
// bare in a code span is an edge of the comment and of the block holding it, beside the address it
// writes in prose. Its edit owes the forms queue the comment, and its settle clears every forms
// queue it knows. Only the one source queue keeps the comment owed, through the relay of the
// forms queue's delete (migration 20261221013738). A write of this build and that queue's drain
// each index the comment again by this build's rule (text.Indexed), which deletes the code key's
// edge and its block's, keeps the address's, and leaves every queue empty.
//
// The control takes the relay away, as a database that never ran its migration has it: the
// release before's settle then leaves the comment owed nowhere, so nothing this build runs on its
// own reads it, and the code key's edges stay.
func TestAnOlderBuildsSettleLeavesTheTextOwedInTheOneSourceQueue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		relay bool
	}{
		{"with the relay", true},
		{"control without the relay", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tx := formsOwedFixture(t)
			ctx := context.Background()
			body := "Run `CORE-2` first, then read dispatch://CORE-1."
			comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", body)
			kept := []string{"issue CORE-1"}
			if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, kept) {
				t.Fatalf("this build's index of the comment wrote the edges %v, want %v: a key written bare in code makes none", edges, kept)
			}
			blockKept := func(by string) {
				t.Helper()
				edges := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment)
				if len(edges) != 1 || !slices.ContainsFunc(edges, func(edge string) bool { return edgeTo(edge, "issue CORE-1") }) {
					t.Fatalf("%s left the comment's block edges %v, want the address's alone", by, edges)
				}
			}
			blockKept("this build's write")
			if owed := formsOwed(t, tx); len(owed) != 0 {
				t.Fatalf("the forms queue holds %v after this build's write, want it empty", owed)
			}
			requireNoRelayedFormsOwed(t, tx, "after this build's write")
			if !row.relay {
				execAll(t, tx, nil, `drop trigger refs_forms_owed_one_source_relay on refs_forms_owed`)
			}

			edits := 0
			indexAsTheReleaseBeforeDoes := func() {
				t.Helper()
				edits++
				edited := fmt.Sprintf("%s Edit %d.", body, edits)
				execAll(t, tx, []any{comment, edited}, `update comments set body = $2 where id = $1::uuid`)
				execAll(t, tx, []any{comment},
					`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-2')`,
					`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
					 select comment_id, block_id, node_id, 'issue', 'CORE-2' from comment_blocks
					 where comment_id = $1::uuid and position is not null`)
				if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
					t.Fatalf("the release before's edit owes the forms queue %v, want the comment", owed)
				}
				settleOneSourceAsTheReleaseBeforeDoes(t, tx, "comment", comment)
				want := []string{"comment " + comment}
				if !row.relay {
					want = nil
				}
				if owed := oneSourceOwed(t, tx); !slices.Equal(owed, want) {
					t.Fatalf("the one source queue holds %v after the release before's settle, want %v", owed, want)
				}
				if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-1", "issue CORE-2"}) {
					t.Fatalf("the comment holds the edges %v after the release before indexed it, want the code key's beside the address's", edges)
				}
			}
			restored := func(by string) {
				t.Helper()
				if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, kept) {
					t.Fatalf("%s left the edges %v, want %v", by, edges, kept)
				}
				blockKept(by)
				if owed := formsOwed(t, tx); len(owed) != 0 {
					t.Fatalf("the forms queue holds %v after %s, want it empty", owed, by)
				}
				requireNoRelayedFormsOwed(t, tx, "after "+by)
			}

			if !row.relay {
				indexAsTheReleaseBeforeDoes()
				listed, err := ListOwed(ctx, tx, RefsOneSourceOwed, 10)
				if err != nil || len(listed) != 0 {
					t.Fatalf("the one source queue lists %v (%v) without the relay, want nothing", listed, err)
				}
				if edges := edgesFrom(t, tx, "comment", comment); !slices.Contains(edges, "issue CORE-2") {
					t.Fatalf("without the relay the comment's edges are %v, want the code key's edge kept: nothing owes the comment a re-index", edges)
				}
				return
			}
			writeAsThisBuildDoes := func() {
				t.Helper()
				execAll(t, tx, []any{comment, body}, `update comments set body = $2 where id = $1::uuid`)
				indexItemAsAWriteDoes(t, tx, ItemComment, comment, body, testOrigins, time.Now())
			}

			indexAsTheReleaseBeforeDoes()
			writeAsThisBuildDoes()
			restored("a write of this build")

			indexAsTheReleaseBeforeDoes()
			drainOwedFrom(t, tx, RefsOneSourceOwed, "comment", comment)
			restored("the drain of the one source queue")
		})
	}
}

// edgeTo reports whether a block edge, "<block> <kind> <id>" (blockEdgesOf), points at target,
// "<kind> <id>", whatever its block.
func edgeTo(edge, target string) bool {
	_, to, found := strings.Cut(edge, " ")
	return found && to == target
}

// A removal clears the removed document's rows of both queues of the one source rule
// (ForgetDocument), and its delete from the forms queue, which relays the document into the live
// one while the document's row still stands, comes before the statement that clears it. The rows
// of another document stay.
func TestForgetDocumentClearsTheOneSourceQueues(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	ctx := context.Background()
	removed, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
	other, _ := createReferenceArtifact(t, tx, "CORE-2", "CORE", "other")
	for _, document := range []string{removed, other} {
		execAll(t, tx, []any{document},
			`insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid) on conflict do nothing`,
			`insert into refs_one_source_seed_owed (kind, id) values ('artifact', $1::uuid)`)
	}
	execAll(t, tx, []any{other}, `insert into refs_one_source_owed (kind, id) values ('artifact', $1::uuid)`)
	if owed := oneSourceOwed(t, tx); !slices.Equal(owed, []string{"artifact " + other}) {
		t.Fatalf("the one source queue holds %v before the removal, want the other document alone", owed)
	}

	if err := ForgetDocument(ctx, tx, removed); err != nil {
		t.Fatalf("forget the removed document: %v", err)
	}

	for _, queue := range []OwedQueue{RefsOneSourceOwed, RefsOneSourceSeedOwed} {
		if owed := queuedRows(t, tx, queue); !slices.Equal(owed, []string{"artifact " + other}) {
			t.Fatalf("%s holds %v after the removal, want the other document alone: the removed one's row, relayed by the forms queue's delete or seeded, is left", queue.Table(), owed)
		}
	}
}
