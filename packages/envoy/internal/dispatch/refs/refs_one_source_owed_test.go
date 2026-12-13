package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// oneSourceOwed is every row of the one-source queue as "kind id", in kind then id order.
func oneSourceOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select kind || ' ' || id::text from refs_one_source_owed order by kind, id
	`)
	if err != nil {
		t.Fatalf("read refs_one_source_owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan refs_one_source_owed: %v", err)
	}
	return owed
}

// assertNothingOwed holds both queues empty, which is what a write of this build leaves: its
// settle runs after every insert and every delete its index of the source's whole text made.
func assertNothingOwed(t *testing.T, q store.Queryer, after string) {
	t.Helper()
	if owed := oneSourceOwed(t, q); len(owed) != 0 {
		t.Fatalf("the one-source queue holds %v after %s, want it empty", owed, after)
	}
	if owed := formsOwed(t, q); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after %s, want it empty", owed, after)
	}
}

// Every write path of this build leaves its source settled in the one-source queue as it leaves
// it settled in the forms queue: the source's own trigger owes it on the write, each insert its
// index makes into refs and into a block table owes it again (migrations
// 20261203001005-20261203001009), and the settle, queued after all of them, deletes the row. A
// document version that leaves its blocks to the block index settles neither queue, and the
// document stays owed until this build's own index of its blocks and its references.
func TestAWriteLeavesNothingOwedInTheOneSourceQueue(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ctx := context.Background()
	insertSecondIssue(t, tx)

	// A comment: its own insert owes it, and the write that indexes its whole text settles it.
	// The key in a code span is held by no index, so the comment's one edge is the key its prose
	// writes.
	comment := createReferenceComment(t, tx, "CORE-1")
	if owed := oneSourceOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the comment's own write owes %v, want the comment alone", owed)
	}
	write := func(body string) {
		t.Helper()
		indexItemAsAWriteDoes(t, tx, ItemComment, comment, body, testOrigins, time.Now())
	}
	write("Blocked on CORE-2, where " + "`CORE-2`" + " is shown, not written.")
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("the comment's edges are %v, want the one its prose writes", edges)
	}
	assertNothingOwed(t, tx, "the comment's write indexed its own text")

	// An edit: the edit owes the comment again, and its index settles it again, the delete of
	// the edge its new text drops included.
	write("Nothing cited now.")
	if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
		t.Fatalf("the comment's edges are %v after an edit that cites nothing, want none", edges)
	}
	assertNothingOwed(t, tx, "an edit that dropped an edge")

	// An ask, written question first: its parts' index is the write's last statement, so it
	// settles after the question's references and the parts' own.
	ask := insertAsk(t, tx, "CORE-1", "Is CORE-2 right?", model.AskOption{Label: "Yes"})
	if owed := oneSourceOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask.ID}) {
		t.Fatalf("the ask's own write owes %v, want the ask alone", owed)
	}
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, time.Now(), true)
	assertNothingOwed(t, tx, "the ask's first write")

	// An answer: the one row write its transition makes owes the ask, and the parts' index,
	// which reconciles the question after them, settles it.
	writeAskAnswer(t, tx, &ask, "bob", []string{"Yes"}, "See CORE-2.")
	if owed := oneSourceOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask.ID}) {
		t.Fatalf("the answer's row write owes %v, want the ask", owed)
	}
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, ask.Answer.At, false)
	assertNothingOwed(t, tx, "this build's answer")

	// A document version with its rendering: its blocks are indexed, then its references, and
	// the settle follows both.
	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	indexDocumentVersion(t, tx, document, 1, []part{{"b1", "paragraph", "Blocked on CORE-2."}})
	assertNothingOwed(t, tx, "a version indexed with its rendering")

	// A version with no rendering to cut its blocks from indexes its references alone and leaves
	// its blocks to the block index (docs' indexUnrenderedVersion), so it settles neither queue:
	// the document stays owed, by its version's own trigger, until this build indexes its blocks
	// and its references together, as the block index does.
	markdown, blocks := documentOf([]part{{"b1", "paragraph", "Blocked on CORE-2 still."}})
	versionAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 2, $2, $3)
	`, document, markdown, versionAt); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	located := NewReader(ctx, tx, model.Actor{}, "artifact", document, testOrigins).Mentions(markdown)
	replaceDocumentVersion(t, tx, document, 2, versionAt, located, nil, false)
	if owed := oneSourceOwed(t, tx); !slices.Equal(owed, []string{"artifact " + document}) {
		t.Fatalf("the one-source queue holds %v after a version that left its blocks to the block index, want the document owed", owed)
	}
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"artifact " + document}) {
		t.Fatalf("the forms queue holds %v after that version, want the document owed", owed)
	}

	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, document, 2, versionAt, markdown, blocks, located, nil, testOrigins, TypedFacts{}); err != nil {
		t.Fatalf("index the blocks of version 2 as the block index does: %v", err)
	}
	replaceDocumentVersion(t, tx, document, 2, versionAt, located, MentionExcerpts(markdown, blocks, located, testOrigins), true)
	assertNothingOwed(t, tx, "this build's block index of the document")
}
