package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRuleProjectReindexComparisons makes the exceptional index-lock cycle in both queue orders.
// A base owner insert has the same cycle; the API's actual writeBlockedBy path reads the issue
// before it locks issue_links and therefore waits without closing one.
func TestRuleProjectReindexComparisons(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fill", "base owner insert", "base API write"} {
		for _, queuedFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reindex_share_queued_first=%t", mode, queuedFirst), func(t *testing.T) {
				t.Parallel()
				var database *store.Store
				if mode == "fill" {
					database = storetest.OpenCopiesOff(t)
				} else {
					database = openRuleProjectBase(t)
				}
				w := newRuleProjectFillWorld(t, database)
				w.project("PX")
				w.issue("PX-1", "PX", 1)
				w.issue("PX-2", "PX", 2)
				if mode == "fill" {
					w.exec(`insert into issue_links (issue_key, kind, target_key) values ('PX-1', 'blocked_by', 'PX-2')`)
					w.age()
				}
				ctx := t.Context()
				var reindex pgx.Tx
				started := make(chan struct{})
				reindexed := make(chan error, 1)
				requestShare := func() {
					_, err := reindex.Exec(ctx, `lock table issue_links in share mode`)
					if err == nil {
						err = reindex.Commit(ctx)
					} else {
						reindex.Rollback(context.Background())
					}
					reindexed <- err
				}
				beginReindex := func() error {
					var err error
					reindex, err = database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					_, err = reindex.Exec(ctx, `reindex index issues_pkey`)
					if err != nil {
						return err
					}
					close(started)
					return nil
				}
				awaitShare := func() {
					testwait.Until(t, "the reindex's share queued before the writer asks for the index", func() (bool, bool) {
						waiting := w.number(`select count(*) from pg_locks where relation = 'issue_links'::regclass
							and database = (select oid from pg_database where datname = current_database())
							and mode = 'ShareLock' and not granted`) > 0
						return waiting, waiting
					})
				}
				written := make(chan error, 1)
				if mode == "fill" {
					fill := w.fill(7)
					once := false
					fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
						if step != store.RuleProjectFillBatchLocked || table != "issue_links" || once {
							return nil
						}
						once = true
						if err := beginReindex(); err != nil {
							return err
						}
						if queuedFirst {
							go requestShare()
							awaitShare()
						}
						return nil
					}
					go func() { _, err := fill.Run(ctx, database); written <- err }()
				} else {
					if err := beginReindex(); err != nil {
						t.Fatal(err)
					}
					writer, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer writer.Rollback(context.Background())
					// An owner insert holds this lock before its foreign-key check reads the index.
					// The API has no such prologue: issueProject is its first read.
					if mode == "base owner insert" && queuedFirst {
						if _, err := writer.Exec(ctx, `lock table issue_links in row exclusive mode`); err != nil {
							t.Fatal(err)
						}
						go requestShare()
						awaitShare()
					}
					go func() {
						var err error
						if mode == "base API write" {
							err = writeBlockedBy(ctx, writer, "PX-1", "PX", "", issueWaitsInput{
								targets: []string{"PX-2"}, provided: true, field: blockedByMember,
							})
						} else {
							_, err = writer.Exec(ctx, `insert into issue_links (issue_key, kind, target_key)
								values ('PX-1', 'blocked_by', 'PX-2')`)
						}
						if err == nil {
							err = writer.Commit(ctx)
						} else {
							writer.Rollback(context.Background())
						}
						written <- err
					}()
				}
				testwait.Receive(t, "the reindex starting", started)
				defer reindex.Rollback(context.Background())
				// With the share already queued an owner insert can wait on that table rather
				// than the index. Both waits form the same two-part cycle.
				if !queuedFirst || mode != "base owner insert" {
					testwait.Until(t, "the writer waiting for the reindexed issues key", func() (bool, bool) {
						waiting := w.number(`select count(*) from pg_locks where relation = 'issues_pkey'::regclass
							and database = (select oid from pg_database where datname = current_database()) and not granted`) > 0
						return waiting, waiting
					})
				}
				if !queuedFirst || mode == "base API write" {
					go requestShare()
				}
				reindexErr := testwait.Receive(t, "the reindex's table lock", reindexed)
				writeErr := testwait.Receive(t, "the writer after the reindex", written)
				deadlocks := strings.Count(w.logs.String(), "sqlstate=40P01")
				for _, err := range []error{reindexErr, writeErr} {
					if err == nil {
						continue
					}
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
						t.Fatalf("unexpected error beside the reindex: %v", err)
					}
					deadlocks++
				}
				want := 1
				if mode == "base API write" {
					want = 0
				}
				if deadlocks != want {
					t.Fatalf("the reindex and writer met %d deadlocks, want %d (reindex %v, writer %v)", deadlocks, want, reindexErr, writeErr)
				}
				if mode == "fill" {
					if writeErr != nil {
						t.Fatal(writeErr)
					}
					if copy := w.text(`select rule_project || '|' || target_rule_project from issue_links`); copy != "PX|PX" {
						t.Fatalf("the retried fill left copies %q", copy)
					}
				}
			})
		}
	}
}
