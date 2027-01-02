package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const windowHeadTrigger = `alter table pull_request_window_facts disable trigger pull_request_window_facts_from_head`

const storeWindowHead = `insert into pull_request_heads (repo, number, head_sha, base_ref, state) values ($1, $2, 'head-7', 'main', 'open')`

func TestTheWindowWaitsForTheFirstWriteOfAHeadAlone(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 7
	for _, tc := range []struct {
		name, seenClosed string
		write            func(ctx context.Context, pool *store.Pool) error
	}{
		{"the window reads the pull request closed", "head-7", func(ctx context.Context, pool *store.Pool) error {
			_, err := (&WindowReconcile{pool: pool}).writePull(ctx, windowRepo{full: repo},
				windowGitHubPull{Number: number, State: "CLOSED", Head: "head-7", BaseRef: "main"}, false, time.Now().Add(time.Hour))
			return err
		}},
		{"an event names the pull request", "", func(ctx context.Context, pool *store.Pool) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := holdWindowFacts(ctx, tx, repo, number, "head-7", false)
				return err
			})
		}},
	} {
		for _, stored := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, head stored before: %t", tc.name, stored), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				if _, err := pool.Exec(ctx, windowHeadTrigger); err != nil {
					t.Fatal(err)
				}
				if stored {
					if _, err := pool.Exec(ctx, storeWindowHead, repo, number); err != nil {
						t.Fatal(err)
					}
				}
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if err := LockPullRequestHead(ctx, tx, repo, number); err != nil {
					t.Fatal(err)
				}
				wrote := make(chan error, 1)
				go func() { wrote <- tc.write(ctx, pool) }()
				if stored {
					if err := testwait.Receive(t, "the window to write beside the holder of the named lock", wrote); err != nil {
						t.Fatal(err)
					}
					row, err := pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = row.Rollback(ctx) }()
					if _, err := row.Exec(ctx, `select from pull_request_heads where repo = $1 and number = $2 for no key update`, repo, number); err != nil {
						t.Fatal(err)
					}
					go func() { wrote <- tc.write(ctx, pool) }()
					storetest.WaitForLockWaiters(t, row, 1)
					if err := row.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the window to write after the holder of the head row", wrote); err != nil {
						t.Fatal(err)
					}
				} else {
					storetest.WaitForLockWaiters(t, tx, 1)
					if _, err := tx.Exec(ctx, storeWindowHead, repo, number); err != nil {
						t.Fatalf("write the head while the window waits: %v", err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := <-wrote; err != nil {
						t.Fatal(err)
					}
				}
				var head, seenClosed string
				if err := pool.QueryRow(ctx, `select f.head_sha, coalesce(h.closed_seen_head_sha, '') from pull_request_heads h
					join pull_request_window_facts f using (repo, number) where repo = $1 and number = $2`, repo, number).Scan(&head, &seenClosed); err != nil || head != "head-7" || seenClosed != tc.seenClosed {
					t.Errorf("the facts stand at %q and the head was seen closed at %q (%v), want head-7 and %q", head, seenClosed, err, tc.seenClosed)
				}
			})
		}
	}
}
