package refs

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnOlderBuildsSettleOfTheFormsQueueIsRelayedAndTheDecisionsDrainRestoresTheEdge(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", "The decisions: dispatch://CORE-2/decisions.")
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("this build's index of the comment wrote the edges %v, want the issue the Decisions page names", edges)
	}
	blocks := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment)
	if len(blocks) != 1 {
		t.Fatalf("this build's index of the comment wrote the block edges %v, want one", blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's write")

	execAsTheReleaseBefore(t, tx, []any{comment},
		`delete from refs where from_kind = 'comment' and from_id = $1`,
		`delete from comment_block_refs where comment_id = $1::uuid`)
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the release before's deletes owe the forms queue %v, want the comment", owed)
	}
	execAll(t, tx, []any{comment}, `
		with grammar as (delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`)

	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the release before settled its row, want it empty", owed)
	}
	if owed := decisionsFormsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the decisions forms queue holds %v after that settle, want the comment owed", owed)
	}
	if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
		t.Fatalf("the comment holds the edges %v after the release before indexed it, want none", edges)
	}

	drainOwedFrom(t, tx, RefsDecisionsFormsOwed, "comment", comment)

	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("the drain wrote the edges %v, want the issue the Decisions page names", edges)
	}
	if after := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); !slices.Equal(after, blocks) {
		t.Fatalf("the drain wrote the block edges %v, want %v", after, blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the drain, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after the drain")
}

func TestAnOlderBuildsInsertOfTheRetiredDocumentsEdgeIsOwedWithNothingDeleted(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", "See CORE-2 and https://dispatch.example/issues/CORE-2/decisions.")
	edges := edgesFrom(t, tx, "comment", comment)
	if !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("this build's index of the comment wrote the edges %v, want the issue alone", edges)
	}
	blocks := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment)
	if len(blocks) != 1 {
		t.Fatalf("this build's index of the comment wrote the block edges %v, want one", blocks)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's write")
	blockID, _, _ := strings.Cut(blocks[0], " ")

	execAsTheReleaseBefore(t, tx, []any{comment, blockID, "comment/" + comment + "#" + blockID},
		`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		 values ($1::uuid, $2, $3, 'artifact', 'CORE-2/decisions-md')`)
	execAsTheReleaseBefore(t, tx, []any{comment},
		`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'artifact', 'CORE-2/decisions-md')`,
		`delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`)

	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after an index that deleted nothing, want it empty", owed)
	}
	if owed := decisionsFormsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the decisions forms queue holds %v after the insert of the retired document's edge, want the comment owed", owed)
	}
	if held := edgesFrom(t, tx, "comment", comment); !slices.Equal(held, []string{"artifact CORE-2/decisions-md", "issue CORE-2"}) {
		t.Fatalf("the comment holds the edges %v after the release before indexed it, want the issue's and the retired document's", held)
	}

	drainOwedFrom(t, tx, RefsDecisionsFormsOwed, "comment", comment)

	if after := edgesFrom(t, tx, "comment", comment); !slices.Equal(after, edges) {
		t.Fatalf("the drain left the edges %v, want %v: the retired document's edge is not one this build writes for the link", after, edges)
	}
	if after := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); !slices.Equal(after, blocks) {
		t.Fatalf("the drain left the block edges %v, want %v", after, blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the drain, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after the drain, whose own delete of the edge owed the forms queue and whose settle relayed it")
}

func TestACompleteIndexOfASourceOwedInBothDecisionsQueuesClearsBothDebts(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	const body = "The decisions: dispatch://CORE-2/decisions."
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", body)
	blocks := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment)
	oweAsOlderBuildsLeaveIt := func() {
		t.Helper()
		execAsTheReleaseBefore(t, tx, []any{comment},
			`delete from refs where from_kind = 'comment' and from_id = $1`,
			`delete from comment_block_refs where comment_id = $1::uuid`,
			`insert into refs_decisions_forms_owed (kind, id) values ('comment', $1::uuid) on conflict do nothing`,
			`insert into refs_decisions_forms_seed_owed (kind, id) values ('comment', $1::uuid) on conflict do nothing`)
		if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
			t.Fatalf("the comment holds %v after an index that does not read the page, want none", edges)
		}
	}
	restored := func(by string) {
		t.Helper()
		if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-2"}) {
			t.Fatalf("%s wrote the edges %v, want the issue the Decisions page names", by, edges)
		}
		if after := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); !slices.Equal(after, blocks) {
			t.Fatalf("%s wrote the block edges %v, want %v", by, after, blocks)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after %s, want it empty", owed, by)
		}
		requireNoRelayedFormsOwed(t, tx, "after "+by)
	}

	oweAsOlderBuildsLeaveIt()
	indexItemAsAWriteDoes(t, tx, ItemComment, comment, body, testOrigins, time.Now())
	restored("a write of this build")

	oweAsOlderBuildsLeaveIt()
	drainOwedFrom(t, tx, RefsDecisionsFormsSeedOwed, "comment", comment)
	restored("the drain of the bootstrap queue")

	oweAsOlderBuildsLeaveIt()
	drainOwedFrom(t, tx, RefsDecisionsFormsOwed, "comment", comment)
	restored("the drain of the live queue")
}
