//go:build testhooks

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

type turnProcess struct {
	t    *testing.T
	name string
	pool *Pool
}

type turnCounts struct{ inMemory, inLine, loading, working, kept int }

type turnWriteResult struct {
	what string
	tx   pgx.Tx
	err  error
}

const turnTestPool = 12

var refusingTurnLimits = TurnLimits{Wait: 10 * time.Second, Requests: 32, Places: defaultTurnLimits.Places}

func newTurnProcess(t *testing.T, database *Store, name string, limits TurnLimits) *turnProcess {
	t.Helper()
	return newTracedTurnProcess(t, database, name, limits, nil)
}

func newTracedTurnProcess(t *testing.T, database *Store, name string, limits TurnLimits, tracer pgx.QueryTracer) *turnProcess {
	t.Helper()
	return newTurnProcessWith(t, database, name, limits, func(config *pgxpool.Config) {
		if tracer != nil {
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, tracer)
		}
	})
}

// newTurnProcessWith is newTurnProcess whose pool's configuration edit changes first.
func newTurnProcessWith(t *testing.T, database *Store, name string, limits TurnLimits, edit func(*pgxpool.Config)) *turnProcess {
	t.Helper()
	config := database.Pool.Config()
	edit(config)
	config.MaxConns, config.MinConns, config.MinIdleConns = turnTestPool, 0, 0
	config.ConnConfig.RuntimeParams["application_name"] = name
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool of %s: %v", name, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the connections of "+name+" to come back, so its pool closes", opened.Close)
	})
	pool := NewPool(opened)
	pool.turns.limits = limits
	return &turnProcess{t: t, name: name, pool: pool}
}

func (p *turnProcess) counts() turnCounts {
	p.pool.turns.mu.Lock()
	defer p.pool.turns.mu.Unlock()
	seen := map[*turn]bool{}
	var counts turnCounts
	for _, turns := range p.pool.turns.byLock {
		for _, writer := range turns {
			if seen[writer] {
				continue
			}
			seen[writer] = true
			switch writer.state {
			case turnWaiting:
				switch {
				case writer.kept:
					counts.kept++
				case writer.step || len(writer.waits) == len(writer.order):
					counts.inMemory++
				}
			case turnInLine:
				counts.inLine++
			case turnWorking:
				counts.working++
			case turnLoading:
				counts.loading++
			case turnTrying:
			}
		}
	}
	return counts
}

func (p *turnProcess) awaitCounts(what string, want turnCounts) {
	p.t.Helper()
	testwait.Until(p.t, fmt.Sprintf("%s: %+v in %s", what, want, p.name), func() (turnCounts, bool) {
		got := p.counts()
		return got, got == want
	})
}

func (p *turnProcess) connections() int32 { return p.pool.Stat().AcquiredConns() }

func (p *turnProcess) requireNobodyLeft() {
	p.t.Helper()
	testwait.Eventually(p.t, "every writer of "+p.name+" to leave the queue", func() bool {
		p.pool.turns.mu.Lock()
		defer p.pool.turns.mu.Unlock()
		return len(p.pool.turns.byLock) == 0 && len(p.pool.turns.loads) == 0 && p.pool.turns.places == 0 && p.pool.turns.onRequests == 0
	})
}

func turnBackground(t *testing.T) context.Context {
	return poolguard.ForConcurrentWorker(testwait.Context(t))
}

func turnRequestContext(t *testing.T) context.Context { return WithTurnRequest(turnBackground(t)) }

func lockEach(owners ...Owner) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		for _, owner := range owners {
			if err := LockOwner(ctx, tx, owner); err != nil {
				return fmt.Errorf("lock in the opening: %w", err)
			}
		}
		return nil
	}
}

func writeAndLockEach(owners ...Owner) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set title = title where false`)
		return errors.Join(err, lockEach(owners...)(ctx, tx))
	}
}

func (p *turnProcess) start(ctx context.Context, what string, opening func(context.Context, pgx.Tx) error) <-chan turnWriteResult {
	result := make(chan turnWriteResult, 1)
	go func() {
		tx, err := p.pool.BeginInTurn(ctx, opening)
		result <- turnWriteResult{what: what, tx: tx, err: err}
	}()
	return result
}

func (p *turnProcess) granted(result <-chan turnWriteResult, what string) pgx.Tx {
	p.t.Helper()
	got := testwait.Receive(p.t, what+" to get its turn", result)
	if got.err != nil {
		p.t.Fatalf("%s: %v", what, got.err)
	}
	return got.tx
}

func (p *turnProcess) begin(ctx context.Context, what string, owners ...Owner) pgx.Tx {
	p.t.Helper()
	return p.granted(p.start(ctx, what, lockEach(owners...)), what)
}

func requireTurnCommit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit a write: %v", err)
	}
}

func holdOutside(t *testing.T, database *Store, owners ...Owner) (release func()) {
	t.Helper()
	return takeOutside(t, database, func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owners...) })
}

func takeOutside(t *testing.T, database *Store, take func(ctx context.Context, tx pgx.Tx) error) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the other process's transaction: %v", err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	t.Cleanup(release)
	if err := take(context.Background(), tx); err != nil {
		t.Fatalf("lock in the other process: %v", err)
	}
	return release
}

func turnIssues(count int) []Owner {
	owners := make([]Owner, count)
	for index := range owners {
		owners[index] = IssueOwner(fmt.Sprintf("TRN-%d", index+1))
	}
	return owners
}

func commitEach(t *testing.T, process *turnProcess, writers []<-chan turnWriteResult) {
	t.Helper()
	var done sync.WaitGroup
	for _, writer := range writers {
		done.Go(func() {
			got := <-writer
			if got.err != nil {
				t.Errorf("%s: %v", got.what, got.err)
				return
			}
			if err := got.tx.Commit(context.Background()); err != nil {
				t.Errorf("commit %s: %v", got.what, err)
			}
		})
	}
	testwait.Returns(t, "each writer of "+process.name+" to finish", done.Wait)
}

func TestWritersBehindAWriterOfTheirProcessHoldNoConnection(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-memory", defaultTurnLimits)
	holder := process.begin(turnRequestContext(t), "the holder", issues[0])
	var writers []<-chan turnWriteResult
	for index := range 30 {
		writers = append(writers, process.start(turnRequestContext(t), fmt.Sprintf("writer %d", index), lockEach(issues[0])))
	}
	process.awaitCounts("30 writers behind the holder", turnCounts{inMemory: 30, working: 1})
	if got := process.connections(); got != 1 {
		t.Errorf("%d connections are in use while one writer works, want 1", got)
	}
	requireTurnCommit(t, process.begin(turnRequestContext(t), "a write to a free issue", issues[1]))
	requireTurnCommit(t, holder)
	commitEach(t, process, writers)
	process.requireNobodyLeft()
}

func TestOneWriterStandsInLineForALockOfAnotherProcess(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-in-line", defaultTurnLimits)
	release := holdOutside(t, database, issues...)
	var writers []<-chan turnWriteResult
	for index := range 30 {
		writers = append(writers, process.start(turnRequestContext(t), fmt.Sprintf("writer %d", index), lockEach(issues[0])))
	}
	process.awaitCounts("30 writers behind another process", turnCounts{inMemory: 29, inLine: 1})
	awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
	release()
	commitEach(t, process, writers)
	process.requireNobodyLeft()
}

func backendsAtAnAdvisoryLock(t *testing.T, database *Store, name string) int {
	t.Helper()
	var waiting int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
		where datname = current_database() and application_name = $1 and `+lockwaittest.WaitingOn("advisory"), name).Scan(&waiting); err != nil {
		t.Fatalf("count the backends at a lock: %v", err)
	}
	return waiting
}

func awaitBackendsAtAnAdvisoryLock(t *testing.T, database *Store, name string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d backends of %s to wait at a lock", want, name), func() (int, bool) {
		got := backendsAtAnAdvisoryLock(t, database, name)
		return got, got == want
	})
}

