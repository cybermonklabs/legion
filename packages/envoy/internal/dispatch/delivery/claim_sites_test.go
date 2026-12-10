package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The delivery claim's wait at each site that claims a delivery's effect beside the head write's
// own head claim (head_claim_test.go): appliedOnce, which serves the pull-request, run and run-jobs
// writes; RecordProductionDeploys, after the deploy program lock; recordDeployedEvent, after the
// issue's owner lock; and the attribution move's claim inside UpsertPullRequestHead, after the head
// claim, the head link read's lock and the head row. An older writer holds the same claim
// uncommitted. Each site tries its claim, rolls its whole transaction back on a busy claim, waits
// in rollback-only probes that hold no other lock, and runs again from its start. No transaction
// of the site stays open past storetest.HeldWaitTransactionBound.
//
// This file uses only what the build before this change has as well, so it also runs as the
// base-side control: at 0ae33163 each site waits for the claim inside its effect transaction. That
// transaction stays open over the whole 5.5 s hold, and the wait and the protected write run in one
// virtualtransaction, so the long-holder drives fail there. A site that holds another lock before
// its claim also forms a cycle there with an older writer that holds the claim and waits for that
// lock, and Postgres breaks it with `deadlock detected`.

// claimSiteOlderClaim is the claim statement of a writer of the build before this one, copied as
// that build sends it (applied_deliveries.go at 40a5aa63).
const claimSiteOlderClaim = `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`

// claimSite is one site that claims a delivery's effect in the transaction of the effect.
type claimSite struct {
	name string
	// effect is the claim the site makes, the one an older writer holds.
	effect string
	// writes is the one table the site writes once it holds the claim, whose writes the write
	// witness holds back (storetest.HeldWaitLock.Writing).
	writes string
	// skipsApplied is whether the site writes nothing once an older writer has committed the
	// claim. The attribution move's claim does not skip: the head write appends the move's events
	// whatever that claim answers, as the build before this one does.
	skipsApplied bool
	// ready seeds, with no delivery, what the call reads, and answers the call.
	ready func(t *testing.T, ctx context.Context, pool *store.Pool) claimSiteCall
}

// claimSiteCall is a site's call ready to run: run makes it under ctx, which carries the delivery,
// on pool, and wrote reads whether its protected write is stored.
type claimSiteCall struct {
	run   func(ctx context.Context, pool *store.Pool) error
	wrote func(t *testing.T) bool
}

