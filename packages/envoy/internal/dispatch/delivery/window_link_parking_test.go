package delivery

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const parkedLinkRepo = "acme/widgets"
const parkedLinkURL = "https://github.com/acme/widgets/pull/20"

func TestAParkedLinkReadRunsAfterReopen(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedLinkIssues(t, ctx, r.pool, 2)
			seedReadHead(t, ctx, r.pool, parkedLinkRepo, 20, "closed", "LINK-1")
			repo := parkTestLink(t, r)
			wakes := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			seedReadHead(t, ctx, r.pool, parkedLinkRepo, 20, state, "LINK-1")
			if state == "open" {
				requireParkedLinkRead(t, r, fake, repo)
			} else {
				if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, false); err != nil {
					t.Fatal(err)
				}
				if linkReadOwed(t, ctx, r.pool, parkedLinkRepo, 20) || windowRESTReads(fake)[parkedLinkRepo+"#20"] != 0 {
					t.Fatal("a parked link must end after a merge without reading GitHub")
				}
			}
			if wake := nextNotification(t, ctx, wakes, 2*time.Second); wake == nil || wake.Payload != parkedLinkRepo {
				t.Fatalf("making the link read due woke %+v, want %s", wake, parkedLinkRepo)
			}
		})
	}
}

func TestAParkedLinkReadRunsAfterTheFirstHeadWrite(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedLinkIssues(t, t.Context(), r.pool, 2)
	repo := parkTestLink(t, r)

	// Exercise the insert before the attribution recheck on its own: the later upsert
	// would independently make the link due and hide a regression in this statement.
	tx := beginParkingTestTx(t, r.pool)
	insertFirstParkingTestHead(t, tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireParkedLinkRead(t, r, fake, repo)
}

func TestAParkedLinkReadCostsNeitherSelectionAPlace(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{false, true} {
		name := "refresh"
		if all {
			name = "complete"
		}
		t.Run(name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedLinkIssues(t, ctx, r.pool, 1)
			for _, n := range []int{20, 21, 22} {
				seedReadHead(t, ctx, r.pool, parkedLinkRepo, n, "open", "LINK-1")
			}
			markLinks(t, ctx, r.pool, r.attributor, parkedLinkURL,
				"https://github.com/acme/widgets/pull/21", "https://github.com/acme/widgets/pull/22")
			// #20 has an open head so a missing range bound cannot be hidden by the join.
			// With fewer than windowHeadReads finite rows it would otherwise fit the batch.
			if _, err := r.pool.Exec(ctx, `update pull_request_link_reads
				set due_at = case number when 20 then 'infinity' when 22 then clock_timestamp() + interval '1 hour' else due_at end`); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			for _, n := range []int{20, 21, 22} {
				fake.rest[n] = linkTestPull(n, "LINK-1: the work")
			}
			fake.mu.Unlock()
			if err := r.readLinkedHeads(ctx, parkingTestRepo(t), &windowPassCost{}, all); err != nil {
				t.Fatal(err)
			}
			if got := windowRESTReads(fake); got[parkedLinkRepo+"#20"] != 0 || !linkReadOwed(t, ctx, r.pool, parkedLinkRepo, 20) {
				t.Fatalf("selection took the parked row #20: REST reads %v", got)
			} else if got[parkedLinkRepo+"#21"] != 1 || (got[parkedLinkRepo+"#22"] == 1) != all {
				t.Fatalf("selection read %v, want #21 once, #22 only on a complete pass", got)
			}
		})
	}
}

