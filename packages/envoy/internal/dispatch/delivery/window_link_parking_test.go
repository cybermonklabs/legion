package delivery

import (
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const parkedLinkRepo = "acme/widgets"
const parkedLinkURL = "https://github.com/acme/widgets/pull/20"

// parkLinkReads is the statement that takes the park's link-read locks
// (advisorystore.LockPullRequestLinkReads), which a test pauses after.
var parkLinkReads, _ = advisorystore.LockPullRequestLinkReads("", nil).SQL()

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

	seedReadHead(t, t.Context(), r.pool, parkedLinkRepo, 20, "open", "LINK-1")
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
	for _, order := range []string{"head writer locks first", "link commits during first head write", "park locks first"} {
		t.Run(order, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx, pool, repo := t.Context(), r.pool, parkingTestRepo(t)
			seedLinkIssues(t, ctx, pool, 2)
			if order != "link commits during first head write" {
				linkPull(t, ctx, pool, "LINK-2", parkedLinkURL)
			}
			if order != "park locks first" {
				// Hold the head write after its unpark statement has taken its snapshot,
				// but before COMMIT. In the late-link case the unpark saw no owed row.
				pause := &pauseAfterQuery{sql: unparkLinkedRead, paused: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(pause.release) })
				defer release()
				writer := storetest.Traced(t, pool, pause, nil)
				written := make(chan error, 1)
				go func() { written <- UpsertPullRequestHead(ctx, writer, nil, firstParkingTestHead()) }()
				testwait.Receive(t, "the first head write to reach its unpark statement", pause.paused)
				if order == "link commits during first head write" {
					linkPull(t, ctx, pool, "LINK-2", parkedLinkURL)
				}
				backend := windowFirstBackend{table: "pg_advisory_xact_lock", pids: make(chan uint32, 1)}
				r.pool = storetest.Traced(t, pool, backend, nil)
				parked := make(chan error, 1)
				go func() { parked <- r.parkLinkReads(ctx, repo) }()
				early := awaitParkingRace(t, pool, backend.pids, parked)
				release()
				if err := testwait.Receive(t, "the first head write", written); err != nil {
					t.Fatal(err)
				}
				if !early {
					if err := testwait.Receive(t, "the park following the first head write", parked); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				sql, _ := advisorystore.LockPullRequestLinkReads(parkedLinkRepo, []int64{20}).SQL()
				pause := &pauseAfterQuery{sql: sql, paused: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(pause.release) })
				r.pool = storetest.Traced(t, pool, pause, nil)
				defer release()
				parked := make(chan error, 1)
				go func() { parked <- r.parkLinkReads(ctx, repo) }()
				testwait.Receive(t, "the park's advisory lock", pause.paused)
				backend := windowFirstBackend{table: "pg_advisory_xact_lock", pids: make(chan uint32, 1)}
				writer := storetest.Traced(t, pool, backend, nil)
				written := make(chan error, 1)
				go func() { written <- UpsertPullRequestHead(ctx, writer, nil, firstParkingTestHead()) }()
				if awaitParkingRace(t, pool, backend.pids, written) {
					t.Fatal("the first head write finished before the park released its lock")
				}
				release()
				if err := testwait.Receive(t, "the park", parked); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the first head write following the park", written); err != nil {
					t.Fatal(err)
				}
			}
			r.pool = pool
			var due bool
			if err := pool.QueryRow(ctx, `select due_at <= clock_timestamp()
				from pull_request_link_reads where repo = $1 and number = 20`,
				parkedLinkRepo).Scan(&due); err != nil || !due {
				t.Fatalf("the first open head left #20's owed link read due=%t, error=%v; want due, not parked", due, err)
			}
			requireParkedLinkRead(t, r, fake, repo)
		})
	}
}

// awaitParkingRace reports whether the backend finished rather than waiting for the other
// transaction. The result in the database then shows whether either order lost the write.
func awaitParkingRace(t *testing.T, pool *store.Pool, pids <-chan uint32, done <-chan error) bool {
	t.Helper()
	pid := testwait.Receive(t, "the racing backend", pids)
	early := false
	testwait.Until(t, "the racing backend to wait or finish", func() (bool, bool) {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			early = true
			return true, true
		default:
		}
		var waiting bool
		if err := pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	return early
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

func firstParkingTestHead() PullRequestHead {
	return PullRequestHead{
		Repo: parkedLinkRepo, Number: 20, HeadSHA: "head-20", HeadRef: "branch-20", BaseRef: "main", State: "open",
	}
}
