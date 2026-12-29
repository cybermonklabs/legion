package startup

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// requeueingSlashNames is Agreed as cmd/dispatch's agreedOnBuild runs it, with no cutover: the requeue
// of the search items named with a '/', whose failure wraps ErrAgreedUndone.
func requeueingSlashNames(commit string) func(context.Context, pgx.Tx) (func(), error) {
	return func(ctx context.Context, tx pgx.Tx) (func(), error) {
		if _, err := store.RequeueSlashNamedSearchItems(ctx, tx, commit); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrAgreedUndone, err)
		}
		return nil, nil
	}
}

// A requeue that cannot read its receipt, here behind a lock held on release_pass_receipts, leaves
// the announcement to commit, and the pass asks to pass again after announceRetry, not at the next
// change of the registry. The pass after the lock goes queues the items and settles.
func TestAnAnnouncementCommitsWhenTheSlashRequeueCannotReadItsReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('SLASH', 'Slash', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SLASH-1', 'SLASH', 1, 'Write "The Spec" for Dispatch/Legion/Envoy', '{"kind":"user","id":"alice"}', '00000001')`); err != nil {
		t.Fatalf("seed an issue named with a '/': %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from search_items_queue`); err != nil {
		t.Fatal(err)
	}
	register(t, database, c1)
	announcer := New(Deps{Pool: database.Pool, Commit: c1, TupleKinds: func() []string { return nil }, Agreed: requeueingSlashNames(c1)})

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table release_pass_receipts in access exclusive mode`); err != nil {
		t.Fatalf("hold release_pass_receipts: %v", err)
	}
	started := time.Now()
	next := announcer.pass(ctx)
	if took := time.Since(started); took >= statementTimeout {
		t.Errorf("the pass took %v behind the lock, want less than the announcing transaction's bound, %v", took, statementTimeout)
	}
	if rows := announcements(t, database); len(rows) != 1 || rows[0].commit != c1 {
		t.Fatalf("with the requeue's receipt held the announcements are %+v, want the one of %s", rows, c1)
	}
	if announcer.settled || next.IsZero() || time.Until(next) > announceRetry {
		t.Errorf("after a requeue left undone the pass is settled %v and passes again at %v; want unsettled, within %v", announcer.settled, next, announceRetry)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("the requeue left undone queued %d rows (%v), want none", queued, err)
	}

	announcer.pass(ctx)
	var receipts int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from search_items_queue where kind = 'issue' and item_id = 'SLASH-1'),
		(select count(*) from release_pass_receipts where pass = $1)`, store.SlashNamesRequeuePass).Scan(&queued, &receipts); err != nil {
		t.Fatal(err)
	}
	if queued != 1 || receipts != 1 || !announcer.settled {
		t.Errorf("the pass after the lock went queued SLASH-1 %d times, wrote %d receipts and settled %v; want 1, 1 and settled", queued, receipts, announcer.settled)
	}
	if rows := announcements(t, database); len(rows) != 1 {
		t.Errorf("the announcements are %+v, want the one of %s alone", rows, c1)
	}
}
