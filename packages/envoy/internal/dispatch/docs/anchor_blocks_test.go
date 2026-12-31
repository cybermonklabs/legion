package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackfillAnchorBlocksPinsResolvableLegacyRowsOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")
	if _, err := service.store.Pool.Exec(context.Background(),
		`update comments set anchor = anchor - 'block_id' where id = $1`, commentID); err != nil {
		t.Fatalf("leave the comment with no block id: %v", err)
	}

	first, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks: %v", err)
	}
	if first.Comments != 1 || first.Skipped != 0 {
		t.Fatalf("first backfill = %#v, want the comment updated", first)
	}

	wantBlockID, err := quoteBlock(context.Background(), service, artifactID, "Target passage")
	if err != nil {
		t.Fatalf("resolve target block: %v", err)
	}
	var encoded []byte
	if err := service.store.Pool.QueryRow(context.Background(), "select anchor from comments where id = $1", commentID).Scan(&encoded); err != nil {
		t.Fatalf("load the comment's anchor: %v", err)
	}
	var anchor model.Anchor
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode the comment's anchor: %v", err)
	}
	if anchor.BlockID == nil || *anchor.BlockID != wantBlockID {
		t.Fatalf("the comment's block_id = %v, want %q", anchor.BlockID, wantBlockID)
	}

	second, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("repeat backfill anchor blocks: %v", err)
	}
	if second.Comments != 0 || second.Skipped != 0 {
		t.Fatalf("second backfill = %#v, want idempotent no-op", second)
	}
}

func TestAnAnchorBlockBackfillWaitsForABusyIssueWithNoConnection(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	legacy := insertAnchoredComment(t, service, artifactID, "Target passage")
	if _, err := service.store.Pool.Exec(context.Background(), `update comments set anchor = anchor - 'block_id' where id = $1`, legacy); err != nil {
		t.Fatalf("leave the comment with no block id: %v", err)
	}
	const markless = "00000000-0000-4000-8000-000000000003"
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor, resolved)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Legacy comment', $2::jsonb, true)
	`, markless, fmt.Sprintf(
		`{"artifact_id":%q,"mark_id":"a mark the document never held","version":1,"quote":"Target passage","orphaned":false}`,
		artifactID)); err != nil {
		t.Fatalf("insert a comment whose mark is not in the document: %v", err)
	}

	var report AnchorBlockBackfill
	storetest.RequireWaitWithoutConnection(t, service.store, store.IssueOwner("DOC-1"), "the backfill", func(ctx context.Context) (err error) {
		report, err = service.BackfillAnchorBlocks(ctx)
		return err
	})

	if want := (AnchorBlockBackfill{Comments: 1, Skipped: 1}); report != want {
		t.Errorf("the backfill answered %+v, want %+v", report, want)
	}
	if block := anchorBlockID(t, service, "comments", markless); block != "" {
		t.Errorf("the comment without its mark names the block %q, want none", block)
	}
}

func waitForHeldOwnerLock[T any](t *testing.T, service *Service, owner store.Owner, returned <-chan T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a transaction to wait on %s %s's owner lock", owner.Kind, owner.Key), func() (int, bool) {
		select {
		case result := <-returned:
			t.Fatalf("the call under test returned (%+v) before it waited on %s %s's owner lock", result, owner.Kind, owner.Key)
		default:
		}
		var waiting int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid = ($2::bigint & 4294967295)::oid
				and objid = (pg_catalog.hashtext($1::pg_catalog.text)::bigint & 4294967295)::oid
		`, owner.LockKey(), int64(store.OwnerLockNamespace)).Scan(&waiting); err != nil {
			t.Fatalf("read the waiters on %s %s's owner lock: %v", owner.Kind, owner.Key, err)
		}
		return waiting, waiting > 0
	})
}

func anchorBlockID(t *testing.T, service *Service, table, id string) string {
	t.Helper()
	var block *string
	if err := service.store.Pool.QueryRow(context.Background(),
		"select anchor->>'block_id' from "+table+" where id = $1", id).Scan(&block); err != nil {
		t.Fatalf("read the block id of the %s row %s: %v", table, id, err)
	}
	if block == nil {
		return ""
	}
	return *block
}

