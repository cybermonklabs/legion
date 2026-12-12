package delivery

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The tests of this file drive the change log's outbox for the delivery intake's own kinds
// (migration 20261210105529): every connection of this build routes its
// change rows to delivery_changes_pending and takes no change log lock, the drain alone takes the
// lock, waited for before its transaction begins, and a build before this one keeps its direct
// insert. They use only what a build before this change already has, so the same file runs at
// that build as the control of each wait it moves.

// changeLogSetting is store.ChangeLogSetting, the session setting every connection of this build
// sends at startup, spelled out so this file builds at a commit without it.
const changeLogSetting = "dispatch.change_log"

// previousBuildPool is a pool on pool's database whose connections send no changeLogSetting, as a
// build before this one opens them: its writes insert their change rows into delivery_changes
// directly and take the change log's lock in their triggers.
func previousBuildPool(t *testing.T, pool *store.Pool) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		delete(config.ConnConfig.RuntimeParams, changeLogSetting)
		config.MaxConns = 8
	}).Pool
}

// holdChangeLogLock takes the change log's lock (6900, 0) at session level on a connection of its
// own, as another session holding it does, and answers the function that lets it go. The
// connection is closed when the test ends, which frees the lock where the test did not.
func holdChangeLogLock(t *testing.T, ctx context.Context, pool *store.Pool) func() {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open the change log lock's holder: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, $2)`, changeLockClass, changeLockObject); err != nil {
		t.Fatalf("hold the change log's lock: %v", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			var freed bool
			if err := conn.QueryRow(context.Background(), `select pg_advisory_unlock($1, $2)`, changeLockClass, changeLockObject).Scan(&freed); err != nil || !freed {
				t.Fatalf("let the change log's lock go: freed %t, %v", freed, err)
			}
		})
	}
}

// writerSamples is what sampleWriters saw of the backends named one application_name: how many
// samples it took, the longest transaction any of them had open, and how many samples saw one of
// them wait for an advisory lock.
type writerSamples struct {
	samples, waiting int
	longest          time.Duration
	err              error
}

// sampleWriters samples every 50 ms, on a connection of its own, the backends of pool's database
// named application, and answers the function that stops it and answers what it saw; a read that
// fails fails the test there. The sampler ends once, at that stop or at the test's end, whichever
// comes first, so a test that fails before it stops leaves none running.
func sampleWriters(t *testing.T, pool *store.Pool, application string) func() writerSamples {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open the sampler's connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	stop, ended := make(chan struct{}), make(chan writerSamples, 1)
	go func() {
		var seen writerSamples
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			var longest time.Duration
			var waiting int
			err := conn.QueryRow(context.Background(), `
				select coalesce(max(clock_timestamp() - xact_start), interval '0'),
				       count(*) filter (where `+lockwaittest.WaitingOn("advisory")+`)
				from pg_stat_activity where datname = current_database() and application_name = $1`, application).Scan(&longest, &waiting)
			switch {
			case err != nil && seen.err == nil:
				seen.err = fmt.Errorf("sample the backends named %s: %w", application, err)
			case err == nil:
				seen.samples++
				seen.longest = max(seen.longest, longest)
				if waiting > 0 {
					seen.waiting++
				}
			}
			select {
			case <-stop:
				ended <- seen
				return
			case <-tick.C:
			}
		}
	}()
	var once sync.Once
	var samples writerSamples
	finish := func() {
		once.Do(func() {
			close(stop)
			samples = testwait.Receive(t, "the named sampler to stop", ended)
		})
	}
	t.Cleanup(finish)
	return func() writerSamples {
		t.Helper()
		finish()
		if samples.err != nil {
			t.Fatal(samples.err)
		}
		return samples
	}
}