func TestBusyOwnersShareEightPlacesAndANinthStillGetsItsTurn(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(10)
	process := newTurnProcess(t, database, "turn-places", defaultTurnLimits)
	releaseEight, releaseNinth := holdOutside(t, database, issues[:8]...), holdOutside(t, database, issues[8])
	var writers []<-chan turnWriteResult
	for _, issue := range issues[:8] {
		writers = append(writers, process.start(turnRequestContext(t), "the writer of "+issue.Key, lockEach(issue)))
	}
	process.awaitCounts("a writer in line for each of eight issues", turnCounts{inLine: 8})
	ninth := process.start(turnRequestContext(t), "the writer of the ninth issue", lockEach(issues[8]))
	testwait.Eventually(t, "the ninth writer to have tried", func() bool {
		process.pool.turns.mu.Lock()
		defer process.pool.turns.mu.Unlock()
		waiting := process.pool.turns.byLock[turnLock{owner: issues[8]}]
		return len(waiting) == 1 && waiting[0].waits[turnLock{owner: issues[8]}]
	})
	awaitBackendsAtAnAdvisoryLock(t, database, process.name, 8)
	requireTurnCommit(t, process.begin(turnRequestContext(t), "a write to a free issue", issues[9]))
	releaseNinth()
	requireTurnCommit(t, process.granted(ninth, "the writer of the ninth issue"))
	process.awaitCounts("the eight still in line", turnCounts{inLine: 8})
	releaseEight()
	commitEach(t, process, writers)
	process.requireNobodyLeft()
}

func TestAWriterInLineGivesAllBackWhenItLearnsOfABusyLock(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-learns", defaultTurnLimits)
	release := holdOutside(t, database, issues[0])
	both := process.start(turnRequestContext(t), "the writer of both issues", lockEach(issues...))
	process.awaitCounts("the writer in line for the first issue", turnCounts{inLine: 1})
	holder := process.begin(turnRequestContext(t), "the holder of the second issue", issues[1])
	release()
	process.awaitCounts("the writer in memory for the second issue", turnCounts{inMemory: 1, working: 1})
	if got := process.connections(); got != 1 {
		t.Errorf("%d connections are in use, want the holder's alone", got)
	}
	holdOutside(t, database, issues[0])()
	later := process.start(turnRequestContext(t), "a later writer of the second issue", lockEach(issues[1]))
	process.awaitCounts("both writers in memory", turnCounts{inMemory: 2, working: 1})
	requireTurnCommit(t, holder)
	first := process.granted(both, "the writer of both issues")
	process.awaitCounts("the later writer still behind the earlier one", turnCounts{inMemory: 1, working: 1})
	requireTurnCommit(t, first)
	requireTurnCommit(t, process.granted(later, "the later writer"))
	process.requireNobodyLeft()
}

func TestAWriterWaitsForATurnThatIsHeldPastItsCommit(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-held", defaultTurnLimits)
	release := holdOutside(t, database, issues[0])
	both := process.start(turnRequestContext(t), "the writer of both issues", lockEach(issues...))
	process.awaitCounts("the writer in line for the first issue", turnCounts{inLine: 1})
	publishing := process.begin(turnRequestContext(t), "the writer that publishes", issues[1])
	published := HoldTurn(publishing)
	requireTurnCommit(t, publishing)
	release()
	process.awaitCounts("the writer in memory until the publish is over", turnCounts{inMemory: 1, working: 1})
	if got := process.connections(); got != 0 {
		t.Errorf("%d connections are in use during the publish, want none", got)
	}
	published()
	requireTurnCommit(t, process.granted(both, "the writer of both issues"))
	process.requireNobodyLeft()
}

func TestTheNextWriterGoesHoweverATurnEnds(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	for _, end := range []struct {
		name string
		run  func(t *testing.T, process *turnProcess, waiting func())
	}{
		{"the waiting writer before it leaves", func(t *testing.T, process *turnProcess, waiting func()) {
			holder := process.begin(turnRequestContext(t), "the holder", issues[0])
			leaving, leave := context.WithCancel(turnRequestContext(t))
			left := process.start(leaving, "the writer that leaves", lockEach(issues[0]))
			process.awaitCounts("the writer that leaves", turnCounts{inMemory: 1, working: 1})
			waiting()
			leave()
			if got := testwait.Receive(t, "the writer to leave", left); !errors.Is(got.err, context.Canceled) {
				t.Errorf("the writer that left got %v, want context.Canceled", got.err)
			}
			requireTurnCommit(t, holder)
		}},
		{"its commit fails", func(t *testing.T, process *turnProcess, waiting func()) {
			holder := process.begin(turnRequestContext(t), "the holder", issues[0])
			if _, err := holder.Exec(context.Background(), `select 1/0`); err == nil {
				t.Fatal("the statement that breaks the transaction succeeded")
			}
			waiting()
			if err := holder.Commit(context.Background()); err == nil {
				t.Error("the commit of a broken transaction succeeded")
			}
		}},
		{"its handler panics", func(t *testing.T, process *turnProcess, waiting func()) {
			defer func() { _ = recover() }()
			holder := process.begin(turnRequestContext(t), "the holder", issues[0])
			defer func() { _ = holder.Rollback(context.Background()) }()
			waiting()
			panic("the handler")
		}},
		{"its opening panics", func(t *testing.T, process *turnProcess, waiting func()) {
			defer func() { _ = recover() }()
			_, _ = process.pool.BeginInTurn(turnRequestContext(t), func(ctx context.Context, tx pgx.Tx) error {
				if err := LockOwner(ctx, tx, issues[0]); err != nil {
					return err
				}
				waiting()
				panic("the opening")
			})
		}},
		{"its publish panics after the commit", func(t *testing.T, process *turnProcess, waiting func()) {
			defer func() { _ = recover() }()
			holder := process.begin(turnRequestContext(t), "the holder", issues[0])
			defer HoldTurn(holder)()
			waiting()
			requireTurnCommit(t, holder)
			panic("the publish")
		}},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, database, "turn-ends "+strings.Fields(end.name)[1], defaultTurnLimits)
			issue := issues[0]
			var next <-chan turnWriteResult
			end.run(t, process, func() {
				next = process.start(turnRequestContext(t), "the next writer", lockEach(issue))
				testwait.Eventually(t, "the next writer to wait", func() bool {
					counts := process.counts()
					return counts.inMemory+counts.inLine > 0
				})
			})
			requireTurnCommit(t, process.granted(next, "the next writer"))
			process.requireNobodyLeft()
		})
	}
}

//nolint:paralleltest // the cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestAWriterInLineEndsWithItsClientAndTheNextGoes(t *testing.T) {
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-client-leaves", defaultTurnLimits)
	release := holdOutside(t, database, issues[0])
	request := aborttest.Serve(t, func(ctx context.Context) error {
		tx, err := process.pool.BeginInTurn(WithTurnRequest(ctx), lockEach(issues[0]))
		if err == nil {
			err = errors.Join(errors.New("the writer got its turn"), tx.Rollback(context.Background()))
		}
		return err
	})
	testwait.Eventually(t, "Postgres to hold the writer's statement at the lock", func() bool {
		return backendsAtAnAdvisoryLock(t, database, process.name) == 1
	})
	next := process.start(turnRequestContext(t), "the next writer", lockEach(issues[0]))
	process.awaitCounts("the next writer behind the one in line", turnCounts{inMemory: 1, inLine: 1})
	request.End()
	if err := request.Answer(t, "the writer whose client left"); !cancelRequested(err) {
		t.Errorf("the writer whose client left the line answered %v, want the cancel of its statement", err)
	}
	release()
	requireTurnCommit(t, process.granted(next, "the next writer"))
	process.requireNobodyLeft()
}

func TestTheRanksOfTheOwnersFollowThePublishedLockOrder(t *testing.T) {
	t.Parallel()
	kinds := slices.Collect(maps.Keys(turnRanks))
	place := func(kind OwnerKind) int { return slices.Index(advisorystore.Order, "owner-lock/"+string(kind)) }
	slices.SortFunc(kinds, func(a, b OwnerKind) int { return cmp.Compare(turnRanks[a], turnRanks[b]) })
	if len(kinds) != 3 || slices.Contains([]int{place(kinds[0]), place(kinds[1]), place(kinds[2])}, -1) {
		t.Fatalf("the ranks are of %v, want the three kinds of owner of the published order", kinds)
	}
	if !slices.IsSortedFunc(kinds, func(a, b OwnerKind) int { return cmp.Compare(place(a), place(b)) }) {
		t.Errorf("a writer takes its owners in the order %v, and the published lock order is another", kinds)
	}
	if tree := slices.Index(advisorystore.Order, "dependency-tree"); tree == -1 || tree > place(kinds[0]) || turnRankTree >= turnRanks[kinds[0]] {
		t.Errorf("a writer takes its issue trees at rank %d of its turn and place %d of the published order, want both before its first owner's (%d, %d)",
			turnRankTree, tree, turnRanks[kinds[0]], place(kinds[0]))
	}
}

