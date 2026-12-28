package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lockedPullRequest = 153

type lockedState struct {
	name                         string
	named, headStored, delivered bool
}

type lockedRig struct {
	*itemProtectionRig
	stored DeliveryRun
}

func newLockedRig(t *testing.T, state lockedState) *lockedRig {
	t.Helper()
	r := &lockedRig{itemProtectionRig: newItemProtectionRig(t)}
	started := firstSourceMerged.Add(-time.Hour)
	r.stored = changeTestRun(lockedPullRequest, DeliveryRunKindPRChecks, started, started)
	r.stored.Repo, r.stored.HeadSHA = gadgetsRepo, firstSourceHead(lockedPullRequest)
	if state.named {
		r.stored.PRNumber = new(lockedPullRequest)
	}
	seed := []lockedWrite{storesRun, storesJobs}
	if state.headStored {
		seed = append([]lockedWrite{storesHead}, seed...)
	}
	if state.delivered {
		seed = append(seed, delivers(r.away))
	}
	for _, write := range seed {
		if err := write.run(r.ctx, r, r.pool); err != nil {
			t.Fatalf("seed %s: %v", write.name, err)
		}
	}
	return r
}

// lockedWrite is a write about the pull request. While between is locked, the write has taken one of its locks and waits
// for the next.
type lockedWrite struct {
	name, between string
	run           func(context.Context, *lockedRig, *store.Pool) error
}

const changeLogHeld = `select pg_advisory_xact_lock(6900, 0)`

