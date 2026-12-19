package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	heldFactsRow  = `select 1 from pull_request_window_facts where repo = 'acme/widgets' and number = 7 for update`
	heldChecksRow = `select 1 from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7' for update`
)

// windowRowsReconcile is a reconcile of acme/widgets whose #7 has a facts row an hour old and a
// checks row at head-7, and the store it runs on.
func windowRowsReconcile(t *testing.T, ci CIRecords) (*WindowReconcile, *store.Store) {
	t.Helper()
	r, _ := newWindowTestReconcile(t, ci)
	ctx := t.Context()
	if _, err := writeWindowFacts(ctx, r.pool, "acme/widgets", 7, "head-7", false, func(pgx.Tx) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := recordWindowObservation(ctx, r.pool, "acme/widgets", 7, "head-7", cistore.Summary{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set updated_at = now() - interval '1 hour' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_checks set updated_at = now() - interval '1 hour' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	return r, &store.Store{Pool: r.pool}
}

// The writers of the window's rows that the witness cannot hold back once they wait hold no
// transaction past 5 s behind a row held 5.5 s: before the window keys each waited in its one
// statement's transaction for as long as the row was held.
func TestWindowRowWritesHoldNoTransactionOpenBehindARowHeldPastSeveralTries(t *testing.T) {
	t.Parallel()
	repo := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
	for _, site := range []struct {
		name, hold, like string
		ci               *windowTestCI
		seed             string
		call             func(ctx context.Context, r *WindowReconcile) error
	}{
		{name: "unread checks", hold: heldChecksRow, like: "%pull_request_window_checks%", ci: &windowTestCI{},
			call: func(ctx context.Context, r *WindowReconcile) error {
				return r.readChecks(ctx, repo, 7, "head-7", &windowPassCost{})
			}},
		{name: "merge group event", hold: `select 1 from merge_window_merge_groups where repo = 'acme/widgets' and head_sha = 'group-7' for update`,
			like: "%merge_window_merge_groups%", ci: &windowTestCI{present: true},
			seed: `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/widgets', 'group-7', '', 'base')`,
			call: func(ctx context.Context, r *WindowReconcile) error {
				_, err := recordWindowMergeGroup(ctx, r.pool, windowEnvelope{repo: "acme/widgets",
					p: map[string]string{"action": "checks_requested", "head_sha": "group-7", "head_ref": "gh-readonly-queue/main/pr-7", "base_sha": "base"}})
				return err
			}},
		{name: "queue read", hold: heldFactsRow, like: "%pull_request_window_facts%", ci: &windowTestCI{present: true},
			seed: `update pull_request_window_facts set queued = true, queue_head = 'head-7' where repo = 'acme/widgets' and number = 7`,
			call: func(ctx context.Context, r *WindowReconcile) error {
				_, err := r.readQueue(ctx, repo, &windowPassCost{})
				return err
			}},
	} {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			r, database := windowRowsReconcile(t, site.ci)
			if site.seed != "" {
				if _, err := r.pool.Exec(t.Context(), site.seed); err != nil {
					t.Fatal(err)
				}
			}
			storetest.RowWait(t, database, site.like,
				func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, site.hold)
					return err
				},
				func(ctx context.Context) error { return site.call(ctx, r) })
		})
	}
}