// claimSiteCount is what query counts on pool, failing t where it cannot.
func claimSiteCount(t *testing.T, pool *store.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

var claimSiteStart = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// claimSiteRun is the deploy run of acme/widgets on main that the run and run-jobs sites write.
func claimSiteRun(runID int64) DeliveryRun {
	done := claimSiteStart.Add(10 * time.Minute)
	return DeliveryRun{
		Repo: "acme/widgets", RunID: runID, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040d", runID),
		HeadCommitAt: claimSiteStart, StartedAt: claimSiteStart, CreatedAt: &claimSiteStart, CompletedAt: &done,
		URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", runID), HeadBranch: new("main"), Event: new("push"),
	}
}

func claimSites() []claimSite {
	return []claimSite{
		{
			name: "appliedOnce/UpsertPullRequest", effect: effectPullRequest, writes: "delivery_pull_requests", skipsApplied: true,
			ready: func(t *testing.T, _ context.Context, pool *store.Pool) claimSiteCall {
				created := claimSiteStart
				pr := DeliveryPullRequest{
					Repo: "acme/widgets", Number: 4101, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/4101",
					Author: "octocat", CreatedAt: &created, Partial: true,
				}
				return claimSiteCall{
					run: func(ctx context.Context, pool *store.Pool) error { return UpsertPullRequest(ctx, pool, pr) },
					wrote: func(t *testing.T) bool {
						return claimSiteCount(t, pool, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 4101`) == 1
					},
				}
			},
		},
		{
			name: "appliedOnce/UpsertRun", effect: effectRun, writes: "delivery_runs", skipsApplied: true,
			ready: func(t *testing.T, _ context.Context, pool *store.Pool) claimSiteCall {
				return claimSiteCall{
					run: func(ctx context.Context, pool *store.Pool) error { return UpsertRun(ctx, pool, claimSiteRun(4102)) },
					wrote: func(t *testing.T) bool {
						return claimSiteCount(t, pool, `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 4102`) == 1
					},
				}
			},
		},
		{
			name: "appliedOnce/UpsertRunJobs", effect: effectRunJobs, writes: "delivery_run_jobs", skipsApplied: true,
			ready: func(t *testing.T, ctx context.Context, pool *store.Pool) claimSiteCall {
				if err := UpsertRun(ctx, pool, claimSiteRun(4103)); err != nil {
					t.Fatalf("seed run 4103: %v", err)
				}
				done, success := claimSiteStart.Add(9*time.Minute), DeliveryJobConclusionSuccess
				jobs := []DeliveryRunJob{{
					Repo: "acme/widgets", RunID: 4103, Name: "widgets-release / widgets-release",
					StartedAt: &claimSiteStart, CompletedAt: &done, Conclusion: &success,
				}}
				return claimSiteCall{
					run: func(ctx context.Context, pool *store.Pool) error {
						return UpsertRunJobs(ctx, pool, "acme/widgets", 4103, jobs, true)
					},
					wrote: func(t *testing.T) bool {
						return claimSiteCount(t, pool, `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 4103`) == 1
					},
				}
			},
		},
		{
			name: "RecordProductionDeploys", effect: effectDeployRecorded, writes: "deploys", skipsApplied: true,
			ready: func(t *testing.T, ctx context.Context, pool *store.Pool) claimSiteCall {
				settings := seedDeliverySettings(t, ctx, pool)
				seedDeployRun(t, ctx, pool, 4104, claimSiteStart, claimSiteStart.Add(time.Hour), DeliveryJobConclusionSuccess)
				return claimSiteCall{
					run: func(ctx context.Context, pool *store.Pool) error {
						_, err := RecordProductionDeploys(ctx, pool, settings)
						return err
					},
					wrote: func(t *testing.T) bool {
						return claimSiteCount(t, pool, `select count(*) from deploys where source = 'delivery_run' and run_id = 4104`) == 1
					},
				}
			},
		},
		{
			name: "recordDeployedEvent", effect: fmt.Sprintf("%s %s#%d", effectDeployedEvent, "acme/widgets", 601), writes: "events", skipsApplied: true,
			ready: func(t *testing.T, ctx context.Context, pool *store.Pool) claimSiteCall {
				settings := seedDeliverySettings(t, ctx, pool)
				seedDeployedIssues(t, ctx, pool)
				merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
				seedMergedPullRequest(t, ctx, pool, "acme/widgets", 601, merged, deployedIssue)
				seedDeployRun(t, ctx, pool, 910, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
				attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
				return claimSiteCall{
					run: func(ctx context.Context, pool *store.Pool) error {
						_, err := RecordDeployedEvents(ctx, pool, settings, events.NewBroker())
						return err
					},
					wrote: func(t *testing.T) bool {
						return claimSiteCount(t, pool, `select count(*) from events where issue_key = $1 and type = $2`, deployedIssue, DeployedEventType) == 1
					},
				}
			},
		},
		{
			name: "UpsertPullRequestHead/attribution", effect: effectAttribution, writes: "events", skipsApplied: false,
			ready: func(t *testing.T, ctx context.Context, pool *store.Pool) claimSiteCall {
				issue := seedHeadIssue(t, ctx, pool, 61)
				return claimSiteCall{
					run: func(ctx context.Context, pool *store.Pool) error {
						return UpsertPullRequestHead(ctx, pool, events.NewBroker(), attributedHeadRow(4106, &issue, sourceTitleBody))
					},
					wrote: func(t *testing.T) bool {
						return claimSiteCount(t, pool, `select count(*) from events where issue_key = $1 and type = $2`, issue, AttributionEventType) == 1
					},
				}
			},
		},
	}
}

// claimSiteContext is ctx carrying delivery, tracked as an entry point's context is, so a second
// connection taken inside a transaction is refused rather than waited for.
func claimSiteContext(ctx context.Context, delivery string) context.Context {
	return store.WithTransactionTracking(withDeliveryID(ctx, delivery))
}

// claimSitePool is a pool of one connection on database whose connections are named name, traced
// by tracer where it is not nil. Every transaction of a call on it, each probe and each effect
// transaction, runs on its one connection, so the effect's protected write is made on the backend
// whose last probe waited, and the samples of name see every transaction of the call.
func claimSitePool(t *testing.T, database *store.Store, name string, tracer pgx.QueryTracer) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["application_name"] = name
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
	}).Pool
}

// claimSiteBegin begins a transaction on pool and answers it with its backend.
func claimSiteBegin(t *testing.T, pool *store.Pool) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// claimSiteHold has tx claim effect for delivery as a writer of the build before this one does.
func claimSiteHold(t *testing.T, tx pgx.Tx, delivery, effect string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), claimSiteOlderClaim, delivery, effect); err != nil {
		t.Fatalf("claim %s of %s as an older writer: %v", effect, delivery, err)
	}
}

// claimSiteClaims is how many committed claims delivery's effect has.
func claimSiteClaims(t *testing.T, pool *store.Pool, delivery, effect string) int {
	t.Helper()
	return claimSiteCount(t, pool, `select count(*) from applied_deliveries where delivery_id = $1 and effect = $2`, delivery, effect)
}

// claimSiteSamples is what claimSiteSampler saw of the backends named one name: the longest any of
// their transactions was open, whether any of them waited behind another backend, each
// virtualtransaction of theirs with a lock request that waited, once, as pid/backend_start/vxid,
// and the first read that failed.
type claimSiteSamples struct {
	longest time.Duration
	waited  bool
	waits   []string
	samples int
	err     error
}

// claimSiteSampler samples the backends named name every 50 ms on pool until stop runs; a read that
// fails fails the test at stop, since a gap in the samples could hide the transaction they bound.
// The sampler ends once, at stop or at the test's end, whichever comes first, so a test that fails
// before it stops leaves none running.
func claimSiteSampler(t *testing.T, pool *store.Pool, name string) (stop func() claimSiteSamples) {
	t.Helper()
	quit, ended, ready := make(chan struct{}), make(chan claimSiteSamples, 1), make(chan struct{})
	go func() {
		var seen claimSiteSamples
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		read := func() {
			var age *time.Duration
			var waiting bool
			var waits []string
			if err := pool.QueryRow(context.Background(), `
				select max(clock_timestamp() - a.xact_start),
				       coalesce(bool_or(cardinality(pg_blocking_pids(a.pid)) > 0), false),
				       coalesce(array_agg(distinct concat_ws('/', a.pid, a.backend_start, l.virtualtransaction))
				         filter (where l.pid is not null and not l.granted), '{}')
				from pg_stat_activity a left join pg_locks l on l.pid = a.pid
				where a.datname = current_database() and a.application_name = $1`, name).Scan(&age, &waiting, &waits); err != nil {
				if seen.err == nil {
					seen.err = fmt.Errorf("sample the backends named %s: %w", name, err)
				}
				return
			}
			seen.samples++
			if age != nil {
				seen.longest = max(seen.longest, *age)
			}
			seen.waited = seen.waited || waiting
			for _, id := range waits {
				if !slices.Contains(seen.waits, id) {
					seen.waits = append(seen.waits, id)
				}
			}
		}
		read()
		close(ready)
		for {
			select {
			case <-quit:
				read()
				ended <- seen
				return
			case <-ticker.C:
				read()
			}
		}
	}()
	<-ready
	var once sync.Once
	var samples claimSiteSamples
	finish := func() {
		once.Do(func() {
			close(quit)
			samples = testwait.Receive(t, "the claim site's sampler to stop", ended)
		})
	}
	t.Cleanup(finish)
	return func() claimSiteSamples {
		t.Helper()
		finish()
		if samples.err != nil {
			t.Fatal(samples.err)
		}
		return samples
	}
}

// claimSiteBlocked is the backends named name that holder's backend blocks, each with how long
// its transaction has been open.
func claimSiteBlocked(t *testing.T, pool *store.Pool, name string, holder uint32) map[uint32]time.Duration {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select pid, coalesce(clock_timestamp() - xact_start, interval '0') from pg_stat_activity
		where datname = current_database() and application_name = $1 and $2::int = any(pg_blocking_pids(pid))`, name, int32(holder))
	if err != nil {
		t.Fatalf("read the backends named %s behind %d: %v", name, holder, err)
	}
	defer rows.Close()
	blocked := map[uint32]time.Duration{}
	for rows.Next() {
		var pid uint32
		var age time.Duration
		if err := rows.Scan(&pid, &age); err != nil {
			t.Fatalf("read the backends named %s behind %d: %v", name, holder, err)
		}
		blocked[pid] = age
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the backends named %s behind %d: %v", name, holder, err)
	}
	return blocked
}

// claimSiteAwaitQueued waits until a backend named name waits behind holder; a call that answers
// on answered first fails t.
func claimSiteAwaitQueued(t *testing.T, pool *store.Pool, name string, holder uint32, answered <-chan error) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a backend named %s to wait behind backend %d", name, holder), func() (bool, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the call answered %v before it waited behind backend %d", err, holder)
		default:
		}
		queued := len(claimSiteBlocked(t, pool, name, holder)) > 0
		return queued, queued
	})
}

// claimSiteAwaitBlocked waits until backend pid waits behind another backend.
func claimSiteAwaitBlocked(t *testing.T, pool *store.Pool, pid uint32, what string) {
	t.Helper()
	testwait.Until(t, what+" to wait", func() (bool, bool) {
		var blocked bool
		if err := pool.QueryRow(context.Background(), `select cardinality(pg_blocking_pids($1)) > 0`, int32(pid)).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
}

// claimSiteWaiterNow is the backend named name that waits behind holder now and that witness has
// sampled waiting, in a transaction either under a second old, a probe that has begun lately and so
// is not near the end of its budget, or at least storetest.HeldWaitTransactionBound old, a
// transaction that waits inside itself and so no budget moves: the backend that makes the protected
// write once holder lets go, on a pool of one connection.
func claimSiteWaiterNow(t *testing.T, pool *store.Pool, name string, holder uint32, witness *storetest.WriteWitness) uint32 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a backend named %s, waiting behind backend %d in a fresh probe or a long transaction, to be sampled", name, holder), func() (uint32, bool) {
		for pid, age := range claimSiteBlocked(t, pool, name, holder) {
			if (age < time.Second || age >= storetest.HeldWaitTransactionBound) && witness.SawWaiting(pid) {
				return pid, true
			}
		}
		return 0, false
	})
}