func TestWritersOfSeveralLocksNeverStopEachOther(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(3)
	owners := append(issues, ArtifactOwner("00000000-0000-0000-0000-000000000001"), ProjectOwner("TRN"))
	limits := defaultTurnLimits
	limits.Places = 2
	processes := []*turnProcess{
		newTurnProcess(t, database, "turn-order-1", limits), newTurnProcess(t, database, "turn-order-2", limits),
	}
	var working [2][5]atomic.Int32
	var done sync.WaitGroup
	for index, process := range processes {
		for worker := range 6 {
			done.Go(func() {
				random := rand.New(rand.NewPCG(uint64(index), uint64(worker)))
				for range 25 {
					picked := random.Perm(len(owners))[:1+random.IntN(3)]
					wanted := make([]Owner, len(picked))
					for at, owner := range picked {
						wanted[at] = owners[owner]
					}
					ctx := turnBackground(t)
					if worker%2 == 0 {
						ctx = WithTurnRequest(ctx)
					}
					tx, err := process.pool.BeginInTurn(ctx, lockEach(wanted...))
					if err != nil {
						t.Errorf("a writer of %v in %s: %v", lockKeys(wanted), process.name, err)
						return
					}
					for _, owner := range picked {
						if at := working[index][owner].Add(1); at != 1 {
							t.Errorf("%d writers of %s work on %s at once", at, process.name, owners[owner].LockKey())
						}
					}
					for _, owner := range picked {
						working[index][owner].Add(-1)
					}
					if err := tx.Commit(context.Background()); err != nil {
						t.Errorf("commit a write to %v: %v", lockKeys(wanted), err)
					}
				}
			})
		}
	}
	testwait.Returns(t, "each writer to finish", done.Wait)
	for _, process := range processes {
		process.requireNobodyLeft()
	}
}

const cancelTurnWait = `select xact_start, pg_cancel_backend(pid) from pg_stat_activity
	where datname = current_database() and application_name = $1 and wait_event_type = 'Lock' and wait_event = 'advisory' and xact_start > $2`

func (p *turnProcess) cancelWait(database *Store, after time.Time) (began time.Time, cancelled bool) {
	p.t.Helper()
	err := database.Pool.QueryRow(context.Background(), cancelTurnWait, p.name, after).Scan(&began, &cancelled)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		p.t.Fatalf("cancel the statement of the waiting writer: %v", err)
	}
	return began, cancelled
}

func (p *turnProcess) cancelWaitAfter(database *Store, writer <-chan turnWriteResult, before time.Time) (began time.Time) {
	p.t.Helper()
	return testwait.Until(p.t, "the writer to stand in PostgreSQL's line in a new transaction", func() (time.Time, bool) {
		select {
		case got := <-writer:
			p.t.Fatalf("the writer ended while another process held its lock: %v", got.err)
		default:
		}
		return p.cancelWait(database, before)
	})
}

func TestACancelFromOutsideEndsNoWaitInLine(t *testing.T) {
	t.Parallel()
	limits := refusingTurnLimits
	limits.Wait = time.Minute
	for _, test := range []struct {
		name    string
		limits  TurnLimits
		context func(*testing.T) context.Context
	}{
		{"of a request with a limit", limits, turnRequestContext},
		{"of a write without a limit", defaultTurnLimits, turnBackground},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(1)
			process := newTurnProcess(t, database, "turn-cancelled", test.limits)
			release := holdOutside(t, database, issues...)
			writer := process.start(test.context(t), "the writer", lockEach(issues...))
			first := process.cancelWaitAfter(database, writer, time.Time{})
			process.cancelWaitAfter(database, writer, first)
			release()
			requireTurnCommit(t, process.granted(writer, "the writer whose wait was cancelled twice"))
			process.requireNobodyLeft()
		})
	}
}

type contextEndsWithTheWait struct {
	stepSight
	end context.CancelFunc
}

func (c *contextEndsWithTheWait) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	if ReadSQLState(data.Err).Is(pgerrcode.QueryCanceled) {
		c.end()
	}
}

func TestAWriteWhoseContextEndsAsPostgresEndsItsWaitEndsWithTheContext(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := refusingTurnLimits
	limits.Wait = time.Minute
	ctx, end := context.WithCancel(turnRequestContext(t))
	defer end()
	process := newTracedTurnProcess(t, database, "turn-ended-twice", limits, &contextEndsWithTheWait{end: end})
	holdOutside(t, database, issues...)
	writer := process.start(ctx, "the write", lockEach(issues...))
	got := testwait.Until(t, "the write to end with its wait", func() (turnWriteResult, bool) {
		process.cancelWait(database, time.Time{})
		select {
		case got := <-writer:
			return got, true
		default:
			return turnWriteResult{}, false
		}
	})
	if !errors.Is(got.err, context.Canceled) {
		t.Errorf("the write ended with %v, want the end of its context", got.err)
	}
	process.requireNobodyLeft()
}

func TestAWaitThatIsCancelledAgainAndAgainStillEndsAtItsLimit(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := refusingTurnLimits
	limits.Wait = 5 * time.Second
	process := newTurnProcess(t, database, "turn-cancelled-often", limits)
	holdOutside(t, database, issues...)
	began, stood, last := time.Now(), 0, time.Time{}
	writer := process.start(turnRequestContext(t), "the writer", lockEach(issues...))
	got := testwait.Until(t, "the writer to be refused at its limit", func() (turnWriteResult, bool) {
		if at, cancelled := process.cancelWait(database, last); cancelled {
			last = at
			stood++
		}
		select {
		case got := <-writer:
			return got, true
		default:
			return turnWriteResult{}, false
		}
	})
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Full || refusal.Owner != issues[0] {
		t.Errorf("the writer got %v, want a refusal that names %s", got.err, issues[0].Key)
	}
	if took := time.Since(began); took < limits.Wait {
		t.Errorf("the writer was refused after %s, want it to have waited %s", took, limits.Wait)
	}
	if stood < 2 {
		t.Errorf("the writer stood in line in %d transactions, want it to have stood again after a cancel", stood)
	}
	process.requireNobodyLeft()
}

func TestARefusedWriterFreesTheWritersBehindIt(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(3)
	limits := defaultTurnLimits
	limits.Wait = time.Second
	process := newTurnProcess(t, database, "turn-refused", limits)
	holdOutside(t, database, issues[0])
	refused := process.start(turnRequestContext(t), "the writer of the first two issues", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwners(ctx, tx, issues[0], issues[1])
	})
	process.awaitCounts("the first writer in line", turnCounts{inLine: 1})
	second := process.start(turnBackground(t), "the writer of the last two issues", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwners(ctx, tx, issues[1], issues[2])
	})
	process.awaitCounts("the second writer behind it", turnCounts{inLine: 1, inMemory: 1})
	third := process.start(turnBackground(t), "the writer of the last issue", lockEach(issues[2]))
	process.awaitCounts("the third writer behind the second", turnCounts{inLine: 1, inMemory: 2})
	got := testwait.Receive(t, "the first writer to be refused", refused)
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Full || refusal.Owner.Kind != OwnerIssue {
		t.Fatalf("the first writer got %v, want a refusal that names a busy issue", got.err)
	}
	requireTurnCommit(t, process.granted(second, "the writer of the last two issues"))
	requireTurnCommit(t, process.granted(third, "the writer of the last issue"))
	process.requireNobodyLeft()
}

func TestARequestBehindALockThatAllShareIsRefusedAtItsLimit(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	limits := defaultTurnLimits
	limits.Wait = time.Second
	process := newTurnProcess(t, database, "turn-shared-lock", limits)
	shared := AdvisoryLock{Key: "hashtextextended('turn-test:' || $1, 0)", Arg: "all"}
	opening := func(owner Owner) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			if err := LockAdvisory(ctx, tx, shared); err != nil {
				return err
			}
			return LockOwner(ctx, tx, owner)
		}
	}
	committed := turnRequestContext(t)
	requireTurnCommit(t, process.granted(process.start(committed, "the first step of the committed request", writeAndLockEach(issues[1])), "the first step of the committed request"))
	release := holdOutside(t, database, issues[0])
	stuck := process.start(committed, "the committed request", opening(issues[0]))
	process.awaitCounts("the committed request in line", turnCounts{inLine: 1})
	began := time.Now()
	got := testwait.Receive(t, "the request of the other issue to be refused", process.start(turnRequestContext(t), "the request", opening(issues[1])))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Full || refusal.Owner != (Owner{}) {
		t.Fatalf("the request behind the shared lock got %v, want a refusal that names no owner", got.err)
	}
	if waited := time.Since(began); waited < limits.Wait {
		t.Errorf("the request was refused after %s, before its limit of %s", waited, limits.Wait)
	}
	process.awaitCounts("the committed request still in line past the limit", turnCounts{inLine: 1})
	release()
	requireTurnCommit(t, process.granted(stuck, "the committed request"))
	requireTurnCommit(t, process.granted(process.start(turnRequestContext(t), "the request again", opening(issues[1])), "the request again"))
	process.requireNobodyLeft()
}

