//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
		AfterBatch: func(_ context.Context, step store.MovedPostsCopyStep, _, _ int) error {
			batches++
			last = step
			if done() {
				t.Errorf("after batch %d of the run, of step %s, the copy reads done, want not done before the pass marks it", batches, step)
			}
			return nil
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

// TestACopiedMessageKeepsTheBlocksItWasStoredWith copies an old message whose stored blocks another
// reader made, and indexes its comment again: the comment holds the message's blocks, with their ids,
// though this build divides the text otherwise.
func TestACopiedMessageKeepsTheBlocksItWasStoredWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	post := movedID(91)
	const lead, last = "See #q1:\n| a |\n|---|\n| 1 |", "Done."
	writeIndexedBaseMessage(t, database, post, lead+"\n\n"+last)
	movedExec(t, database.Pool, `delete from message_blocks where message_id = $1 and block_id = 'b3'`, post)
	for id, text := range map[string]string{"b1": lead, "b2": last} {
		movedExec(t, database.Pool, `
			update message_blocks set type = 'text', text_sha256 = encode(sha256(convert_to($3, 'UTF8')), 'hex')
			where message_id = $1 and block_id = $2`, post, id, text)
	}
	blocks := func(kind string) string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select block_id || ' ' || type || ' ' || text_sha256 from `+kind+`_blocks
			where `+kind+`_id = $1 and position is not null order by position`, post)
		if err != nil {
			t.Fatalf("read the blocks of the %s: %v", kind, err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the blocks of the %s: %v", kind, err)
		}
		return strings.Join(held, ", ")
	}
	want := blocks("message")
	migrateMovedPosts(t, database)
	if got := blocks("comment"); got != want {
		t.Errorf("the copy's blocks = %q, want the message's, %q", got, want)
	}
	var texts []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(text order by block_id) from comment_block_texts where comment_id = $1`, post).Scan(&texts); err != nil {
		t.Fatalf("read the recorded texts of the copy's blocks: %v", err)
	}
	if !slices.Equal(texts, []string{lead, last}) {
		t.Errorf("the recorded texts of the copy's blocks = %q, want %q", texts, []string{lead, last})
	}
	if indexed, err := refs.ReindexScopeSource(ctx, database.Pool, database.Pool.Begin, nil, "comment", post, testOrigins, refs.ScopeChange{WholeBecause: "a test"}); err != nil || !indexed {
		t.Fatalf("index the copy again = %v (%v), want it indexed", indexed, err)
	}
	if got := blocks("comment"); got != want {
		t.Errorf("the copy's blocks after another index = %q, want the message's, %q", got, want)
	}
}