// claimSiteRelationKey is applied_deliveries' relation lock as the write witness spells a key: the
// lock every transaction that holds a claim holds, the effect's protected write's among them.
func claimSiteRelationKey(t *testing.T, database *store.Store) string {
	t.Helper()
	var key string
	if err := database.Pool.QueryRow(context.Background(), `select 'relation/' || 'applied_deliveries'::regclass::oid::text`).Scan(&key); err != nil {
		t.Fatalf("spell applied_deliveries' relation lock: %v", err)
	}
	return key
}

// TestAnOlderClaimHeldPastFiveSecondsKeepsNoClaimSiteTransactionOpen is the long-holder drive and
// the contention drive of every claim site. An older writer claims the site's effect for a delivery
// and keeps that claim uncommitted for storetest.HeldWaitSpan once the site's call, for the same
// delivery, waits behind it. Then the older writer commits or rolls back. Every transaction of the
// call, each probe and each effect transaction, stays under storetest.HeldWaitTransactionBound.
// Where the older claim rolls back, the write witness (storetest.WitnessRelease) shows the call's
// waiting claim request and its protected write in different virtualtransactions, and the call
// writes once. Where it commits, a site that skips an applied effect writes nothing. A build whose
// effect transaction waits for the claim inside itself keeps that transaction open for the whole
// hold, longer than 5 s, and waits and writes in one virtualtransaction, and fails both.
func TestAnOlderClaimHeldPastFiveSecondsKeepsNoClaimSiteTransactionOpen(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, site := range claimSites() {
		for _, commits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/older-commits-%t", site.name, commits), func(t *testing.T) {
				database := storetest.Open(t)
				ctx := t.Context()
				call := site.ready(t, ctx, database.Pool)
				const name, delivery = "dispatch-long-held-claim-site", "long-held-claim-site"
				pool := claimSitePool(t, database, name, nil)
				older, olderPID := claimSiteBegin(t, database.Pool)
				var witness *storetest.WriteWitness
				if !commits {
					witness = storetest.StartWriteWitness(t, database, olderPID)
				}
				claimSiteHold(t, older, delivery, site.effect)
				stop := claimSiteSampler(t, database.Pool, name)
				answered := make(chan error, 1)
				go func() { answered <- call.run(claimSiteContext(context.Background(), delivery), pool) }()
				claimSiteAwaitQueued(t, database.Pool, name, olderPID, answered)
				held := time.Now()
				hold := time.NewTimer(storetest.HeldWaitSpan)
				select {
				case err := <-answered:
					t.Fatalf("the call answered %v while the older claim was held", err)
				case <-hold.C:
				}
				var err error
				var seen storetest.LockTransactions
				if commits {
					if err := older.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					err = testwait.Receive(t, "the call after the older claim committed", answered)
				} else {
					pid := claimSiteWaiterNow(t, database.Pool, name, olderPID, witness)
					lock := storetest.HeldWaitLock{}.Under(claimSiteRelationKey(t, database)).Writing(site.writes)
					err, seen = storetest.WitnessRelease(t, witness, lock, pid, func() {
						if err := older.Rollback(context.Background()); err != nil {
							t.Fatalf("roll the older claim back: %v", err)
						}
					}, answered)
				}
				heldFor := time.Since(held)
				samples := stop()
				t.Logf("the older claim was held %s after the call queued; the call's longest transaction was open %s over %d samples; its waiting lock requests %v",
					heldFor, samples.longest, samples.samples, samples.waits)
				if err != nil {
					t.Errorf("the call after the older claim ended: %v", err)
				}
				if !samples.waited {
					t.Fatal("the call never waited behind the older claim, so this test proves nothing")
				}
				if samples.longest >= storetest.HeldWaitTransactionBound {
					t.Errorf("a transaction of the call was open %s while the older claim was held %s, want under %s: it waited for the claim inside its transaction",
						samples.longest, heldFor, storetest.HeldWaitTransactionBound)
				}
				if !commits {
					seen.RequireSeparate(t)
				}
				if claims := claimSiteClaims(t, database.Pool, delivery, site.effect); claims != 1 {
					t.Errorf("committed claims of %s = %d, want one", site.effect, claims)
				}
				if want := !commits || !site.skipsApplied; call.wrote(t) != want {
					t.Errorf("the call's protected write stored = %t, want %t", !want, want)
				}
			})
		}
	}
}