func TestTheLimitCountsOverEveryLockAndTransactionOfARequest(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	holdOutside(t, database, issues...)
	const wait = time.Second
	for _, limit := range []struct {
		name         string
		process, own time.Duration
	}{
		{"the process's", wait, 0},
		{"the caller's own, where the process has none", 0, wait},
		{"the caller's own, shorter than the process's", time.Minute, wait},
		{"the process's, shorter than the caller's own", wait, time.Minute},
	} {
		t.Run(limit.name, func(t *testing.T) {
			process := newTurnProcess(t, database, "turn-budget", TurnLimits{Wait: limit.process, Places: defaultTurnLimits.Places})
			request := WithTurnRequest(WithTurnWait(turnBackground(t), limit.own))
			turnRequestOf(request).noteWait(wait - time.Millisecond)
			began := time.Now()
			got := testwait.Receive(t, "the request to be refused", process.start(request, "the request", lockEach(issues[0])))
			var refusal *TurnRefusedError
			if !errors.As(got.err, &refusal) || !strings.Contains(got.err.Error(), "waited "+wait.String()+" ") {
				t.Fatalf("a request that waited out its time in an earlier transaction got %v, want a refusal that says it waited %s", got.err, wait)
			}
			if waited := time.Since(began); waited >= wait {
				t.Errorf("the request waited %s more, want what its limit left", waited)
			}
			process.requireNobodyLeft()
		})
	}
}

func TestTheRequestPastTheQueuesLengthIsRefusedAndABackgroundWriterIsNot(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := refusingTurnLimits
	limits.Wait = time.Minute
	process := newTurnProcess(t, database, "turn-full", limits)
	holder := process.begin(turnRequestContext(t), "the holder", issues[0])
	var writers []<-chan turnWriteResult
	for index := range limits.Requests {
		writers = append(writers, process.start(turnRequestContext(t), fmt.Sprintf("writer %d", index), lockEach(issues[0])))
	}
	process.awaitCounts("as many requests as may wait", turnCounts{inMemory: limits.Requests, working: 1})
	got := testwait.Receive(t, "one more request to be refused", process.start(turnRequestContext(t), "one more request", lockEach(issues[0])))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || !refusal.Full || refusal.Owner != issues[0] {
		t.Fatalf("one more request got %v, want a refusal for a full queue that names %s", got.err, issues[0].Key)
	}
	writers = append(writers, process.start(turnBackground(t), "a background writer", lockEach(issues[0])))
	process.awaitCounts("the background writer behind them", turnCounts{inMemory: limits.Requests + 1, working: 1})
	requireTurnCommit(t, holder)
	commitEach(t, process, writers)
	process.requireNobodyLeft()
}

func TestAWriterOutsideTheQueueAndWritersInItAllFinish(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-mixed", defaultTurnLimits)
	outside, err := process.pool.Begin(turnBackground(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := LockOwner(context.Background(), outside, issues[0]); err != nil {
		t.Fatal(err)
	}
	var writers []<-chan turnWriteResult
	for index := range 5 {
		writers = append(writers, process.start(turnRequestContext(t), fmt.Sprintf("writer %d", index), lockEach(issues[0])))
	}
	process.awaitCounts("one writer in line behind the writer outside the queue", turnCounts{inMemory: 4, inLine: 1})
	late := make(chan error, 1)
	go func() {
		ctx := turnBackground(t)
		tx, err := process.pool.Begin(ctx)
		if err == nil {
			err = errors.Join(LockOwner(ctx, tx, issues[0]), tx.Commit(ctx))
		}
		late <- err
	}()
	awaitBackendsAtAnAdvisoryLock(t, database, process.name, 2)
	requireTurnCommit(t, outside)
	commitEach(t, process, writers)
	if err := testwait.Receive(t, "the second writer outside the queue", late); err != nil {
		t.Errorf("the second writer outside the queue: %v", err)
	}
	process.requireNobodyLeft()
}

func TestABatchThatNamesItsOwnersWaitsForThemInMemory(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-batch", defaultTurnLimits)
	holder := process.granted(process.start(turnRequestContext(t), "the holder", lockEach(issues[1])), "the holder")
	writer := process.start(turnRequestContext(t), "the writer", func(ctx context.Context, tx pgx.Tx) error {
		return RunWrite(ctx, tx, func(batch *WriteBatch) error {
			QueueLockOwners(batch, "record", issues...)
			QueueLockOwner(batch, issues[0])
			return nil
		})
	})
	process.awaitCounts("the writer behind the holder", turnCounts{inMemory: 1, working: 1})
	requireTurnCommit(t, holder)
	requireTurnCommit(t, process.granted(writer, "the writer"))
	process.requireNobodyLeft()
}

func TestAWriterThatNeedsABusyRowHoldsNothingBetweenItsTries(t *testing.T) {
	t.Parallel()
	const row = `select id from turn_rows where id = 1 for update`
	for way, lock := range map[string]func(ctx context.Context, tx pgx.Tx) (int64, error){
		"locked alone": func(ctx context.Context, tx pgx.Tx) (int64, error) {
			tag, err := LockRows(ctx, tx, row)
			return tag.RowsAffected(), err
		},
		"locked and read": func(ctx context.Context, tx pgx.Tx) (read int64, err error) {
			err = ReadLockedRows(ctx, tx, func(pgx.CollectableRow) error {
				read++
				return nil
			}, row)
			return read, err
		},
		"locked in a batch": func(ctx context.Context, tx pgx.Tx) (id int64, err error) {
			err = RunWrite(ctx, tx, func(batch *WriteBatch) error {
				batch.QueueLockRows("lock the row", row).QueryRow(func(row pgx.Row) error { return row.Scan(&id) })
				return nil
			})
			return id, err
		},
		"locked as a lease's fence": func(ctx context.Context, tx pgx.Tx) (id int64, err error) {
			err = tx.(interface {
				LockRow(ctx context.Context, sql string, args []any, dest ...any) error
			}).LockRow(ctx, row, nil, &id)
			return id, err
		},
	} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(1)
			process := newTurnProcess(t, database, "turn-rows", defaultTurnLimits)
			if _, err := database.Pool.Exec(t.Context(), `create table turn_rows as select 1 as id`); err != nil {
				t.Fatal(err)
			}
			other, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Rollback(context.Background()) })
			if _, err := LockRows(t.Context(), other, row); err != nil {
				t.Fatalf("lock the row in the other process: %v", err)
			}
			var tries, locked atomic.Int64
			writer := process.start(turnRequestContext(t), "the writer", func(ctx context.Context, tx pgx.Tx) error {
				if err := LockOwner(ctx, tx, issues[0]); err != nil {
					return err
				}
				tries.Add(1)
				rows, err := lock(ctx, tx)
				locked.Store(rows)
				return err
			})
			testwait.Eventually(t, "the writer to try twice", func() bool { return tries.Load() >= 2 })
			if err := LockOwner(testwait.Context(t), other, issues[0]); err != nil {
				t.Fatalf("the row's holder takes the issue that the writer waits with: %v", err)
			}
			if err := other.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireTurnCommit(t, process.granted(writer, "the writer"))
			if locked.Load() != 1 {
				t.Errorf("the writer locked %d rows, want 1", locked.Load())
			}
			process.requireNobodyLeft()
		})
	}
}

