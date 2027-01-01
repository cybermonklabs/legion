package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASettlementPinsAnUnpinnedCommentAndClearsItsOrphanMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")
	if _, err := service.store.Pool.Exec(context.Background(),
		`update comments set anchor = anchor - 'block_id' || '{"orphaned": true}' where id = $1`, commentID); err != nil {
		t.Fatalf("leave the comment orphaned with no block id: %v", err)
	}
	want, err := quoteBlock(context.Background(), service, artifactID, "Target passage")
	if err != nil {
		t.Fatalf("resolve the comment's block: %v", err)
	}

	editLiveTree(t, service, artifactID, replaceRun("Introduction.", "Intro."))
	settleCurrentGeneration(t, service, artifactID)

	if block := anchorBlockID(t, service, "comments", commentID); block != want {
		t.Errorf("after the settlement the comment names the block %q, want %q, the block of its mark", block, want)
	}
	if loadCommentAnchor(t, service, commentID).Orphaned {
		t.Error("after the settlement the comment is still orphaned, though its mark is in the document")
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