// TestSuccessiveOlderClaimsKeepEveryClaimSiteTransactionShort puts a second older claim writer
// behind a first before the site's call starts. Each older writer holds the claim for less than
// store.SessionLockTry, but together they outlast one probe's budget. Every probe and effect
// transaction of the call stays under storetest.HeldWaitTransactionBound, at least two probes
// wait, and the call writes its effect once.
func TestSuccessiveOlderClaimsKeepEveryClaimSiteTransactionShort(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over two holds of 1.2 s.
	const each = 1200 * time.Millisecond
	if store.SessionLockTry <= each {
		t.Fatal("each older writer's hold must be shorter than one probe")
	}
	for _, site := range claimSites() {
		t.Run(site.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			call := site.ready(t, ctx, database.Pool)
			const name, delivery = "dispatch-successive-claim-site", "successive-claim-site"
			first, firstPID := claimSiteBegin(t, database.Pool)
			claimSiteHold(t, first, delivery, site.effect)
			second, secondPID := claimSiteBegin(t, database.Pool)
			granted := make(chan error, 1)
			go func() {
				_, err := second.Exec(context.Background(), claimSiteOlderClaim, delivery, site.effect)
				granted <- err
			}()
			claimSiteAwaitBlocked(t, database.Pool, secondPID, "the second older claim writer")
			pool := claimSitePool(t, database, name, nil)
			stop := claimSiteSampler(t, database.Pool, name)
			answered := make(chan error, 1)
			go func() { answered <- call.run(claimSiteContext(context.Background(), delivery), pool) }()
			claimSiteAwaitQueued(t, database.Pool, name, firstPID, answered)
			time.Sleep(each)
			if err := first.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second older claim writer", granted); err != nil {
				t.Fatal(err)
			}
			time.Sleep(each)
			if err := second.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "the call after both older writers", answered)
			samples := stop()
			t.Logf("the call's longest transaction was open %s; its waiting lock requests %v", samples.longest, samples.waits)
			if err != nil {
				t.Fatalf("the call after both older writers: %v", err)
			}
			if !samples.waited {
				t.Fatal("the call never waited behind an older claim, so this test proves nothing")
			}
			if samples.longest >= storetest.HeldWaitTransactionBound {
				t.Errorf("a transaction of the call was open %s, want under %s", samples.longest, storetest.HeldWaitTransactionBound)
			}
			if len(samples.waits) < 2 {
				t.Errorf("saw waiting lock requests in virtualtransactions %v, want at least two bounded probes", samples.waits)
			}
			if claims := claimSiteClaims(t, database.Pool, delivery, site.effect); claims != 1 {
				t.Errorf("committed claims of %s = %d, want one", site.effect, claims)
			}
			if !call.wrote(t) {
				t.Error("the call answered nil but its protected write is not stored")
			}
		})
	}
}

