package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const storeFormsRisk = "6f1d2c3b-4a5e-4f60-8172-93a4b5c6d7e8"

func blockLinksOf(t *testing.T, q store.Queryer, fromKind, fromID string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select block_id || ' ' || to_kind || ' ' || to_id from text_links
		where from_kind = $1 and from_id = $2::uuid and block_id <> '' order by 1
	`, fromKind, fromID)
	if err != nil {
		t.Fatalf("read the links of the blocks of %s %s: %v", fromKind, fromID, err)
	}
	links, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the links of the blocks of %s %s: %v", fromKind, fromID, err)
	}
	return links
}

func editCommentAsABuildThatReadsNoLinkDoes(t *testing.T, tx pgx.Tx, comment string) {
	t.Helper()
	execAll(t, tx, []any{comment},
		`update comments set body = body || ' Edited.' where id = $1::uuid`,
		`delete from text_links where from_kind = 'comment' and from_id = $1::uuid`)
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the release before's edit owes the forms queue %v, want the comment", owed)
	}
}

func writeCommentAsThisBuildDoes(t *testing.T, tx pgx.Tx, comment, body string) {
	t.Helper()
	execAll(t, tx, []any{comment, body}, `update comments set body = $2 where id = $1::uuid`)
	indexItemAsAWriteDoes(t, tx, ItemComment, comment, body, testOrigins, time.Now())
}

func settleAsTheReleaseBeforeDoes(t *testing.T, tx pgx.Tx, kind, id string) {
	t.Helper()
	execAll(t, tx, []any{kind, id}, `
		with grammar as (delete from refs_grammar_owed where kind = $1 and id = $2::uuid)
		delete from refs_forms_owed where kind = $1 and id = $2::uuid`, `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = $1 and id = $2::uuid)
		delete from refs_decisions_forms_owed where kind = $1 and id = $2::uuid`)
}

func TestAnOlderBuildsSettleLeavesTheTextOwedInTheStoreFormsQueue(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	body := "The risk: dispatch://risk/" + storeFormsRisk + "."
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", body)
	cited := []string{"risk " + storeFormsRisk}
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, cited) {
		t.Fatalf("this build's index of the comment wrote the edges %v, want %v", edges, cited)
	}
	blocks := blockLinksOf(t, tx, "comment", comment)
	if len(blocks) != 1 {
		t.Fatalf("this build's index of the comment wrote the block edges %v, want one", blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's write, whose own settle relayed the comment")

	indexAsTheReleaseBeforeDoes := func() {
		t.Helper()
		editCommentAsABuildThatReadsNoLinkDoes(t, tx, comment)
		settleAsTheReleaseBeforeDoes(t, tx, "comment", comment)
		if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
			t.Fatalf("the comment holds the edges %v after the release before indexed it, want none", edges)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after the release before settled its row, want it empty", owed)
		}
		if owed := decisionsFormsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the decisions forms queue holds %v after the release before cleared its row, want it empty", owed)
		}
		if owed := storeFormsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
			t.Fatalf("the store forms queue holds %v after the release before indexed the comment, want the comment owed", owed)
		}
	}
	restored := func(by string) {
		t.Helper()
		if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, cited) {
			t.Fatalf("%s wrote the edges %v, want %v", by, edges, cited)
		}
		if after := blockLinksOf(t, tx, "comment", comment); !slices.Equal(after, blocks) {
			t.Fatalf("%s wrote the block edges %v, want %v", by, after, blocks)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after %s, want it empty", owed, by)
		}
		requireNoRelayedFormsOwed(t, tx, "after "+by)
	}

	indexAsTheReleaseBeforeDoes()
	writeCommentAsThisBuildDoes(t, tx, comment, body)
	restored("a write of this build")

	indexAsTheReleaseBeforeDoes()
	drainOwedFrom(t, tx, RefsStoreFormsOwed, "comment", comment)
	restored("the drain of the store forms queue")
}
