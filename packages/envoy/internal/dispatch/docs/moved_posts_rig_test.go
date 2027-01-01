//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const movedIssue = "MOVED-1"

const twoSections = "# One\n\nThe first section.\n\n# Two\n\nThe second section."

func openMovedPosts(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	movedExec(t, database, `
		insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`)
	return database
}

func movedExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func movedID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func writeMovedPost(t *testing.T, database *store.Store, id, issue, body string) {
	t.Helper()
	movedExec(t, database, `
		insert into comments (id, issue_key, author, body, moved) values ($1, $2, '{"kind":"user","id":"alice"}', $3, true)`,
		id, issue, body)
	indexMovedPost(t, database, id)
	movedExec(t, database, `update comment_block_state set windows_owed_at = null where comment_id = $1`, id)
}

func indexMovedPost(t *testing.T, database *store.Store, id string) {
	t.Helper()
	post := refs.OwedItemBlock{Kind: refs.ItemComment, ID: id}
	if indexed, err := refs.IndexOwedItemBlocks(context.Background(), database.Pool.Begin, post, testOrigins); err != nil || !indexed {
		t.Fatalf("index the moved post %s: indexed %t, %v", id, indexed, err)
	}
}

func inMovedTransaction(t *testing.T, database *store.Store, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write of a moved post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(ctx, tx); err != nil {
		t.Fatalf("write a moved post: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit a write of a moved post: %v", err)
	}
}

type postWindow struct {
	Suffix, Text string
	Embedded     bool
}

func postWindowsOf(t *testing.T, database *store.Store, id string) []postWindow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select split_part(id, '#', 2), text_snapshot, embedding is not null and embedded_hash is not distinct from content_hash
		from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1
		order by id`, id)
	if err != nil {
		t.Fatalf("read the windows of %s: %v", id, err)
	}
	windows, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (postWindow, error) {
		var window postWindow
		err := row.Scan(&window.Suffix, &window.Text, &window.Embedded)
		return window, err
	})
	if err != nil {
		t.Fatalf("read the windows of %s: %v", id, err)
	}
	return windows
}

func queueCommittedTexts(t *testing.T, database *store.Store) {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the search upkeep to stop", done)
	}()
	testwait.Eventually(t, "the search upkeep to queue the committed texts", func() bool {
		var applied bool
		if err := database.Pool.QueryRow(ctx, `
			select activated_at is not null and not exists (select from search_upkeep_marks where source = any($1))
			from search_upkeep_state where id`, upkeep.OwnSources).Scan(&applied); err != nil {
			t.Fatalf("read whether the search upkeep applied its marks: %v", err)
		}
		return applied
	})
}

func embedPendingBatch(t *testing.T, deps embedqueue.Deps) int {
	t.Helper()
	queueCommittedTexts(t, deps.Store)
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, deps.Store.Pool), embedqueue.HoldName, deps.Holder,
		duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the embedding queue's hold: %v", err)
	}
	defer func() {
		if err := hold.Release(context.Background()); err != nil {
			t.Errorf("release the embedding queue's hold: %v", err)
		}
	}()
	succeeded, failed, _, _, err := embedqueue.ProcessBatch(context.Background(), deps)
	if err != nil || failed != 0 {
		t.Fatalf("embed the pending windows: %d failed (%v)", failed, err)
	}
	return succeeded
}