// changeRows counts the rows of the outbox and of the log naming kind, repo and ref (an empty
// repo or ref names a null one).
func changeRows(t *testing.T, ctx context.Context, pool *store.Pool, kind, repo, ref string) (pending, logged int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `
		select (select count(*) from delivery_changes_pending where kind = $1 and coalesce(repo, '') = $2 and coalesce(ref, '') = $3),
		       (select count(*) from delivery_changes where kind = $1 and coalesce(repo, '') = $2 and coalesce(ref, '') = $3)
	`, kind, repo, ref).Scan(&pending, &logged); err != nil {
		t.Fatalf("count the %s changes of %q %q: %v", kind, repo, ref, err)
	}
	return pending, logged
}

// intakeWrite is one writer of a delivery row that fires a change trigger: what it seeds before
// the change log's lock is held, the write itself, and the change it records.
type intakeWrite struct {
	name            string
	seed            func(t *testing.T, ctx context.Context, pool *store.Pool)
	write           func(ctx context.Context, pool *store.Pool) error
	kind, repo, ref string
}

// intakeWrites are the writers of the delivery intake whose change rows a build before this one
// inserted into delivery_changes under the change log's lock, inside their transactions: a pull
// request's, a run's and the settings' one-statement writes, a run's jobs write, a session group's
// write, the issue.deployed marker, the two unfetchable markers, the attribution update and the
// repository rename pass.
func intakeWrites() []intakeWrite {
	merged := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	started := merged.Add(-time.Hour)
	var settings DeliverySettings
	actor := model.Actor{Kind: "system", ID: "delivery-test"}
	return []intakeWrite{
		{
			name: "pull request",
			write: func(ctx context.Context, pool *store.Pool) error {
				return UpsertPullRequest(ctx, pool, changeTestPR(9101, merged, "feat: under the lock"))
			},
			kind: ChangeKindPullRequest, repo: "acme/widgets", ref: "9101",
		},
		{
			name: "run",
			write: func(ctx context.Context, pool *store.Pool) error {
				return UpsertRun(ctx, pool, changeTestRun(9102, DeliveryRunKindDeploy, started, started))
			},
			kind: ChangeKindRun, repo: "acme/widgets", ref: "9102",
		},
		{
			name: "run jobs",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				if err := UpsertRun(ctx, pool, changeTestRun(9103, DeliveryRunKindPRChecks, started, started)); err != nil {
					t.Fatalf("seed the run: %v", err)
				}
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				return UpsertRunJobs(ctx, pool, "acme/widgets", 9103, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 9103, Name: "lint", StartedAt: &started}}, false)
			},
			kind: ChangeKindRunJob, repo: "acme/widgets", ref: "9103",
		},
		{
			name: "settings",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				settings = seedDeliverySettings(t, ctx, pool)
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				changed := settings
				changed.ProductionJobNames = []string{"widgets-release / under the lock"}
				_, err := PutSettings(ctx, pool, changed, actor)
				return err
			},
			kind: ChangeKindSettings,
		},
		{
			name: "session group",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) { clearSessionGroups(t, pool, "Outbox 9105") },
			write: func(ctx context.Context, pool *store.Pool) error {
				_, err := CreateSessionGroup(ctx, pool, "Outbox 9105", []string{"outbox-9105"}, actor)
				return err
			},
			kind: ChangeKindSessionGroup,
		},
		{
			name: "deployed event",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				seedDeployedIssues(t, ctx, pool)
				seedMergedPullRequest(t, ctx, pool, "acme/widgets", 9106, merged, deployedIssue)
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				wrote, err := recordDeployedEvent(ctx, pool, events.NewBroker(), shippedPullRequest{
					Repo: "acme/widgets", Number: 9106, IssueKey: deployedIssue, RunID: 9906, CompletedAt: merged.Add(time.Hour),
				})
				if err == nil && !wrote {
					err = fmt.Errorf("the deployed write marked nothing")
				}
				return err
			},
			kind: ChangeKindPullRequest, repo: "acme/widgets", ref: "9106",
		},
		{
			name: "pull request unfetchable",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				if err := UpsertPullRequest(ctx, pool, changeTestPR(9107, merged, "feat: gone")); err != nil {
					t.Fatalf("seed the pull request: %v", err)
				}
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				return MarkPullRequestUnfetchable(ctx, pool, "acme/widgets", 9107, "gone")
			},
			kind: ChangeKindPullRequest, repo: "acme/widgets", ref: "9107",
		},
		{
			name: "run jobs unfetchable",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				if err := UpsertRun(ctx, pool, changeTestRun(9108, DeliveryRunKindDeploy, started, started)); err != nil {
					t.Fatalf("seed the run: %v", err)
				}
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				return MarkRunJobsUnfetchable(ctx, pool, "acme/widgets", 9108, "gone")
			},
			kind: ChangeKindRun, repo: "acme/widgets", ref: "9108",
		},
		{
			name: "attribution",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				seedDeployedIssues(t, ctx, pool)
				created := merged.Add(-time.Hour)
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: "acme/widgets", Number: 9109, Title: deployedIssue + ": attributed under the lock",
					URL: "https://github.com/acme/widgets/pull/9109", Author: "octocat", CreatedAt: &created, MergedAt: &merged,
					Attribution: &AttributionInputs{TitleKeys: []string{deployedIssue}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{}},
				}); err != nil {
					t.Fatalf("seed the pull request: %v", err)
				}
				if _, err := pool.Exec(ctx, `update delivery_pull_requests set issue_key = null where repo = 'acme/widgets' and number = 9109`); err != nil {
					t.Fatalf("leave the pull request unattributed: %v", err)
				}
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				changed, err := unrenamed().AttributePullRequests(ctx, pool, AttributionResolveBatch)
				if err == nil && changed == 0 {
					err = fmt.Errorf("the attribution pass changed no row")
				}
				return err
			},
			kind: ChangeKindPullRequest, repo: "acme/widgets", ref: "9109",
		},
		{
			name: "rename pass",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) {
				created := merged.Add(-time.Hour)
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: "acme/old-gadgets", Number: 9110, Title: "feat: renamed under the lock",
					URL: "https://github.com/acme/old-gadgets/pull/9110", Author: "octocat", CreatedAt: &created, MergedAt: &merged,
				}); err != nil {
					t.Fatalf("seed the pull request: %v", err)
				}
				// The pass rewrites the log's rows under the old name too (its delivery_changes
				// line), which would count as a row under the new name without any drain; the
				// seed's own change is taken out of the log so only the pass's changes are counted.
				if _, err := DrainPending(ctx, pool); err != nil {
					t.Fatalf("drain the seed's change: %v", err)
				}
				if _, err := pool.Exec(ctx, `delete from delivery_changes where repo = 'acme/old-gadgets'`); err != nil {
					t.Fatalf("take the seed's change out of the log: %v", err)
				}
			},
			write: func(ctx context.Context, pool *store.Pool) error {
				pass := store.RewriteRenamedRepositories(ctx, pool, []store.RepoRename{{From: "acme/old-gadgets", To: "acme/new-gadgets"}})
				return pass.Err()
			},
			kind: ChangeKindPullRequest, repo: "acme/new-gadgets", ref: "9110",
		},
	}
}