var (
	storesRun = lockedWrite{
		name: "the run's update", between: fmt.Sprintf(`select 1 from delivery_runs where run_id = %d for update`, lockedPullRequest),
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error { return UpsertRun(ctx, pool, r.stored) },
	}
	storesNewRun = lockedWrite{
		name: "another run of its commit", between: changeLogHeld,
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			run := r.stored
			run.RunID++
			return UpsertRun(ctx, pool, run)
		},
	}
	storesJobs = lockedWrite{
		name: "the run's jobs", between: fmt.Sprintf(`select 1 from delivery_run_jobs where run_id = %d for update`, lockedPullRequest),
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			return UpsertRunJobs(ctx, pool, gadgetsRepo, lockedPullRequest, nil, []DeliveryRunJob{{
				Repo: gadgetsRepo, RunID: lockedPullRequest, Name: "unit", StartedAt: &r.stored.StartedAt, CompletedAt: r.stored.CompletedAt,
			}}, JobsListing{})
		},
	}
	storesHead = lockedWrite{
		name: "its first head", between: fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, %s)`, store.ValueLockNamespace,
			store.ValueLockKey("pull_request_items", fmt.Sprintf("'%s#%d'", gadgetsRepo, lockedPullRequest))),
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			head := unattributedHead(gadgetsRepo, lockedPullRequest)
			head.HeadSHA = r.stored.HeadSHA
			return UpsertPullRequestHead(ctx, pool, nil, head)
		},
	}
)

func delivers(issue string) lockedWrite {
	return lockedWrite{name: "its delivery", between: changeLogHeld, run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
		return UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: gadgetsRepo, Number: lockedPullRequest, Title: "the work", URL: firstSourceURL(lockedPullRequest), Author: "octocat",
			IssueKey: &issue, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{}),
		})
	}}
}

// keys is what each stored row about the pull request belongs to.
func (r *lockedRig) keys(t *testing.T) string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `
		select format('head: %s', issue_key) from pull_request_heads where number = $1
		union all select format('delivery: %s %s', issue_key, target_project_keys) from delivery_pull_requests where number = $1
		union all select format('item: %s %s', item_claim_issue_keys, target_project_keys) from pull_request_items where number = $1
		union all select format('commit: %s %s', head_sha, target_project_keys) from pull_request_item_heads where number = $1
		union all select format('run: %s %s', run_id, target_project_keys) from delivery_runs
		union all select format('job: %s %s', run_id, target_project_keys) from delivery_run_jobs
		union all select format('marks: %s', count(*)) from pull_request_item_claim_marks
		order by 1`, lockedPullRequest)
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	return strings.Join(keys, "\n")
}

// A third session holds the first write between two of its locks and lets it go once the second write waits. The keys
// afterwards are those that the same two writes leave one after the other.
func TestTwoWritesAboutAPullRequestCrossWithoutADeadlock(t *testing.T) {
	t.Parallel()
	for _, state := range []lockedState{
		{name: "a run that names it", named: true, headStored: true},
		{name: "a run of its commit alone", headStored: true},
		{name: "a run that names it and nothing else", named: true},
		{name: "a stored delivery and a run that names it", named: true, headStored: true, delivered: true},
		{name: "a stored delivery and a run of its commit alone", headStored: true, delivered: true},
	} {
		others := []lockedWrite{storesRun, storesNewRun, storesJobs}
		if !state.headStored {
			others = append(others, storesHead)
		}
		for _, other := range others {
			for _, deliveryFirst := range []bool{true, false} {
				order := other.name + " before its delivery"
				if deliveryFirst {
					order = "its delivery before " + other.name
				}
				t.Run(state.name+"/"+order, func(t *testing.T) {
					t.Parallel()
					crossed, sequence := newLockedRig(t, state), newLockedRig(t, state)
					for _, r := range []*lockedRig{crossed, sequence} {
						r.stored.CompletedAt = &firstSourceMerged
					}
					first, second := other, delivers(crossed.own)
					if deliveryFirst {
						first, second = second, first
					}
					crossLockedWrites(t, crossed, first, second)
					for _, write := range []lockedWrite{first, second} {
						if err := write.run(sequence.ctx, sequence, sequence.pool); err != nil {
							t.Fatalf("%s, in sequence: %v", write.name, err)
						}
					}
					if got, want := crossed.keys(t), sequence.keys(t); got != want {
						t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
					}
				})
			}
		}
	}
}

// settlingWithoutLocks leaves the settlement in its place and takes the locks ahead out of it.
func settlingWithoutLocks(m *everyMove) {
	m.t.Helper()
	const function = "public.settle_pull_request_item_claim_marks(text,integer,jsonb)"
	takes := fmt.Sprintf("perform pg_advisory_xact_lock(%d, missing.key)", store.ValueLockNamespace)
	var held string
	if err := m.pool.QueryRow(m.ctx, `select pg_get_functiondef($1::regprocedure)`, function).Scan(&held); err != nil || strings.Count(held, takes) != 1 {
		m.t.Fatalf("%s holds %q %d times, %v; want it once", function, takes, strings.Count(held, takes), err)
	}
	executing(strings.Replace(held, takes, "perform missing.key", 1))(m)
}

// Until it ends, a transaction that stored a row about a number without an item holds the lock on that number.
func TestAWriteBehindAnOpenTransactionThatNamesItsPullRequestEnds(t *testing.T) {
	t.Parallel()
	for _, write := range []lockedWrite{storesHead, delivers("GDGT-501")} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{})
			open, err := r.pool.Begin(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			if _, err := open.Exec(r.ctx, storesHead.between); err != nil {
				t.Fatal(err)
			}
			if err := write.run(r.ctx, r, r.pool); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || (write.name == storesHead.name) != errors.Is(err, ErrHeadNotStored) {
				t.Fatalf("%s behind an open transaction ends with %v, want the end of its lock wait, which its caller tries again", write.name, err)
			}
			if err := open.Rollback(r.ctx); err != nil {
				t.Fatal(err)
			}
			if err := write.run(r.ctx, r, r.pool); err != nil {
				t.Errorf("%s once that transaction has ended: %v", write.name, err)
			}
		})
	}
}

// The bound of the wait for a number ends with that wait.
func TestTheLocksAheadLeaveNoBoundBehind(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for name, take := range map[string]func(*pgx.Batch){
		"a head": func(batch *pgx.Batch) {
			queueCommitsAheadOfHead(batch, crossingHead(gadgetsRepo, 7, "GDGT-1", formerH0, formerHeadsAt(0)))
		},
		"a delivery": func(batch *pgx.Batch) { queueRowsAheadOfDeliveries(batch, []string{gadgetsRepo}, []int{7}) },
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		bounds := func() (bounds [2]string) {
			t.Helper()
			if err := tx.QueryRow(ctx, `select current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&bounds[0], &bounds[1]); err != nil {
				t.Fatal(err)
			}
			return bounds
		}
		before, batch := bounds(), &pgx.Batch{}
		take(batch)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if after := bounds(); after != before {
			t.Errorf("%s: the bounds after the locks are %v, want %v", name, after, before)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func crossLockedWrites(t *testing.T, r *lockedRig, first, second lockedWrite) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if tag, err := holder.Exec(ctx, first.between); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s between two locks: %d rows, %v", first.name, tag.RowsAffected(), err)
	}
	firstPool, firstPID := crossingPool(t, r.pool, nil, endsTheCycle)
	secondPool, secondPID := crossingPool(t, r.pool, nil, leavesTheCycle)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first.run(ctx, r, firstPool) }()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, firstPID, firstDone); ended {
		t.Fatalf("%s ended (%v) while a lock that it needs was held", first.name, err)
	}
	go func() { secondDone <- second.run(ctx, r, secondPool) }()
	if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: r.pool}, firstPID, secondPID, secondDone); ended {
		t.Fatalf("%s ended (%v) before %s, so the two did not cross", second.name, err, first.name)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held lock: %v", err)
	}
	requireNotDeadlocked(t, first.name, testwait.Receive(t, first.name+" to end", firstDone))
	requireNotDeadlocked(t, second.name, testwait.Receive(t, second.name+" to end", secondDone))
}