func TestParkingDoesNotLoseARacingFirstHeadWrite(t *testing.T) {
	t.Parallel()
	for _, writerFirst := range []bool{true, false} {
		name := "park locks first"
		if writerFirst {
			name = "head writer locks first"
		}
		t.Run(name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx, pool, repo := t.Context(), r.pool, parkingTestRepo(t)
			seedLinkIssues(t, ctx, pool, 2)
			linkPull(t, ctx, pool, "LINK-2", parkedLinkURL)
			if writerFirst {
				tx := beginParkingTestTx(t, pool)
				insertFirstParkingTestHead(t, tx)
				backend := windowFirstBackend{table: "pull_request_link_reads", pids: make(chan uint32, 1)}
				r.pool = storetest.Traced(t, pool, backend, nil)
				done := make(chan error, 1)
				go func() { done <- r.parkLinkReads(ctx, repo) }()
				pid := testwait.Receive(t, "the park's backend", backend.pids)
				if err, early := storetest.WaitForQueuedBehind(t, tx, pid, done); early {
					t.Fatalf("park answered before waiting for the first head write: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the park following the first head write", done); err != nil {
					t.Fatal(err)
				}
			} else {
				pause := &pauseAfterQuery{sql: lockParkableLinkReads, paused: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(pause.release) })
				r.pool = storetest.Traced(t, pool, pause, nil)
				defer release()
				parked := make(chan error, 1)
				go func() { parked <- r.parkLinkReads(ctx, repo) }()
				testwait.Receive(t, "the park's owed row lock", pause.paused)
				backend := windowFirstBackend{table: "pull_request_link_reads", pids: make(chan uint32, 1)}
				writer := storetest.Traced(t, pool, backend, nil)
				written := make(chan error, 1)
				go func() {
					written <- UpsertPullRequestHead(ctx, writer, nil, PullRequestHead{
						Repo: parkedLinkRepo, Number: 20, HeadSHA: "head-20", HeadRef: "branch-20", BaseRef: "main", State: "open",
					})
				}()
				pid := testwait.Receive(t, "the first head writer's backend", backend.pids)
				testwait.Until(t, "the head writer to wait on the park's row lock", func() (bool, bool) {
					select {
					case err := <-written:
						t.Fatalf("the head writer answered before waiting for the park: %v", err)
					default:
					}
					var waiting bool
					if err := pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting
				})
				release()
				if err := testwait.Receive(t, "the park", parked); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the first head write following the park", written); err != nil {
					t.Fatal(err)
				}
			}
			r.pool = pool
			requireParkedLinkRead(t, r, fake, repo)
		})
	}
}

func parkingTestRepo(t *testing.T) windowRepo {
	t.Helper()
	repo, err := settingRepo(parkedLinkRepo)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func parkTestLink(t *testing.T, r *WindowReconcile) windowRepo {
	t.Helper()
	ctx, repo := t.Context(), parkingTestRepo(t)
	linkPull(t, ctx, r.pool, "LINK-2", parkedLinkURL)
	if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, true); err != nil {
		t.Fatal(err)
	}
	var parked bool
	if err := r.pool.QueryRow(ctx, `select due_at = 'infinity' from pull_request_link_reads where repo = $1 and number = 20`,
		parkedLinkRepo).Scan(&parked); err != nil || !parked {
		t.Fatalf("complete pass left #20 parked=%t, err=%v; want parked", parked, err)
	}
	return repo
}

func requireParkedLinkRead(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, repo windowRepo) {
	t.Helper()
	ctx := t.Context()
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.mu.Unlock()
	if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, false); err != nil {
		t.Fatal(err)
	}
	if got := windowRESTReads(fake)[parkedLinkRepo+"#20"]; got != 1 {
		t.Fatalf("refresh read #20 over REST %d times after the open head write, want 1", got)
	}
	if got := headIssue(readHead(t, ctx, r.pool, parkedLinkRepo, 20)); got != "LINK-2, read" || linkReadOwed(t, ctx, r.pool, parkedLinkRepo, 20) {
		t.Fatalf("refresh did not settle #20's owed link read: head has %s", got)
	}
}

func beginParkingTestTx(t *testing.T, pool *store.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func insertFirstParkingTestHead(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), insertHeadForAttribution, parkedLinkRepo, 20, "head-20", "branch-20", "main", "open",
		nil, nil, AttributionRuleVersion); err != nil {
		t.Fatal(err)
	}
}