func TestAWriterInLineTakesEachOtherLockWhereItsOpeningAsksForIt(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-order", defaultTurnLimits)
	project := ProjectOwner("TRN")
	links := AdvisoryLock{Key: "hashtextextended('turn-test-z:' || $1, 0)", Arg: "one"}
	settings := AdvisoryLock{Key: "hashtext('turn-test-a'), 0"}
	rank := AdvisoryLock{Key: "hashtext('turn-test-0:' || $1)", Arg: "TRN"}
	release := holdOutside(t, database, project)
	writer := process.start(turnRequestContext(t), "the writer", func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(
			LockAdvisory(ctx, tx, links),
			LockAdvisory(ctx, tx, settings),
			LockOwnersShared(ctx, tx, issues[1]),
			LockAdvisory(ctx, tx, rank),
			LockOwner(ctx, tx, issues[0]),
			LockOwner(ctx, tx, project),
		)
	})
	process.awaitCounts("the writer in line", turnCounts{inLine: 1})
	release()
	tx := process.granted(writer, "the writer")
	var stood []string
	for _, want := range process.pool.turns.knownInOrder(turnOf(tx).writer.turn) {
		stood = append(stood, fmt.Sprint(want.lock.name(), " ", want.mode == turnShared))
	}
	want := []string{
		turnLock{advisory: links}.name() + " false", turnLock{advisory: settings}.name() + " false",
		issues[0].LockKey() + " false", issues[1].LockKey() + " true",
		turnLock{advisory: rank}.name() + " false", project.LockKey() + " false",
	}
	if !slices.Equal(stood, want) {
		t.Errorf("the writer stood in line for\n%s\nwant\n%s", strings.Join(stood, "\n"), strings.Join(want, "\n"))
	}
	requireTurnCommit(t, tx)
	process.requireNobodyLeft()
}

func TestAWriterWaitsAloneForTheLockThatItTakesLast(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		limits TurnLimits
	}{{"that came just now", defaultTurnLimits}, {"that has waited long", releasingAfter(time.Millisecond)}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireWaitAloneForTheLastLock(t, test.limits)
		})
	}
}

