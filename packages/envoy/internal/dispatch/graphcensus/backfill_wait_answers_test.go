//go:build testhooks

package graphcensus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestABackfillStoppedAtABusyIssueKeepsTheRowsOfAFreeOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPreStoreDocument(t, database, "free")
	if _, err := database.Pool.Exec(t.Context(), `
		with issue as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V') returning key
		), document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select key, 'CORE', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}' from issue returning id, ref_key
		)
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select id, 'busy', ref_key || '#busy', 'paragraph', '', 'Block busy.', 1, now() from document
	`); err != nil {
		t.Fatalf("write the document of the busy issue: %v", err)
	}
	limits := database.Pool.TurnLimits()
	limits.GiveWay, limits.Round = 0, 100*time.Millisecond
	database.Pool.SetTurnLimitsForTest(limits)
	holder, err := database.Pool.BeginInTurn(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner("CORE-2"))
	})
	if err != nil {
		t.Fatalf("hold the busy issue: %v", err)
	}
	defer holder.Rollback(context.Background())
	stored := func() (named int) {
		if err := database.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from document_blocks where node_kind is not null`).Scan(&named); err != nil {
			t.Fatalf("count the blocks that name their node: %v", err)
		}
		return named
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		_, err := backfillBlocks(ctx, database, refs.BlockIndexMarkingRule)
		ended <- err
	}()
	testwait.UntilBeforeAnswer(t, "the block of the free issue to name its node", "the backfill", ended, func() (int, bool) {
		named := stored()
		return named, named == 1
	})
	stop()
	err = testwait.Receive(t, "the backfill to end once it is stopped", ended)
	if named := stored(); !errors.Is(err, context.Canceled) || named != 1 {
		t.Errorf("the backfill stopped at the busy issue ended with %v and %d blocks name their node, want %v and the free issue's 1", err, named, context.Canceled)
	}
}