// TestNoIntakeWriteTakesTheChangeLogLock: with another session holding the change log's lock
// (6900, 0) at session level, each writer of the delivery intake (intakeWrites) commits while the
// lock is still held, on connections of this build, and its change row is in the outbox and not
// in the log; once the lock is let go, a drain moves the row into the log. At a build before this
// one (the control) each write waits for the lock: the one-statement writes, the jobs write, the
// markers, the attribution update and the rename pass inside their transactions, which the
// samples see open past the hold, and the session group's write before its transaction begins;
// none commits within the hold, and the test fails there.
func TestNoIntakeWriteTakesTheChangeLogLock(t *testing.T) {
	t.Parallel()
	for i, write := range intakeWrites() {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if write.seed != nil {
				write.seed(t, ctx, pool)
			}
			if _, err := DrainPending(ctx, pool); err != nil {
				t.Fatalf("drain the seed's changes: %v", err)
			}
			// The seed's own changes of the same row stand in the log by now; the write's are
			// counted above them.
			_, seeded := changeRows(t, ctx, pool, write.kind, write.repo, write.ref)
			application := fmt.Sprintf("dispatch-intake-write-%d", i)
			named := storetest.NamedHoldConnections(t, &store.Store{Pool: pool}, application).Pool
			release := holdChangeLogLock(t, ctx, pool)
			defer release()
			stop := sampleWriters(t, pool, application)
			answered := make(chan error, 1)
			go func() { answered <- write.write(ctx, named) }()
			held := time.NewTimer(storetest.HeldWaitSpan)
			defer held.Stop()
			select {
			case err := <-answered:
				seen := stop()
				if err != nil {
					t.Fatalf("the %s write: %v", write.name, err)
				}
				t.Logf("the %s write committed with the change log's lock held elsewhere: %d samples, its longest transaction open %v, %d samples waiting on an advisory lock",
					write.name, seen.samples, seen.longest, seen.waiting)
				pending, logged := changeRows(t, ctx, pool, write.kind, write.repo, write.ref)
				if pending < 1 || logged != seeded {
					t.Fatalf("with the change log's lock held the %s write left %d rows in the outbox and %d in the log over the seed's %d, want at least one and none",
						write.name, pending, logged-seeded, seeded)
				}
			case <-held.C:
				seen := stop()
				release()
				err := testwait.Receive(t, "the write to answer once the change log's lock was let go", answered)
				t.Fatalf("the %s write did not commit within %v while another session held the change log's lock: it waits for that lock (its longest transaction was open %v, %d of %d samples saw it wait on an advisory lock; once the lock went it answered %v)",
					write.name, storetest.HeldWaitSpan, seen.longest, seen.waiting, seen.samples, err)
			}
			release()
			if _, err := DrainPending(ctx, pool); err != nil {
				t.Fatalf("drain once the lock was let go: %v", err)
			}
			if pending, logged := changeRows(t, ctx, pool, write.kind, write.repo, write.ref); pending != 0 || logged <= seeded {
				t.Errorf("after the drain the %s write's change is %d rows in the outbox and %d in the log over the seed's %d, want none and at least one",
					write.name, pending, logged-seeded, seeded)
			}
		})
	}
}

