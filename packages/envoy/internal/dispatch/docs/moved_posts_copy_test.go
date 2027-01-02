//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopyIsDoneOnlyAfterItsLastBatch runs the copy over the shapes one source row to a batch
// and reads the record's done after each committed batch: false after every one, the last step's
// last included. Once the run has ended the block texts the copy queued still wait and done is
// still false; the release pass then drains them (DrainCopiedBlockTexts) and marks the copy
// (store.MarkMovedPostsCopyDone), and only then is done true. Production change that fails it: a
// last batch that records the copy done as it ends the last step, before the pass's drain.
func TestTheCopyIsDoneOnlyAfterItsLastBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: movedIssue,
		Login:    "alice",
		Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"},
		Role:     "moved-role",
	})
	movedExec(t, database.Pool, `update search_upkeep_state set marking = true, activated_at = now() where id`)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations: %v", err)
	}
	done := func() bool {
		t.Helper()
		var recorded bool
		if err := database.Pool.QueryRow(ctx, `select done from moved_posts_copy`).Scan(&recorded); err != nil {
			t.Fatalf("read the record's done: %v", err)
		}
		return recorded
	}
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err == nil || done() {
		t.Errorf("a copy that has not run is marked done (%v)", err)
	}
	steps := store.MovedPostsCopyStepNames()
	var batches int
	var last store.MovedPostsCopyStep
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows: 1,
		Hooks: store.MovedPostsCopyHooks{
			AfterBatch: func(_ context.Context, step store.MovedPostsCopyStep, _, _ int) error {
				batches++
				last = step
				if done() {
					t.Errorf("after batch %d of the run, of step %s, the copy reads done, want not done before the pass marks it", batches, step)
				}
				return nil
			},
		},
	}); err != nil {
		t.Fatalf("run the copy one source row to a batch: %v", err)
	}
	if last != steps[len(steps)-1] {
		t.Errorf("the run's last batch was of step %s, want the last step %s", last, steps[len(steps)-1])
	}
	var queued int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comment_block_texts_owed`).Scan(&queued); err != nil {
		t.Fatalf("read the block texts the copy queued: %v", err)
	}
	if queued == 0 {
		t.Error("the copy queued no block text, so nothing shows the drain runs before the copy is done")
	}
	if done() {
		t.Error("after the run's last batch the copy reads done, want not done before the pass's drain")
	}
	if _, err := DrainCopiedBlockTexts(ctx, database.Pool); err != nil {
		t.Fatalf("drain the block texts the copy queued: %v", err)
	}
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err != nil {
		t.Fatalf("mark the copy done: %v", err)
	}
	if !done() {
		t.Error("after the pass's drain and mark the copy reads not done")
	}
}