// TestCancellingAClaimSiteWhileItWaitsLeavesNoClaimOrBackend cancels the site's call once it has
// waited behind an older claim for longer than the 1 ms claim try. The call answers its context's
// end; once the older claim rolls back, no backend of the call is inside a transaction, its pool
// holds no connection, and neither a claim nor the protected write is stored. A redelivery then
// writes the effect once.
func TestCancellingAClaimSiteWhileItWaitsLeavesNoClaimOrBackend(t *testing.T) {
	t.Parallel()
	for _, site := range claimSites() {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			base := t.Context()
			call := site.ready(t, base, database.Pool)
			const name, delivery = "dispatch-cancelled-claim-site", "cancelled-claim-site"
			older, olderPID := claimSiteBegin(t, database.Pool)
			claimSiteHold(t, older, delivery, site.effect)
			pool := claimSitePool(t, database, name, nil)
			ctx, cancel := context.WithCancel(base)
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- call.run(claimSiteContext(ctx, delivery), pool) }()
			testwait.Until(t, "the call to wait behind the older claim past its try", func() (bool, bool) {
				for _, age := range claimSiteBlocked(t, database.Pool, name, olderPID) {
					if age > 10*time.Millisecond {
						return true, true
					}
				}
				return false, false
			})
			cancel()
			if err := testwait.Receive(t, "the cancelled call", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled call answered %v, want its context's cancellation", err)
			}
			if err := older.Rollback(base); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the cancelled call to leave no backend in a transaction and no connection held", func() (string, bool) {
				live := claimSiteCount(t, database.Pool, `select count(*) from pg_stat_activity
					where datname = current_database() and application_name = $1 and xact_start is not null`, name)
				held := pool.Stat().AcquiredConns()
				return fmt.Sprintf("%d backends in a transaction, %d connections held", live, held), live == 0 && held == 0
			})
			if claims := claimSiteCount(t, database.Pool, `select count(*) from applied_deliveries where delivery_id = $1`, delivery); claims != 0 {
				t.Fatalf("the cancelled call left %d claims of %s, want none", claims, delivery)
			}
			if call.wrote(t) {
				t.Fatal("the cancelled call stored its protected write")
			}
			if err := call.run(claimSiteContext(base, delivery), pool); err != nil {
				t.Fatalf("a redelivery after the cancellation: %v", err)
			}
			if claims := claimSiteClaims(t, database.Pool, delivery, site.effect); claims != 1 || !call.wrote(t) {
				t.Fatalf("after the redelivery %d claims of %s, write stored %t; want one claim and the write", claims, site.effect, call.wrote(t))
			}
		})
	}
}