// changeIdentity names one change row by what it holds, unique within a test that writes each
// row once.
type changeIdentity struct{ kind, repo, ref string }

// TestTheDrainMovesEachPendingRowOnceInIdOrder: the outbox holds pull request and run changes of
// this build's intake writes and Legion facts changes, and a writer records more one commit at a
// time while eight drains run at once from connections of their own, all queued behind the change
// log's lock first. Together with a last drain they move every pending row exactly once, the log's
// seqs rise with the rows' pending ids, and nothing is left pending.
func TestTheDrainMovesEachPendingRowOnceInIdOrder(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	if _, err := DrainPending(ctx, pool); err != nil {
		t.Fatalf("drain the seed's changes: %v", err)
	}
	before := latestSeq(t, ctx, pool)
	merged := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	for n := 1; n <= 120; n++ {
		if err := UpsertPullRequest(ctx, pool, changeTestPR(10000+n, merged, fmt.Sprintf("feat: %d", n))); err != nil {
			t.Fatalf("write pull request %d: %v", n, err)
		}
	}
	for n := 1; n <= 60; n++ {
		if err := UpsertRun(ctx, pool, changeTestRun(int64(20000+n), DeliveryRunKindDeploy, merged, merged)); err != nil {
			t.Fatalf("write run %d: %v", n, err)
		}
	}
	recordPending(t, ctx, pool, "ORDER", 600)
	ids := map[changeIdentity]int64{}
	rows, err := pool.Query(ctx, `select id, kind, coalesce(repo, ''), coalesce(ref, '') from delivery_changes_pending order by id`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	for rows.Next() {
		var id int64
		var change changeIdentity
		if err := rows.Scan(&id, &change.kind, &change.repo, &change.ref); err != nil {
			t.Fatalf("read the outbox: %v", err)
		}
		if _, twice := ids[change]; twice {
			t.Fatalf("the outbox holds %+v twice before the drains", change)
		}
		ids[change] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	if len(ids) != 120+60+600 {
		t.Fatalf("the outbox holds %d rows, want the 780 written: this build's intake writes did not record their changes there", len(ids))
	}

	gate := takeChangeLock(t, ctx, pool)
	const drains, trickled = 8, 40
	var moved atomic.Int64
	var running sync.WaitGroup
	for range drains {
		running.Go(func() {
			for range 3 {
				n, err := DrainPending(ctx, pool)
				if err != nil {
					t.Errorf("a drain: %v", err)
					return
				}
				moved.Add(n)
			}
		})
	}
	running.Go(func() {
		for n := 1; n <= trickled; n++ {
			change := changeIdentity{ChangeKindPullRequest, "acme/trickle", fmt.Sprintf("%d", n)}
			var id int64
			if err := pool.QueryRow(ctx, `select delivery_change_log_pending($1, null, $2, $3, null, null)`, change.kind, change.repo, change.ref).Scan(&id); err != nil {
				t.Errorf("record a trickled change: %v", err)
				return
			}
			ids[change] = id
		}
	})
	// Two drains must reach the database before either can move a row.
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	running.Wait()
	last, err := DrainPending(ctx, pool)
	if err != nil {
		t.Fatalf("the last drain: %v", err)
	}
	moved.Add(last)

	type logged struct {
		change changeIdentity
		seq    int64
	}
	var log []logged
	rows, err = pool.Query(ctx, `select seq, kind, coalesce(repo, ''), coalesce(ref, '') from delivery_changes where seq > $1 order by seq`, before)
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	for rows.Next() {
		var row logged
		if err := rows.Scan(&row.seq, &row.change.kind, &row.change.repo, &row.change.ref); err != nil {
			t.Fatalf("read the log: %v", err)
		}
		log = append(log, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the log: %v", err)
	}
	if got := moved.Load(); got != int64(len(ids)) {
		t.Errorf("the drains moved %d rows together, want the %d pending", got, len(ids))
	}
	seen := map[changeIdentity]int{}
	for _, row := range log {
		seen[row.change]++
		if _, ok := ids[row.change]; !ok {
			t.Errorf("the log holds %+v at seq %d, which was never pending", row.change, row.seq)
		}
	}
	for change := range ids {
		if seen[change] != 1 {
			t.Errorf("the log holds %+v %d times, want once", change, seen[change])
		}
	}
	sort.Slice(log, func(i, j int) bool { return ids[log[i].change] < ids[log[j].change] })
	for i := 1; i < len(log); i++ {
		if log[i].seq <= log[i-1].seq {
			t.Errorf("pending id %d took seq %d, after pending id %d took seq %d: seq does not rise with the pending id",
				ids[log[i].change], log[i].seq, ids[log[i-1].change], log[i-1].seq)
			break
		}
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_changes_pending`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d rows are still pending after the last drain", left)
	}
	t.Logf("%d drains at once and a trickle of %d commits moved %d changes in id order, %d of them by the last drain", drains, trickled, moved.Load(), last)
}

// latestSeq is the log's newest seq, 0 while it is empty, read without a drain.
func latestSeq(t *testing.T, ctx context.Context, pool *store.Pool) int64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(ctx, `select coalesce(max(seq), 0) from delivery_changes`).Scan(&seq); err != nil {
		t.Fatalf("read the log's head: %v", err)
	}
	return seq
}

// directPullRequestInsert is a build before this one's write of a pull request, one statement whose
// change trigger inserts into delivery_changes under the change log's lock, held to its commit.
const directPullRequestInsert = `
	insert into delivery_pull_requests (repo, number, title, url, author, merged_at, partial)
	values ('acme/widgets', $1::int, 'feat: a previous build', 'https://github.com/acme/widgets/pull/' || $1::text, 'octocat', now(), true)`

// cursorReads is a reader of the log that reads after its cursor at each call, and answers every
// change it has read, in the order read.
type cursorReads struct {
	cursor int64
	read   []Change
}

func (r *cursorReads) next(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	changes, err := ChangesSince(ctx, pool, r.cursor, 1000)
	if err != nil {
		t.Fatalf("read the log after seq %d: %v", r.cursor, err)
	}
	if n := len(changes); n > 0 {
		r.cursor = changes[n-1].Seq
	}
	r.read = append(r.read, changes...)
}

// requireNoSkip fails t unless the reader's reads, in order, are exactly the log after from:
// a cursor that skipped a row would have read past a seq whose row committed only later.
func (r *cursorReads) requireNoSkip(t *testing.T, ctx context.Context, pool *store.Pool, from int64) []Change {
	t.Helper()
	whole, err := ChangesSince(ctx, pool, from, 1000)
	if err != nil {
		t.Fatalf("read the whole log after seq %d: %v", from, err)
	}
	same := len(whole) == len(r.read)
	for i := 0; same && i < len(whole); i++ {
		same = whole[i].Seq == r.read[i].Seq
	}
	if !same {
		seqs := func(changes []Change) []int64 {
			out := make([]int64, len(changes))
			for i, change := range changes {
				out[i] = change.Seq
			}
			return out
		}
		t.Errorf("the reader read seqs %v from its cursor, and the log holds %v: its cursor skipped a row", seqs(r.read), seqs(whole))
	}
	return whole
}

// TestAPreviousBuildDirectInsertAndTheDrainTakeTurns: a write of a build before this one, on a
// connection that sends no changeLogSetting, inserts its change row into delivery_changes and takes
// the change log's lock last, in its statement, holding its row; this build's drain takes the lock
// first, before its transaction begins, holding no row of the delivery tables. They take turns on
// the lock with no deadlock, in either order: while the previous build's write holds the lock, the
// drain waits for it outside any transaction and a second write of that build queues too; while
// the drain holds the lock and waits for a pending row another transaction holds (the rename
// pass's outbox line holds such rows, taking no change log lock), a previous build's write queues
// behind it. Every write lands, every pending row is moved once, and a reader reading after its
// cursor between the commits reads every row the log holds, in seq order: no seq is drawn below
// one a reader has passed.
func TestAPreviousBuildDirectInsertAndTheDrainTakeTurns(t *testing.T) {
	t.Parallel()
	merged := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	writePending := func(t *testing.T, ctx context.Context, pool *store.Pool, first int) {
		t.Helper()
		for n := first; n < first+3; n++ {
			if err := UpsertPullRequest(ctx, pool, changeTestPR(n, merged, fmt.Sprintf("feat: pending %d", n))); err != nil {
				t.Fatalf("write pull request %d: %v", n, err)
			}
		}
		if pending, _ := changeRows(t, ctx, pool, ChangeKindPullRequest, "acme/widgets", fmt.Sprint(first)); pending != 1 {
			t.Fatalf("this build's write of pull request %d left %d rows in the outbox, want 1", first, pending)
		}
	}
	requireRefsOnce := func(t *testing.T, whole []Change, refs ...string) map[string]int64 {
		t.Helper()
		seqs := map[string]int64{}
		for _, change := range whole {
			if _, twice := seqs[change.Ref]; twice {
				t.Errorf("the log holds %s twice", change.Ref)
			}
			seqs[change.Ref] = change.Seq
		}
		for _, ref := range refs {
			if _, ok := seqs[ref]; !ok {
				t.Errorf("the log holds no change of %s (it holds %v)", ref, seqs)
			}
		}
		return seqs
	}

	t.Run("the previous build holds the lock first", func(t *testing.T) {
		t.Parallel()
		shared, ctx := deliveryTestPool(t)
		pool := wideTestPool(t, shared)
		if _, err := DrainPending(ctx, pool); err != nil {
			t.Fatalf("drain the seed's changes: %v", err)
		}
		before := latestSeq(t, ctx, pool)
		writePending(t, ctx, pool, 600)
		previous := previousBuildPool(t, pool)
		reader := &cursorReads{cursor: before}

		first, err := previous.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = first.Rollback(context.Background()) }()
		if _, err := first.Exec(ctx, directPullRequestInsert, 501); err != nil {
			t.Fatalf("the previous build's first write: %v", err)
		}
		var holds bool
		if err := first.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'
			and classid = $1 and objid = $2 and objsubid = 2 and granted)`, changeLockClass, changeLockObject).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		if !holds {
			t.Fatal("the previous build's write holds no change log lock: its connection routes to the outbox, so it is no previous build's write")
		}
		drained := goTimed(func() error {
			n, err := DrainPending(ctx, pool)
			if err == nil && n != 3 {
				err = fmt.Errorf("the drain moved %d rows, want the 3 pending", n)
			}
			return err
		})
		storetest.WaitForLockWaiters(t, first, 1)
		second := goTimed(func() error {
			tx, err := previous.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, directPullRequestInsert, 502); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
		storetest.WaitForLockWaiters(t, first, 2)
		reader.next(t, ctx, pool)
		if err := first.Commit(ctx); err != nil {
			t.Fatalf("commit the previous build's first write: %v", err)
		}
		reader.next(t, ctx, pool)
		drainAnswer := testwait.Receive(t, "the drain to answer", drained)
		reader.next(t, ctx, pool)
		secondAnswer := testwait.Receive(t, "the previous build's second write to answer", second)
		requireNotDeadlocked(t, "the drain", drainAnswer.err)
		requireNotDeadlocked(t, "the previous build's second write", secondAnswer.err)
		if t.Failed() {
			return
		}
		reader.next(t, ctx, pool)
		whole := reader.requireNoSkip(t, ctx, pool, before)
		seqs := requireRefsOnce(t, whole, "501", "502", "600", "601", "602")
		for _, ref := range []string{"502", "600", "601", "602"} {
			if seqs[ref] <= seqs["501"] {
				t.Errorf("%s took seq %d, at or below the first write's %d, which held the lock first", ref, seqs[ref], seqs["501"])
			}
		}
		t.Logf("seqs %v: the previous build's first write, then the drain and its second write in turn", seqs)
	})

	t.Run("the drain holds the lock first", func(t *testing.T) {
		t.Parallel()
		shared, ctx := deliveryTestPool(t)
		pool := wideTestPool(t, shared)
		if _, err := DrainPending(ctx, pool); err != nil {
			t.Fatalf("drain the seed's changes: %v", err)
		}
		before := latestSeq(t, ctx, pool)
		writePending(t, ctx, pool, 700)
		previous := previousBuildPool(t, pool)
		reader := &cursorReads{cursor: before}

		blocker, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = blocker.Rollback(context.Background()) }()
		if _, err := blocker.Exec(ctx, `select id from delivery_changes_pending order by id limit 1 for update`); err != nil {
			t.Fatalf("hold the lowest pending row: %v", err)
		}
		drained := goTimed(func() error {
			n, err := DrainPending(ctx, pool)
			if err == nil && n != 3 {
				err = fmt.Errorf("the drain moved %d rows, want the 3 pending", n)
			}
			return err
		})
		storetest.WaitForLockWaiters(t, blocker, 1)
		var drainHolds bool
		if err := blocker.QueryRow(ctx, `select exists (select 1 from pg_locks where locktype = 'advisory'
			and classid = $1 and objid = $2 and objsubid = 2 and granted
			and database = (select oid from pg_database where datname = current_database()))`, changeLockClass, changeLockObject).Scan(&drainHolds); err != nil {
			t.Fatal(err)
		}
		if !drainHolds {
			t.Fatal("the drain waits for the pending row holding no change log lock")
		}
		write := goTimed(func() error {
			tx, err := previous.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, directPullRequestInsert, 801); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
		testwait.Until(t, "the previous build's write to queue for the change log's lock the drain holds", func() (int, bool) {
			var queued int
			if err := blocker.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory'
				and classid = $1 and objid = $2 and objsubid = 2 and not granted
				and database = (select oid from pg_database where datname = current_database())`, changeLockClass, changeLockObject).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			return queued, queued >= 1
		})
		reader.next(t, ctx, pool)
		if err := blocker.Rollback(ctx); err != nil {
			t.Fatalf("let the pending row go: %v", err)
		}
		drainAnswer := testwait.Receive(t, "the drain to answer", drained)
		reader.next(t, ctx, pool)
		writeAnswer := testwait.Receive(t, "the previous build's write to answer", write)
		requireNotDeadlocked(t, "the drain", drainAnswer.err)
		requireNotDeadlocked(t, "the previous build's write", writeAnswer.err)
		if t.Failed() {
			return
		}
		reader.next(t, ctx, pool)
		whole := reader.requireNoSkip(t, ctx, pool, before)
		seqs := requireRefsOnce(t, whole, "700", "701", "702", "801")
		for _, ref := range []string{"700", "701", "702"} {
			if seqs[ref] >= seqs["801"] {
				t.Errorf("%s took seq %d, at or above the previous build's write's %d, which queued behind the drain", ref, seqs[ref], seqs["801"])
			}
		}
		t.Logf("seqs %v: the drain, then the previous build's write", seqs)
	})
}

// TestTheDrainWaitsForTheChangeLogLockOutsideItsTransaction: another session holds the change
// log's lock past several of the drain's session-level tries (storetest.HoldPastTries, HeldWaitSpan)
// while a change is pending. Every sample of the drain's backend shows it waiting on the hold's
// statement (ChangeLogKey's Session), with no transaction older than one try, and pg_locks shows
// the waiting request and the drain's protected write, its delete of the pending row and its
// insert into the log, in different virtualtransactions. Once the lock is let go the drain moves
// the row. At a build before this one (the control) the drain waits inside its statement's
// transaction, which the samples see open for the whole hold.
func TestTheDrainWaitsForTheChangeLogLockOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := DrainPending(ctx, pool); err != nil {
		t.Fatalf("drain the seed's changes: %v", err)
	}
	if _, err := pool.Exec(ctx, `select delivery_change_log_pending('issue_facts', null, 'HELD', 'HELD-1', null, null)`); err != nil {
		t.Fatalf("record a pending change: %v", err)
	}
	type drained struct {
		moved int64
		err   error
	}
	key := ChangeLogKey()
	answer, samples := storetest.HoldPastTries(t, &store.Store{Pool: pool}, 0, storetest.HeldKey(key), func() drained {
		moved, err := DrainPending(ctx, pool)
		return drained{moved, err}
	})
	if answer.err != nil || answer.moved != 1 {
		t.Fatalf("the drain once the lock was let go moved %d, %v; want the one pending change", answer.moved, answer.err)
	}
	samples.RequireOutside(t, key.Session)
	if pending, logged := changeRows(t, ctx, pool, ChangeKindIssueFacts, "HELD", "HELD-1"); pending != 0 || logged != 1 {
		t.Errorf("after the drain the change is %d rows in the outbox and %d in the log, want none and one", pending, logged)
	}
}
