package delivery

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deferredLinkRepo = "acme/widgets"
const deferredLinkURL = "https://github.com/acme/widgets/pull/20"

func TestADeferredLinkReadRunsAfterReopen(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedLinkIssues(t, ctx, r.pool, 2)
			seedReadHead(t, ctx, r.pool, deferredLinkRepo, 20, "closed", "LINK-1")
			repo := deferTestLink(t, r)
			wakes := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			seedReadHead(t, ctx, r.pool, deferredLinkRepo, 20, state, "LINK-1")
			if state == "open" {
				requireDeferredLinkRead(t, r, fake, repo)
			} else {
				if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, false); err != nil {
					t.Fatal(err)
				}
				if linkReadOwed(t, ctx, r.pool, deferredLinkRepo, 20) || windowRESTReads(fake)[deferredLinkRepo+"#20"] != 0 {
					t.Fatal("a deferred link must end after a merge without reading GitHub")
				}
			}
			if wake := nextNotification(t, wakes, "the refresh wake that makes the deferred link read due"); wake.Payload != deferredLinkRepo {
				t.Fatalf("making the link read due woke %+v, want %s", wake, deferredLinkRepo)
			}
		})
	}
}

func TestADeferredLinkReadRunsAfterTheFirstHeadWrite(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedLinkIssues(t, t.Context(), r.pool, 2)
	repo := deferTestLink(t, r)

	seedReadHead(t, t.Context(), r.pool, deferredLinkRepo, 20, "open", "LINK-1")
	requireDeferredLinkRead(t, r, fake, repo)
}

func TestADeferredLinkReadCostsNeitherSelectionAPlace(t *testing.T) {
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
				seedReadHead(t, ctx, r.pool, deferredLinkRepo, n, "open", "LINK-1")
			}
			markLinks(t, ctx, r.pool, r.attributor, deferredLinkURL,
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
			if err := r.readLinkedHeads(ctx, deferralTestRepo(t), &windowPassCost{}, all); err != nil {
				t.Fatal(err)
			}
			if got := windowRESTReads(fake); got[deferredLinkRepo+"#20"] != 0 || !linkReadOwed(t, ctx, r.pool, deferredLinkRepo, 20) {
				t.Fatalf("selection took the deferred row #20: REST reads %v", got)
			} else if got[deferredLinkRepo+"#21"] != 1 || (got[deferredLinkRepo+"#22"] == 1) != all {
				t.Fatalf("selection read %v, want #21 once, #22 only on a complete pass", got)
			}
		})
	}
}