// TestAClaimSiteWritesUnderTheLockTimeoutItHadBeforeItsClaim: another transaction holds the table
// the site writes after its claim (SHARE, which every write waits for), so the site's protected
// write waits for it well past the 1 ms claim try. Once that transaction commits, the write goes
// through and the call stores its effect: the try's lock_timeout ended with the claim, and the
// setting the transaction had before it was restored exactly.
func TestAClaimSiteWritesUnderTheLockTimeoutItHadBeforeItsClaim(t *testing.T) {
	t.Parallel()
	for _, site := range claimSites() {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			call := site.ready(t, ctx, database.Pool)
			const name, delivery = "dispatch-restored-claim-site", "restored-claim-site"
			blocker, blockerPID := claimSiteBegin(t, database.Pool)
			if _, err := blocker.Exec(ctx, `lock table `+pgx.Identifier{site.writes}.Sanitize()+` in share mode`); err != nil {
				t.Fatal(err)
			}
			pool := claimSitePool(t, database, name, nil)
			answered := make(chan error, 1)
			go func() { answered <- call.run(claimSiteContext(context.Background(), delivery), pool) }()
			claimSiteAwaitQueued(t, database.Pool, name, blockerPID, answered)
			// The write must wait far longer than the claim's try: no state of the database shows a
			// wait has lasted a given span, so the test holds the table for it.
			hold := time.NewTimer(500 * time.Millisecond)
			select {
			case err := <-answered:
				t.Fatalf("the call answered %v while its table was held: it did not wait under the earlier lock_timeout", err)
			case <-hold.C:
			}
			if err := blocker.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the call once its table was let go", answered); err != nil {
				t.Fatalf("the call's write after the claim: %v", err)
			}
			if claims := claimSiteClaims(t, database.Pool, delivery, site.effect); claims != 1 || !call.wrote(t) {
				t.Fatalf("%d claims of %s, write stored %t; want one claim and the write", claims, site.effect, call.wrote(t))
			}
		})
	}
}

