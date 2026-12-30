package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackfillAnchorBlocksPinsResolvableLegacyRowsOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")

	first, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks: %v", err)
	}
	if first.Comments != 1 || first.Skipped != 0 {
		t.Fatalf("first backfill = %#v, want the comment updated", first)
	}

	wantBlockID, err := service.BlockForQuote(context.Background(), artifactID, "Target passage")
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
	insertAnchoredComment(t, service, artifactID, "Target passage")

	var report AnchorBlockBackfill
	storetest.RequireWaitWithoutConnection(t, service.store, store.IssueOwner("DOC-1"), "the backfill", func(ctx context.Context) (err error) {
		report, err = service.BackfillAnchorBlocks(ctx)
		return err
	})

	if want := (AnchorBlockBackfill{Comments: 1}); report != want {
		t.Errorf("the backfill answered %+v, want %+v", report, want)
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

func TestBlockForQuoteLeavesTopLevelCrossBlockAnchorsUnpinned(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "One.\n\nTwo.\n")

	blockID, err := service.BlockForQuote(context.Background(), artifactID, "One. Two.")
	if err != nil {
		t.Fatalf("resolve cross-block quote: %v", err)
	}
	if blockID != "" {
		t.Fatalf("cross-block quote block_id = %q, want empty", blockID)
	}
}