func requireWaitAloneForTheLastLock(t *testing.T, limits TurnLimits) {
	t.Helper()
	database, issue, project := openTestStore(t), IssueOwner("TRN-1"), ProjectOwner("TRN")
	process := newTurnProcess(t, database, "turn-last", limits)
	last := AdvisoryLock{Key: "hashtext('turn-test-last:' || $1)", Arg: "TRN", Last: true}
	free := func(tx pgx.Tx) bool {
		t.Helper()
		var taken bool
		if err := tx.QueryRow(testwait.Context(t), `select pg_try_advisory_xact_lock(hashtext('turn-test-last:' || $1))`, last.Arg).Scan(&taken); err != nil {
			t.Fatalf("try the last lock in the other process: %v", err)
		}
		return taken
	}
	awaitWaiters := func(want int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d backends to wait for the last lock", want), func() (int, bool) {
			var got int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_locks, (select hashtext('turn-test-last:' || $1)::bigint as key) as last
				where locktype = 'advisory' and not granted and database = (select oid from pg_database where datname = current_database())
					and (classid::bigint << 32) | objid::bigint = last.key`, last.Arg).Scan(&got); err != nil {
				t.Fatalf("count the backends at the last lock: %v", err)
			}
			return got, got == want
		})
	}

	releaseProject := holdOutside(t, database, project)
	writer := process.start(turnRequestContext(t), "the writer", func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(LockOwner(ctx, tx, issue), LockAdvisory(ctx, tx, last), LockOwner(ctx, tx, project))
	})
	process.awaitCounts("the writer in line for the project", turnCounts{inLine: 1})
	awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
	holder, err := database.Pool.Begin(turnBackground(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if !free(holder) {
		t.Fatal("the writer holds the last lock while it stands in line for the project")
	}

	releaseProject()
	awaitWaiters(1)
	owners, err := holder.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := LockOwners(testwait.Context(t), owners, issue, project); err != nil {
		t.Fatalf("the holder of the last lock takes the owners that the writer had: %v", err)
	}
	if err := owners.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("give the owners back before the last lock: %v", err)
	}
	order := make(chan string, 2)
	go func() {
		later, err := database.Pool.Begin(turnBackground(t))
		if err != nil {
			t.Errorf("begin the transaction that comes later: %v", err)
			return
		}
		defer func() { _ = later.Rollback(context.Background()) }()
		if _, err := later.Exec(turnBackground(t), `select pg_advisory_xact_lock(hashtext('turn-test-last:' || $1))`, last.Arg); err != nil {
			t.Errorf("wait for the last lock behind the writer: %v", err)
		}
		order <- "the one that came later"
	}()
	awaitWaiters(2)
	requireTurnCommit(t, holder)
	tx := process.granted(writer, "the writer")
	order <- "the writer"
	requireTurnCommit(t, tx)
	if first := testwait.Receive(t, "the first to get the last lock", order); first != "the writer" {
		t.Errorf("%s got the last lock first, want the writer, which stood before it", first)
	}
	testwait.Receive(t, "the second to get the last lock", order)
	process.requireNobodyLeft()
}

func TestAWriterThatWaitedForItsLastLockGivesItBackWhenAnotherIsBusy(t *testing.T) {
	t.Parallel()
	database, issue := openTestStore(t), IssueOwner("TRN-1")
	process := newTurnProcess(t, database, "turn-last-back", defaultTurnLimits)
	last := AdvisoryLock{Key: "hashtext('turn-test-back:' || $1)", Arg: "TRN", Last: true}
	holder, err := database.Pool.Begin(turnBackground(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := LockAdvisory(testwait.Context(t), holder, last); err != nil {
		t.Fatal(err)
	}
	writer := process.start(turnRequestContext(t), "the writer", func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(LockOwner(ctx, tx, issue), LockAdvisory(ctx, tx, last))
	})
	process.awaitCounts("the writer in line for the last lock", turnCounts{inLine: 1})
	awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
	releaseIssue := holdOutside(t, database, issue)
	requireTurnCommit(t, holder)
	next, err := database.Pool.Begin(turnBackground(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Rollback(context.Background()) })
	if err := LockAdvisory(testwait.Context(t), next, last); err != nil {
		t.Fatalf("take the last lock once the writer found its issue busy: %v", err)
	}
	requireTurnCommit(t, next)
	releaseIssue()
	requireTurnCommit(t, process.granted(writer, "the writer"))
	process.requireNobodyLeft()
}

func TestAWriterInLineTakesItsLocksInTheOrderOfAnotherProcess(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	hashedBefore := func(order, first, second string) (before bool) {
		if err := database.Pool.QueryRow(t.Context(), `select `+order, first, second).Scan(&before); err != nil {
			t.Fatal(err)
		}
		return before
	}
	issue, project := IssueOwner("TRN-1"), ProjectOwner("TRN1")
	for number := 2; !hashedBefore("hashtext($1) < hashtext($2)", project.LockKey(), issue.LockKey()); number++ {
		project = ProjectOwner(fmt.Sprintf("TRN%d", number))
	}
	const setKey, setOrder = "hashtextextended('deploy-program-set:' || $1, 0)", "hashtextextended('deploy-program-set:' || $1, 0) < hashtextextended('deploy-program-set:' || $2, 0)"
	earlier, later := "acme/a", "acme/b1"
	for number := 2; !hashedBefore(setOrder, later, earlier); number++ {
		later = fmt.Sprintf("acme/b%d", number)
	}
	sets := func(repos ...string) func(ctx context.Context, tx pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			for _, repo := range repos {
				lock, take := AdvisoryLock{Key: setKey, Arg: repo}, advisorystore.LockDeployProgramSet(repo, advisorystore.Exclusive)
				if err := LockRegistered(ctx, tx, lock, take, advisorystore.Exclusive); err != nil {
					return err
				}
			}
			return nil
		}
	}
	for _, row := range []struct {
		name       string
		held, both func(ctx context.Context, tx pgx.Tx) error
	}{
		{"owners-of-one-call", lockEach(issue), func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, issue, project) }},
		{"locks-one-by-one", sets(later), sets(earlier, later)},
	} {
		t.Run(row.name, func(t *testing.T) {
			process, other := newTurnProcess(t, database, row.name, defaultTurnLimits), newTurnProcess(t, database, row.name+"-other", defaultTurnLimits)
			release := takeOutside(t, database, row.held)
			writer := process.start(turnRequestContext(t), "the writer of both", row.both)
			process.awaitCounts("the writer of both in line", turnCounts{inLine: 1})
			awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
			beside := make(chan error, 1)
			go func() {
				ctx := turnBackground(t)
				tx, err := other.pool.Begin(ctx)
				if err == nil {
					err = errors.Join(row.both(ctx, tx), tx.Commit(ctx))
				}
				beside <- err
			}()
			awaitBackendsAtAnAdvisoryLock(t, database, other.name, 1)
			release()
			requireTurnCommit(t, process.granted(writer, "the writer of both"))
			if err := testwait.Receive(t, "the other process's write to both", beside); err != nil {
				t.Errorf("the other process's write to both: %v", err)
			}
			process.requireNobodyLeft()
		})
	}
}

func TestWritersThatShareOneLockAndTakeAnotherAloneNeverStopEachOther(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const key = "hashtextextended('turn-test-modes:' || $1, 0)"
	pair := func(t *testing.T, hash string, name func(number int) string) (first, second int) {
		t.Helper()
		for second = 2; second < 100; second++ {
			later := false
			if err := database.Pool.QueryRow(t.Context(), "select "+strings.ReplaceAll(hash, "$1", "$1::text")+" > "+strings.ReplaceAll(hash, "$1", "$2::text"),
				name(1), name(second)).Scan(&later); err != nil {
				t.Fatal(err)
			}
			if later {
				return 1, second
			}
		}
		t.Fatal("no name after the first has a lock key before its own")
		return 0, 0
	}
	issue := func(number int) Owner { return IssueOwner(fmt.Sprintf("TRN-%d", number)) }
	arg := func(number int) string { return fmt.Sprintf("TRN-%d", number) }
	issueA, issueB := pair(t, "hashtext($1)", func(number int) string { return issue(number).LockKey() })
	argA, argB := pair(t, key, arg)
	type opening = func(context.Context, pgx.Tx) error
	for index, test := range []struct {
		name                       string
		hold, alone, oneSharedWith opening
	}{
		{
			name:  "owners of one kind",
			hold:  func(ctx context.Context, tx pgx.Tx) error { return LockOwnersShared(ctx, tx, issue(issueB)) },
			alone: func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, issue(issueA), issue(issueB)) },
			oneSharedWith: func(ctx context.Context, tx pgx.Tx) error {
				return errors.Join(LockOwnersShared(ctx, tx, issue(issueA)), LockOwner(ctx, tx, issue(issueB)))
			},
		},
		{
			name: "locks of one call",
			hold: func(ctx context.Context, tx pgx.Tx) error {
				return LockAdvisoriesShared(ctx, tx, key, []string{arg(argB)})
			},
			alone: func(ctx context.Context, tx pgx.Tx) error {
				return LockAdvisories(ctx, tx, key, []string{arg(argA), arg(argB)})
			},
			oneSharedWith: func(ctx context.Context, tx pgx.Tx) error {
				return errors.Join(LockAdvisoriesShared(ctx, tx, key, []string{arg(argA), arg(100)}), LockAdvisories(ctx, tx, key, []string{arg(argB), arg(101)}))
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, database, fmt.Sprint("turn-alone-", index), defaultTurnLimits)
			other := newTurnProcess(t, database, fmt.Sprint("turn-shared-", index), defaultTurnLimits)
			held, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			release := sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
			t.Cleanup(release)
			if err := test.hold(t.Context(), held); err != nil {
				t.Fatal(err)
			}
			alone := process.start(turnRequestContext(t), "the write that takes both alone", test.alone)
			awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
			shared := other.start(turnRequestContext(t), "the write that shares one", test.oneSharedWith)
			awaitBackendsAtAnAdvisoryLock(t, database, other.name, 1)
			release()
			commitEach(t, process, []<-chan turnWriteResult{alone})
			commitEach(t, other, []<-chan turnWriteResult{shared})
			process.requireNobodyLeft()
			other.requireNobodyLeft()
		})
	}
}

func TestAWriteInItsTurnSendsABatchInOneTrip(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-batch", defaultTurnLimits)
	tx := process.begin(turnRequestContext(t), "the writer", issues[0])
	var got int
	batch := &pgx.Batch{}
	batch.Queue(`select 7`).QueryRow(func(row pgx.Row) error { return row.Scan(&got) })
	if err := process.pool.SendTxBatchInOneTrip(turnBackground(t), tx, batch).Close(); err != nil || got != 7 {
		t.Errorf("the batch read %d (%v), want 7", got, err)
	}
	requireTurnCommit(t, tx)
	process.requireNobodyLeft()
}

func TestWritersInLineLeaveThePoolAConnection(t *testing.T) {
	t.Parallel()
	for connections, places := range map[int32]int{1: 1, 2: 1, 8: 7, 9: 8, 51: 8} {
		if got := turnLimitsOf(connections).Places; got != places {
			t.Errorf("a pool of %d connections has %d places, want %d", connections, got, places)
		}
	}
	for connections, places := range map[int32]int{1: 1, 2: 1, 3: 1, 15: 7, 16: 8} {
		if got := requestPlacesOf(connections).most; got != places {
			t.Errorf("a request pool of %d connections has %d places, want %d", connections, got, places)
		}
	}
}

// TestWritersInLineLeaveEachPoolConnections has more writers than either pool has connections, each of an issue that
// another process holds, first on the request pool and then on the system pool too. Both pools still answer a read.
func TestWritersInLineLeaveEachPoolConnections(t *testing.T) {
	t.Parallel()
	const requestConnections, onEach = 6, turnTestPool + 2
	database, issues := openTestStore(t), turnIssues(2*onEach)
	server := newTurnProcess(t, database, "turn-two-pools", defaultTurnLimits)
	request, err := OpenRequestPool(t.Context(), server.pool, requestConnections)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the connections of the request pool to come back", request.Close) })
	app := &turnProcess{t: t, name: "the request pool", pool: request}
	if got := [2]int{request.TurnLimits().Places, server.pool.TurnLimits().Places}; got != [2]int{3, 8} {
		t.Fatalf("the request pool and the system pool have %v places, want 3 and 8", got)
	}
	aRequest := func() context.Context { return WithViewer(turnRequestContext(t), Viewer{Person: "carol@example.com"}) }
	release := holdOutside(t, database, issues...)
	startEach := func(process *turnProcess, request func() context.Context, issues []Owner) (writers []<-chan turnWriteResult) {
		for _, issue := range issues {
			writers = append(writers, process.start(request(), "the writer of "+issue.Key+" on "+process.name, lockEach(issue)))
		}
		return writers
	}
	requireReads := func(what string, inLine int, issues []Owner) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d writers in line and each other writer to have tried, %s", inLine, what), func() (int, bool) {
			waiting := 0
			for _, issue := range issues {
				if _, tried := server.stateOf(issue); tried {
					waiting++
				}
			}
			return server.counts().inLine, waiting == len(issues) && server.counts().inLine == inLine
		})
		for name, read := range map[string]func() error{
			"the request pool": func() error { _, err := request.Exec(aRequest(), `select 1`); return err },
			"the system pool":  func() error { _, err := server.pool.Exec(t.Context(), `select 1`); return err },
		} {
			answered := make(chan error, 1)
			go func() { answered <- read() }()
			if err := testwait.Receive(t, "a read on "+name+" "+what, answered); err != nil {
				t.Fatal(err)
			}
		}
	}
	onRequests := startEach(app, aRequest, issues[:onEach])
	requireReads("beside the waiting writers of the request pool", 3, issues[:onEach])
	onSystem := startEach(server, func() context.Context { return turnRequestContext(t) }, issues[onEach:])
	requireReads("beside the waiting writers of both pools", 3+8, issues)
	release()
	commitEach(t, app, onRequests)
	commitEach(t, server, onSystem)
	server.requireNobodyLeft()
}

func TestSharedWritersOfAnOwnerWorkBesideEachOther(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-shared", defaultTurnLimits)
	share := func(ctx context.Context, tx pgx.Tx) error { return LockOwnersShared(ctx, tx, issues[0]) }
	release := holdOutside(t, database, issues[0])
	first := process.start(turnRequestContext(t), "the first shared writer", share)
	process.awaitCounts("the first shared writer in line", turnCounts{inLine: 1})
	second := process.start(turnRequestContext(t), "the second shared writer", share)
	process.awaitCounts("the second shared writer in memory", turnCounts{inLine: 1, inMemory: 1})
	release()
	firstTx, secondTx := process.granted(first, "the first shared writer"), process.granted(second, "the second shared writer")
	exclusive := process.start(turnRequestContext(t), "an exclusive writer", lockEach(issues[0]))
	process.awaitCounts("the exclusive writer behind both", turnCounts{inMemory: 1, working: 2})
	requireTurnCommit(t, firstTx)
	process.awaitCounts("the exclusive writer behind the second", turnCounts{inMemory: 1, working: 1})
	requireTurnCommit(t, secondTx)
	requireTurnCommit(t, process.granted(exclusive, "the exclusive writer"))
	process.requireNobodyLeft()
}

func TestAWriterInLineHoldsUpASharedLockOnlyWhereItStands(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(3)
	process := newTurnProcess(t, database, "turn-shared-beside", defaultTurnLimits)
	start := func(issue Owner) <-chan turnWriteResult {
		return process.start(turnRequestContext(t), "the writer of "+issue.Key, func(ctx context.Context, tx pgx.Tx) error {
			return errors.Join(LockAdvisoriesShared(ctx, tx, `hashtext('turn-test-shared:' || $1)`, []string{"one"}), LockOwner(ctx, tx, issue))
		})
	}
	release := holdOutside(t, database, issues[:2]...)
	writers := []<-chan turnWriteResult{start(issues[0]), start(issues[1])}
	process.awaitCounts("a writer in line for each busy issue", turnCounts{inLine: 2})
	requireTurnCommit(t, process.granted(start(issues[2]), "the writer of the free issue"))
	process.awaitCounts("both writers still in line", turnCounts{inLine: 2})
	release()
	commitEach(t, process, writers)
	process.requireNobodyLeft()
}

func TestAnOpeningReadsUnderItsLockAlsoInASavepoint(t *testing.T) {
	t.Parallel()
	database, owners := openOwnerLockStore(t)
	process := newTurnProcess(t, database, "turn-reads", defaultTurnLimits)
	holder := process.begin(turnRequestContext(t), "the holder", owners.issueA)
	if _, err := holder.Exec(context.Background(), `update issues set title = 'Changed' where key = 'FLT-1'`); err != nil {
		t.Fatal(err)
	}
	var title string
	reader := process.start(turnRequestContext(t), "the writer that reads", func(ctx context.Context, tx pgx.Tx) error {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := LockOwnerAndRead(ctx, savepoint, owners.issueA, `select title from issues where key = $1`, []any{"FLT-1"}, &title); err != nil {
			return err
		}
		return savepoint.Commit(ctx)
	})
	process.awaitCounts("the writer that reads in memory", turnCounts{inMemory: 1, working: 1})
	requireTurnCommit(t, holder)
	requireTurnCommit(t, process.granted(reader, "the writer that reads"))
	if title != "Changed" {
		t.Errorf("the opening read %q, want the title that the holder wrote", title)
	}
	missing := process.start(turnRequestContext(t), "a writer of no issue", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwnerAndRead(ctx, tx, IssueOwner("FLT-9"), `select title from issues where key = $1`, []any{"FLT-9"}, &title)
	})
	if got := testwait.Receive(t, "the writer of no issue", missing); !errors.Is(got.err, pgx.ErrNoRows) {
		t.Errorf("a writer of no issue got %v, want pgx.ErrNoRows", got.err)
	}
	process.requireNobodyLeft()
}

func TestAnOpeningReadsWithNoOwnerToLock(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, openTestStore(t), "turn-no-owner", defaultTurnLimits)
	read := 0
	tx := process.granted(process.start(turnRequestContext(t), "the write", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwnersAndRead(ctx, tx, nil, "select 7", nil, &read)
	}), "the write")
	if read != 7 {
		t.Errorf("the opening read %d, want 7", read)
	}
	requireTurnCommit(t, tx)
	process.requireNobodyLeft()
}

func TestOnlyACommitOfARequestsOwnChangeEndsItsLimit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	process := newTurnProcess(t, database, "turn-commits", defaultTurnLimits)
	begin := func(ctx context.Context, statement string) (pgx.Tx, error) {
		tx, err := process.pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, errors.Join(err, tx.Rollback(ctx))
		}
		return tx, nil
	}
	commits := func(statement string) func(context.Context) error {
		return func(ctx context.Context) error {
			tx, err := begin(ctx, statement)
			if err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	const write = `update issues set title = title where false`
	failedCommit := func(code, fails string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			tx, err := process.pool.Begin(ctx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `create temporary table turn_fails (key int) on commit drop;
				create function pg_temp.turn_fails() returns trigger language plpgsql as $$ begin `+fails+` return null; end $$;
				create constraint trigger turn_fails after insert on turn_fails deferrable initially deferred
					for each row execute function pg_temp.turn_fails();
				insert into turn_fails values (1)`); err != nil {
				return err
			}
			if err := tx.Commit(ctx); !ReadSQLState(err).Is(code) {
				return fmt.Errorf("the commit answered %v, want the code %s", err, code)
			}
			return nil
		}
	}
	for _, step := range []struct {
		name    string
		limited bool
		run     func(ctx context.Context) error
	}{
		{"a commit that wrote nothing", true, commits(`select 1`)},
		{"a commit of the request's own books", true, commits(`update request_keys set committed_at = committed_at where false`)},
		{"a commit beside the request's change", true, func(ctx context.Context) error {
			return commits(write)(AsideFromRequest(ctx))
		}},
		{"a commit of work that outlives the request", true, func(ctx context.Context) error {
			return commits(write)(WithoutAttempt(ctx))
		}},
		{"a rollback", true, func(ctx context.Context) error {
			tx, err := begin(ctx, write)
			if err != nil {
				return err
			}
			return tx.Rollback(ctx)
		}},
		{"a commit that the database refuses", true, func(ctx context.Context) error {
			tx, err := process.pool.Begin(ctx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `create temporary table turn_twice (key int unique deferrable initially deferred) on commit drop;
				insert into turn_twice values (1), (1)`); err != nil {
				return err
			}
			if err := tx.Commit(ctx); err == nil {
				return errors.New("the database took the commit")
			}
			return nil
		}},
		{"a commit that is not sent, since its caller has left", true, func(ctx context.Context) error {
			tx, err := begin(ctx, write)
			if err != nil {
				return err
			}
			left, leave := context.WithCancel(ctx)
			leave()
			if err := tx.Commit(left); !CommitStoredNothing(err) {
				return fmt.Errorf("the commit answered %v, want an error that proves nothing was stored", err)
			}
			return nil
		}},
		{"a commit whose session ends before PostgreSQL answers", false, func(ctx context.Context) error {
			tx, err := process.pool.Begin(ctx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				create function pg_temp.end_turn_session() returns trigger language plpgsql as $$
				begin perform pg_terminate_backend(pg_backend_pid()); perform pg_sleep(60); return null; end $$;
				create temporary table turn_ends (key int) on commit drop;
				create constraint trigger turn_ends after insert on turn_ends deferrable initially deferred
					for each row execute function pg_temp.end_turn_session();
				insert into turn_ends values (1)`); err != nil {
				return err
			}
			if err := tx.Commit(ctx); err == nil || CommitStoredNothing(err) {
				return fmt.Errorf("the commit answered %v, want an error that leaves its outcome unknown", err)
			}
			return nil
		}},
		{"a commit that the code of a trigger refuses", true, failedCommit(pgerrcode.RaiseException, `raise exception 'refused';`)},
		{"a commit that the database may have stored before its fault", false, failedCommit(pgerrcode.InternalError, `raise exception 'a fault' using errcode = 'internal_error';`)},
		{"a commit whose session the database ended", false, failedCommit(pgerrcode.AdminShutdown, `perform pg_terminate_backend(pg_backend_pid()); perform pg_sleep(10);`)},
		{"a commit", false, commits(write)},
	} {
		ctx := turnRequestContext(t)
		if err := step.run(ctx); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := turnRequestOf(ctx).limited(); got != step.limited {
			t.Errorf("after %s the request's wait has a limit = %t, want %t", step.name, got, step.limited)
		}
	}
	for name, ctx := range map[string]context.Context{
		"a write beside the request's change":       AsideFromRequest(turnRequestContext(t)),
		"a write of work that outlives the request": WithoutAttempt(turnRequestContext(t)),
	} {
		if turnRequestOf(ctx).limited() {
			t.Errorf("%s has the request's limit", name)
		}
	}
}