// claimCycle is a claim site that holds another lock before its claim, and the older writer's wait
// for that lock.
type claimCycle struct {
	site claimSite
	// lock names the lock the site holds before its claim.
	lock string
	// olderWaits is an older writer's wait in tx for that lock.
	olderWaits func(ctx context.Context, tx pgx.Tx) error
}

func claimCycles() []claimCycle {
	sites := map[string]claimSite{}
	for _, site := range claimSites() {
		sites[site.name] = site
	}
	return []claimCycle{
		{
			site: sites["RecordProductionDeploys"], lock: "the deploy program lock",
			olderWaits: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, beforeDeployProgramLock, "acme/widgets", "delivery")
				return err
			},
		},
		{
			site: sites["recordDeployedEvent"], lock: "the issue's owner lock",
			olderWaits: func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner(deployedIssue))
			},
		},
		{
			site: sites["UpsertPullRequestHead/attribution"], lock: "the head link read's lock",
			olderWaits: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, beforeLockHeadLinkRead, "acme/widgets", 4106)
				return err
			},
		},
	}
}

// claimSitePause traces a claim site's pool. It holds the call just before it sends the first
// claim of effect, while its transaction holds every lock it takes before that claim, until release
// closes, and it counts the rollback-only probes the call runs: the batches that claim under a
// statement_timeout.
type claimSitePause struct {
	effect          string
	once            sync.Once
	paused, release chan struct{}
	probes          atomic.Int64
}

func newClaimSitePause(effect string) *claimSitePause {
	return &claimSitePause{effect: effect, paused: make(chan struct{}), release: make(chan struct{})}
}

func (p *claimSitePause) claim(sql string, args []any) {
	if strings.Contains(sql, "insert into applied_deliveries") && slices.Contains(args, any(p.effect)) {
		p.once.Do(func() {
			close(p.paused)
			<-p.release
		})
	}
}

