//go:build testhooks

// refs_one_source_converge_test.go holds the convergence test of the one source rule (INFRA-7366
// R2) that builds and runs on both sides of its release. It reads and writes only what the release
// before has too: the edge tables, the forms queues that release drains, the texts' own tables,
// rebuild-refs (refs.RebuildAll), the block-index reconciliation, and the forms duty as
// cmd/dispatch's main starts it (Service.RunRefsFormsReconciliation). So the same file runs
// against the release before, where it fails on the edges it reads, and against this one, where
// it passes. The tests of this release's own queues - its seed, its relay and its drain, each with
// a control that takes it away - are in refs_one_source_drain_test.go.
package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// oneSourceMarkdown is a document holding an ask block whose question names CORE-2, a paragraph
// that writes the key CORE-3 bare in a code span, and a fenced block that writes the address of
// CORE-4.
const oneSourceMarkdown = "Context for the decision.\n\n" +
	":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Which way for CORE-2?\n" +
	":::\n\n" +
	"Run `CORE-3` first.\n\n" +
	"```text\ndispatch://CORE-4\n```\n"

// oneSourceTexts are the ids of the texts the one source rule's convergence tests store: the
// document of oneSourceMarkdown (notes), the ask its block holds, a comment that writes CORE-3 bare
// in a code span and the address of CORE-4 in a fenced block, a comment that writes CORE-4 bare in
// prose and no code at all (plain), and an issue message that writes CORE-3 bare in a code span.
type oneSourceTexts struct{ notes, ask, comment, plain, message string }

// citingRows is each row, as "<table> <source>", that cites the issue key: the refs rows of every
// source, and the block edges of a document, a comment, an ask and a message.
func citingRows(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'refs ' || from_kind || ' ' || from_id from refs where to_kind = 'issue' and to_id = $1
		union all
		select 'block_refs ' || artifact_id::text from block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'comment_block_refs ' || comment_id::text from comment_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'ask_block_refs ' || ask_id::text from ask_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'message_block_refs ' || message_id::text from message_block_refs where to_kind = 'issue' and to_id = $1
		order by 1
	`, key)
	if err != nil {
		t.Fatalf("read the rows citing %s: %v", key, err)
	}
	defer rows.Close()
	var citing []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan a row citing %s: %v", key, err)
		}
		citing = append(citing, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows citing %s: %v", key, err)
	}
	return citing
}

// citingEdges is citingRows of each key the stored texts and the message cite, every row as
// "<key> <table> <source>", sorted: CORE-2, which the block ask's question names; CORE-3, which
// every text writes bare in a code span; and CORE-4, whose address a fence holds and which the
// plain comment writes in prose.
func citingEdges(t *testing.T, database *store.Store) []string {
	t.Helper()
	var edges []string
	for _, key := range []string{"CORE-2", "CORE-3", "CORE-4"} {
		for _, row := range citingRows(t, database, key) {
			edges = append(edges, key+" "+row)
		}
	}
	slices.Sort(edges)
	return edges
}

// oneSourceEdges is every edge of oneSourceTexts, by the rule that writes it, each as citingEdges
// writes it. head is what the one source rule writes: the document's edge to CORE-2 and its ask
// block's, the document's edge to CORE-4 and its fence's, the comment's edge to CORE-4 and its
// fence's, and the plain comment's edge to CORE-4 and its paragraph's. The others are what the rule
// before writes beside them: the block ask's own edge to CORE-2 and its question part's (ask), the
// edge of the key written bare in a code span in the document's paragraph and in the comment, with
// each one's block edge (code), and the same of the message (message). Sixteen edges in all, of
// which the one source rule keeps eight.
type oneSourceEdges struct{ head, ask, code, message []string }