func TestTheTurnMetricsServeTheLimitFromTheStartAndEachWaitByWriter(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-metrics", refusingTurnLimits)
	registry := metrics.New()
	process.pool.RegisterTurnMetrics(registry)
	require := func(metric string, lines ...string) {
		t.Helper()
		text := string(registry.Text(metric))
		for _, line := range lines {
			if !strings.Contains(text, line+"\n") {
				t.Errorf("%s reads\n%s\nwant the line %s", metric, text, line)
			}
		}
	}
	require("envoy_dispatch_owner_turn_wait_bound_seconds", "envoy_dispatch_owner_turn_wait_bound_seconds 10")
	release := holdOutside(t, database, issues[0])
	standing := process.start(turnBackground(t), "a writer of the server", lockEach(issues[0]))
	process.awaitCounts("the writer in line", turnCounts{inLine: 1})
	require("envoy_dispatch_owner_turn_places_in_use", "envoy_dispatch_owner_turn_places_in_use 1")
	release()
	requireTurnCommit(t, process.granted(standing, "the writer of the server"))
	request := turnRequestContext(t)
	requireTurnCommit(t, process.granted(process.start(request, "a request", writeAndLockEach(issues[0])), "a request"))
	requireTurnCommit(t, process.begin(request, "the request once it has committed", issues[0]))
	process.requireNobodyLeft()
	require("envoy_dispatch_owner_turn_places_in_use", "envoy_dispatch_owner_turn_places_in_use 0")
	for _, writer := range []string{turnOfRequest, turnOfCommitted, turnOfServer} {
		require("envoy_dispatch_owner_turn_wait_seconds",
			`envoy_dispatch_owner_turn_wait_seconds_count{writer="`+writer+`",outcome="granted"} 1`)
		require("envoy_dispatch_owner_turn_held_seconds", `envoy_dispatch_owner_turn_held_seconds_count{writer="`+writer+`"} 1`)
	}
	if text := string(registry.Text("envoy_dispatch_owner_turn_longest_wait_seconds")); strings.Contains(text, `writer="`+turnOfServer+`"} 0`+"\n") {
		t.Errorf("the longest wait of a writer that waited reads\n%s", text)
	}
}