func (p *claimSitePause) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.claim(data.SQL, data.Args)
	return ctx
}

func (p *claimSitePause) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *claimSitePause) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	claims, bounded := false, false
	for _, query := range data.Batch.QueuedQueries {
		claims = claims || strings.Contains(query.SQL, "insert into applied_deliveries")
		bounded = bounded || strings.Contains(query.SQL, "statement_timeout")
		p.claim(query.SQL, query.Arguments)
	}
	if claims && bounded {
		p.probes.Add(1)
	}
	return ctx
}

func (p *claimSitePause) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (p *claimSitePause) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TestAnOlderClaimWaitingForALockTheSiteHoldsFormsNoCycle: an older writer holds a site's claim
// and then waits for the lock the site takes before its claim, while the site's attempt holds that
// lock and finds the claim busy. The attempt rolls back and gives the lock up with it, so the older
// writer is granted the lock, not ended by `deadlock detected`. The one probe that waits for the
// claim holds no lock, and its budget does not run out. Both writes complete: the older writer
// commits or rolls back once it holds the lock, and the site's call answers nil, having written its
// effect once where the older claim rolled back. A build that waits for the claim inside the
// transaction that holds the lock closes a cycle, and Postgres ends one of the two writers after
// deadlock_timeout.
func TestAnOlderClaimWaitingForALockTheSiteHoldsFormsNoCycle(t *testing.T) {
	t.Parallel()
	for _, cycle := range claimCycles() {
		for _, commits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/older-commits-%t", cycle.site.name, commits), func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				ctx := t.Context()
				call := cycle.site.ready(t, ctx, database.Pool)
				const name, delivery = "dispatch-claim-cycle", "claim-cycle"
				older, olderPID := claimSiteBegin(t, database.Pool)
				claimSiteHold(t, older, delivery, cycle.site.effect)
				pause := newClaimSitePause(cycle.site.effect)
				release := sync.OnceFunc(func() { close(pause.release) })
				defer release()
				pool := claimSitePool(t, database, name, pause)
				answered := make(chan error, 1)
				go func() { answered <- call.run(claimSiteContext(context.Background(), delivery), pool) }()
				testwait.Receive(t, "the site's attempt to reach its claim holding "+cycle.lock, pause.paused)
				locked := make(chan error, 1)
				go func() { locked <- cycle.olderWaits(context.Background(), older) }()
				claimSiteAwaitBlocked(t, database.Pool, olderPID, "the older writer's wait for "+cycle.lock)
				released := time.Now()
				release()
				if err := testwait.Receive(t, "the older writer's wait for "+cycle.lock, locked); err != nil {
					t.Fatalf("the older writer's wait for %s ended in %v; want it granted with no deadlock", cycle.lock, err)
				}
				olderWaited := time.Since(released)
				end := older.Rollback
				if commits {
					end = older.Commit
				}
				if err := end(ctx); err != nil {
					t.Fatalf("end the older writer once it held %s: %v", cycle.lock, err)
				}
				err := testwait.Receive(t, "the site's call", answered)
				t.Logf("the older writer held %s %s after the site's claim try; the site answered %s after it, with %d rollback-only probes",
					cycle.lock, olderWaited, time.Since(released), pause.probes.Load())
				if err != nil {
					t.Fatalf("the site's call answered %v; want both writes to complete", err)
				}
				if probes := pause.probes.Load(); probes != 1 {
					t.Errorf("the site ran %d rollback-only probes, want exactly one: none waits for the claim outside the transaction that holds %s, and more means a probe's budget ran out",
						probes, cycle.lock)
				}
				if claims := claimSiteClaims(t, database.Pool, delivery, cycle.site.effect); claims != 1 {
					t.Errorf("committed claims of %s = %d, want one", cycle.site.effect, claims)
				}
				if want := !commits || !cycle.site.skipsApplied; call.wrote(t) != want {
					t.Errorf("the site's protected write stored = %t, want %t", !want, want)
				}
			})
		}
	}
}