func TestADeferralDoesNotLoseARacingFirstHeadWrite(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"head writer locks first", "link commits during first head write", "deferral locks first"} {
		t.Run(order, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx, pool, repo := t.Context(), r.pool, deferralTestRepo(t)
			seedLinkIssues(t, ctx, pool, 2)
			if order != "link commits during first head write" {
				linkPull(t, ctx, pool, "LINK-2", deferredLinkURL)
			}
			if order != "deferral locks first" {
				// Hold the head write after its statement that makes the read due has taken its
				// snapshot, but before COMMIT. In the late-link case that statement saw no owed row.
				pause := &pauseAfterQuery{sql: makeLinkedReadDue, paused: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(pause.release) })
				defer release()
				writer := storetest.Traced(t, pool, pause, nil)
				written := make(chan error, 1)
				go func() { written <- UpsertPullRequestHead(ctx, writer, nil, firstDeferralTestHead()) }()
				testwait.Receive(t, "the first head write to reach its statement that makes the read due", pause.paused)
				if order == "link commits during first head write" {
					linkPull(t, ctx, pool, "LINK-2", deferredLinkURL)
				}
				backend := windowFirstBackend{table: "pg_advisory_xact_lock", pids: make(chan uint32, 1)}
				r.pool = storetest.Traced(t, pool, backend, nil)
				deferred := make(chan error, 1)
				go func() { deferred <- r.deferLinkReads(ctx, repo) }()
				early := awaitDeferralRace(t, pool, backend.pids, deferred)
				release()
				if err := testwait.Receive(t, "the first head write", written); err != nil {
					t.Fatal(err)
				}
				if !early {
					if err := testwait.Receive(t, "the deferral following the first head write", deferred); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				pause := &pauseAfterQuery{sql: refs.PullRequestHeadsLock, paused: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(pause.release) })
				r.pool = storetest.Traced(t, pool, pause, nil)
				defer release()
				deferred := make(chan error, 1)
				go func() { deferred <- r.deferLinkReads(ctx, repo) }()
				testwait.Receive(t, "the deferral's advisory lock", pause.paused)
				backend := windowFirstBackend{table: "pg_advisory_xact_lock", pids: make(chan uint32, 1)}
				writer := storetest.Traced(t, pool, backend, nil)
				written := make(chan error, 1)
				go func() { written <- UpsertPullRequestHead(ctx, writer, nil, firstDeferralTestHead()) }()
				if awaitDeferralRace(t, pool, backend.pids, written) {
					t.Fatal("the first head write finished before the deferral released its lock")
				}
				release()
				if err := testwait.Receive(t, "the deferral", deferred); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the first head write following the deferral", written); err != nil {
					t.Fatal(err)
				}
			}
			r.pool = pool
			var due bool
			if err := pool.QueryRow(ctx, `select due_at <= clock_timestamp()
				from pull_request_link_reads where repo = $1 and number = 20`,
				deferredLinkRepo).Scan(&due); err != nil || !due {
				t.Fatalf("the first open head left #20's owed link read due=%t, error=%v; want due, not deferred", due, err)
			}
			requireDeferredLinkRead(t, r, fake, repo)
		})
	}
}

// awaitDeferralRace reports whether the backend finished rather than waiting for the other
// transaction. The result in the database then shows whether either order lost the write.
func awaitDeferralRace(t *testing.T, pool *store.Pool, pids <-chan uint32, done <-chan error) bool {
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

func deferralTestRepo(t *testing.T) windowRepo {
	t.Helper()
	repo, err := settingRepo(deferredLinkRepo)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func deferTestLink(t *testing.T, r *WindowReconcile) windowRepo {
	t.Helper()
	ctx, repo := t.Context(), deferralTestRepo(t)
	linkPull(t, ctx, r.pool, "LINK-2", deferredLinkURL)
	if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, true); err != nil {
		t.Fatal(err)
	}
	var deferred bool
	if err := r.pool.QueryRow(ctx, `select due_at = 'infinity' from pull_request_link_reads where repo = $1 and number = 20`,
		deferredLinkRepo).Scan(&deferred); err != nil || !deferred {
		t.Fatalf("complete pass left #20 deferred=%t, err=%v; want deferred", deferred, err)
	}
	return repo
}

func requireDeferredLinkRead(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, repo windowRepo) {
	t.Helper()
	ctx := t.Context()
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-1: the work")
	fake.mu.Unlock()
	if err := r.readLinkedHeads(ctx, repo, &windowPassCost{}, false); err != nil {
		t.Fatal(err)
	}
	if got := windowRESTReads(fake)[deferredLinkRepo+"#20"]; got != 1 {
		t.Fatalf("refresh read #20 over REST %d times after the open head write, want 1", got)
	}
	if got := headIssue(readHead(t, ctx, r.pool, deferredLinkRepo, 20)); got != "LINK-2, read" || linkReadOwed(t, ctx, r.pool, deferredLinkRepo, 20) {
		t.Fatalf("refresh did not settle #20's owed link read: head has %s", got)
	}
}

func firstDeferralTestHead() PullRequestHead {
	return PullRequestHead{
		Repo: deferredLinkRepo, Number: 20, HeadSHA: "head-20", HeadRef: "branch-20", BaseRef: "main", State: "open",
	}
}