type probeSight struct {
	Role string
	IDs  []int
}

func seeProbeAndLock(seen *[]probeSight, owner Owner) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		var sight probeSight
		if err := tx.QueryRow(ctx, `select current_user::text, (`+probeRows+`)`).Scan(&sight.Role, &sight.IDs); err != nil {
			return err
		}
		*seen = append(*seen, sight)
		return LockOwner(ctx, tx, owner)
	}
}

func TestAWriterOnTheRequestPoolKeepsItsViewerAndWaitsInTheServersOrder(t *testing.T) {
	t.Parallel()
	system, request := openRequestProbe(t)
	server, app := &turnProcess{t: t, name: "the server's pool", pool: system.Pool}, &turnProcess{t: t, name: "the request pool", pool: request}
	var login string
	if err := system.Pool.QueryRow(t.Context(), `select current_user::text`).Scan(&login); err != nil {
		t.Fatal(err)
	}
	issue := IssueOwner("TRN-1")
	requireConnections := func(when string, inServer, inApp int32) {
		t.Helper()
		if gotServer, gotApp := server.connections(), app.connections(); gotServer != inServer || gotApp != inApp {
			t.Errorf("%s: %d connections of the server's pool and %d of the request pool are in use, want %d and %d", when, gotServer, gotApp, inServer, inApp)
		}
	}
	requireTries := func(what string, got []probeSight, want ...probeSight) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s saw %+v in its tries, want %+v", what, got, want)
		}
	}

	holder := server.begin(turnBackground(t), "the server's write", issue)
	var asRequest, asServer []probeSight
	var sees atomic.Pointer[[]string]
	sees.Store(&[]string{"PUB", "PRIV"})
	viewed := WithViewerSource(turnRequestContext(t), func(context.Context) (*PreparedViewer, error) {
		return Prepare(Viewer{Person: "carol@example.com", Sees: *sees.Load()})
	})
	waiting := app.start(viewed, "the request's write", seeProbeAndLock(&asRequest, issue))
	server.awaitCounts("the request behind the server's write", turnCounts{inMemory: 1, working: 1})
	requireConnections("while the request waits", 1, 0)
	sees.Store(&[]string{"PUB"})
	requireTurnCommit(t, holder)
	written := app.granted(waiting, "the request's write")
	requireTries("the request's write", asRequest, probeSight{Role: RequestRole, IDs: []int{1, 2}}, probeSight{Role: RequestRole, IDs: []int{1}})

	behind := app.start(WithSystemWork(turnBackground(t)), "the server's own work", seeProbeAndLock(&asServer, issue))
	server.awaitCounts("the server's own work behind the request", turnCounts{inMemory: 1, working: 1})
	requireConnections("while the server's own work waits", 0, 1)
	if _, err := written.Exec(viewed, `insert into rls_probe values (4, 'PRIV')`); !refusedByPolicy(err) {
		t.Errorf("the request wrote a row of a project that its viewer lost while it waited: %v", err)
	}
	if err := written.Rollback(viewed); err != nil {
		t.Fatal(err)
	}
	own := app.granted(behind, "the server's own work")
	requireConnections("while the server's own work has its turn", 1, 0)
	requireTurnCommit(t, own)
	all := probeSight{Role: login, IDs: []int{1, 2, 3}}
	requireTries("the server's own work", asServer, all, all)
	server.requireNobodyLeft()
}

func TestAWriterKeepsItsPlaceWhenItsOpeningRollsBack(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-rolled-back", defaultTurnLimits)
	holder := process.begin(turnRequestContext(t), "the holder", issues[0])
	first := process.start(turnRequestContext(t), "the first writer", func(ctx context.Context, tx pgx.Tx) error {
		err := LockOwner(ctx, tx, issues[0])
		if err != nil {
			return errors.Join(err, tx.Rollback(ctx))
		}
		return nil
	})
	process.awaitCounts("the first writer behind the holder", turnCounts{inMemory: 1, working: 1})
	second := process.start(turnRequestContext(t), "the second writer", lockEach(issues[0]))
	process.awaitCounts("both writers behind the holder", turnCounts{inMemory: 2, working: 1})
	requireTurnCommit(t, holder)
	working := process.granted(first, "the first writer")
	process.awaitCounts("the second writer behind the first", turnCounts{inMemory: 1, working: 1})
	requireTurnCommit(t, working)
	requireTurnCommit(t, process.granted(second, "the second writer"))
	process.requireNobodyLeft()
}

func TestAnOpeningThatRolledItsTransactionBackGetsNoTurn(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-ended", defaultTurnLimits)
	got := testwait.Receive(t, "the write that rolled back to end", process.start(turnRequestContext(t), "the write that rolled back",
		func(ctx context.Context, tx pgx.Tx) error {
			return errors.Join(LockOwner(ctx, tx, issues[0]), tx.Rollback(ctx))
		}))
	if got.err == nil {
		_ = got.tx.Rollback(context.Background())
		t.Error("a write got its turn with a transaction that its opening had rolled back")
	}
	process.requireNobodyLeft()
	requireTurnCommit(t, process.begin(turnRequestContext(t), "the next write", issues[0]))
}

func TestAnOwnerRuleInATurnsOpeningRunsAsTheOwnerAndGivesTheRequestBack(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	viewer := Viewer{Person: "carol@example.com", Sees: []string{"PUB"}}
	prepared, err := Prepare(viewer)
	if err != nil {
		t.Fatal(err)
	}
	type resolvedKey struct{}
	ctx := WithTransactionViewerSource(WithViewer(turnRequestContext(t), viewer),
		func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return context.WithValue(ctx, resolvedKey{}, "in the transaction"), prepared, nil
		})
	require := func(tx pgx.Tx) error {
		if resolved := TransactionContext(tx); resolved == nil || resolved.Value(resolvedKey{}) == nil {
			return errors.New("the transaction does not tell the context that its viewer's source returned")
		}
		var owner, after []int
		if err := errors.Join(
			AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { return tx.QueryRow(ctx, probeRows).Scan(&owner) }),
			tx.QueryRow(ctx, probeRows).Scan(&after),
		); err != nil {
			return err
		}
		if all := []int{1, 2, 3}; !slices.Equal(owner, all) || !slices.Equal(after, []int{1}) {
			return fmt.Errorf("as the owner it read %v, and as the request %v; want %v and [1]", owner, after, all)
		}
		return nil
	}
	tx, err := request.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := require(savepoint); err != nil {
			return fmt.Errorf("in a savepoint: %w", err)
		}
		return errors.Join(savepoint.Commit(ctx), require(tx), LockOwner(ctx, tx, IssueOwner("TRN-1")))
	})
	if err != nil {
		t.Fatalf("in the opening: %v", err)
	}
	requireTurnCommit(t, tx)
}
