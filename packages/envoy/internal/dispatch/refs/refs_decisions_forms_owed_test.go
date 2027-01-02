package refs

import (
	"slices"
	"testing"
)

func TestAnOlderBuildsSettleOfTheFormsQueueIsRelayedAndTheDecisionsDrainRestoresTheEdge(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", "The decisions: dispatch://CORE-2/decisions.")
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("this build's index of the comment wrote the edges %v, want the issue the Decisions page names", edges)
	}
	blocks := blockLinksOf(t, tx, "comment", comment)
	if len(blocks) != 1 {
		t.Fatalf("this build's index of the comment wrote the block edges %v, want one", blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's write")

	editCommentAsABuildThatReadsNoLinkDoes(t, tx, comment)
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
	if after := blockLinksOf(t, tx, "comment", comment); !slices.Equal(after, blocks) {
		t.Fatalf("the drain wrote the block edges %v, want %v", after, blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the drain, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after the drain")
}

func TestACompleteIndexOfASourceOwedInBothDecisionsQueuesClearsBothDebts(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	const body = "The decisions: dispatch://CORE-2/decisions."
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", body)
	blocks := blockLinksOf(t, tx, "comment", comment)
	oweAsOlderBuildsLeaveIt := func() {
		t.Helper()
		editCommentAsABuildThatReadsNoLinkDoes(t, tx, comment)
		execAll(t, tx, []any{comment},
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
		if after := blockLinksOf(t, tx, "comment", comment); !slices.Equal(after, blocks) {
			t.Fatalf("%s wrote the block edges %v, want %v", by, after, blocks)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after %s, want it empty", owed, by)
		}
		requireNoRelayedFormsOwed(t, tx, "after "+by)
	}

	oweAsOlderBuildsLeaveIt()
	writeCommentAsThisBuildDoes(t, tx, comment, body)
	restored("a write of this build")

	oweAsOlderBuildsLeaveIt()
	drainOwedFrom(t, tx, RefsDecisionsFormsSeedOwed, "comment", comment)
	restored("the drain of the bootstrap queue")

	oweAsOlderBuildsLeaveIt()
	drainOwedFrom(t, tx, RefsDecisionsFormsOwed, "comment", comment)
	restored("the drain of the live queue")
}