func TestTheAnchorBlockBackfillLeavesAnOrphanWithoutABlock(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n\nOther passage.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")
	if _, err := service.store.Pool.Exec(context.Background(),
		`update comments set anchor = anchor - 'block_id' where id = $1`, commentID); err != nil {
		t.Fatalf("leave the comment with no block id: %v", err)
	}

	browserReplaceText(t, service, artifactID, "Introduction, revised.\n\nTarget passage.\n\nOther passage.\n",
		model.Actor{Kind: "user", ID: "alice"})
	settleCurrentGeneration(t, service, artifactID)
	if stored := loadAnchor(t, service, "comments", commentID); !stored.Orphaned {
		t.Fatal("the comment is not orphaned before the backfill, so this is no orphan's row")
	}
	if block := anchorBlockID(t, service, "comments", commentID); block != "" {
		t.Fatalf("the comment names the block %q before the backfill, so the backfill would pass it by", block)
	}

	report, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks: %v", err)
	}
	if report.Comments != 0 || report.Skipped != 1 {
		t.Errorf("the backfill reports %#v, want no row pinned and the orphan skipped", report)
	}
	if block := anchorBlockID(t, service, "comments", commentID); block != "" {
		t.Errorf("the backfill pinned the orphaned comment to %q, want it left with no block", block)
	}
}

func TestTheAnchorBackfillLeavesARepeatUnpinned(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nAlpha beta.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "beta")
	held := blockIDOfText(t, liveTree(t, service, artifactID), "Alpha beta.")

	editLiveTree(t, service, artifactID, splitKeepingOneBlockID("beta"))
	tree := liveTree(t, service, artifactID)
	if holders := blockIDHolders(tree, held); holders != 2 {
		t.Fatalf("%d blocks hold %q after the peer's split, want the two halves a merged edit leaves", holders, held)
	}

	report, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks over the repeat: %v", err)
	}
	if report.Comments != 0 || report.Skipped != 1 {
		t.Errorf("the backfill over the repeat reports %#v, want the one row skipped and none pinned", report)
	}
	if block := anchorBlockID(t, service, "comments", commentID); block != "" {
		t.Errorf("the backfill pinned the row to %q while both halves held %q, want it left unpinned", block, held)
	}

	settleCurrentGeneration(t, service, artifactID)
	repaired := blockIDOfText(t, liveTree(t, service, artifactID), "beta.")
	if repaired == held {
		t.Fatalf("the settlement left the second half under %q, want the repair to give it an id of its own", held)
	}
	if block := anchorBlockID(t, service, "comments", commentID); block != repaired {
		t.Errorf("after the repair the row names the block %q, want the second half's new id %q", block, repaired)
	}

	second, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks after the repair: %v", err)
	}
	if second.Comments != 0 || second.Skipped != 0 {
		t.Errorf("the backfill after the repair reports %#v, want it to pass the pinned row by", second)
	}
}

func splitKeepingOneBlockID(word string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for index, child := range tree.Children {
			cut := -1
			for run, node := range child.Children {
				if node.Type == "text" && strings.Contains(node.Text, word) {
					cut = run
					break
				}
			}
			if cut <= 0 {
				continue
			}
			first := &pmdoc.Node{Type: child.Type, Attrs: child.Attrs, Children: child.Children[:cut]}
			second := &pmdoc.Node{Type: child.Type, Attrs: child.Attrs, Children: child.Children[cut:]}
			if last := first.Children[len(first.Children)-1]; last.Type == "text" {
				last.Text = strings.TrimRight(last.Text, " ")
			}
			tree.Children = slices.Concat(tree.Children[:index], []*pmdoc.Node{first, second}, tree.Children[index+1:])
			return tree
		}
		return tree
	}
}

func blockIDHolders(tree *pmdoc.Node, id string) int {
	holders := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == id {
			holders++
		}
		return true
	})
	return holders
}
