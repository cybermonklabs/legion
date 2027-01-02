//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func awaitLineFor(t *testing.T, database *Store, process *turnProcess, lock AdvisoryLock) {
	t.Helper()
	reads := turnBackground(t)
	testwait.Eventually(t, process.name+" to stand in line for "+lock.Arg, func() bool {
		var stands bool
		if err := database.Pool.QueryRow(reads, `select exists (select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where a.datname = current_database() and a.application_name = $2 and l.locktype = 'advisory' and not l.granted and l.objid::bigint = (`+lock.Key+`)::bigint & 4294967295)`,
			lock.Arg, process.name).Scan(&stands); err != nil {
			t.Fatalf("read who stands in line: %v", err)
		}
		return stands
	})
}

func TestAWriteOfAFreeIssueGoesWhileTwoStepsWaitBeforeIt(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	held, free := issues[0], issues[1]
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, time.Hour
	process := newTurnProcess(t, database, "step-behind-step", limits)
	release := holdOutside(t, database, held)
	first := process.startStep(turnBackground(t), BackgroundStep{
		Name: "deploy-fan-out", Opening: func(ctx context.Context, tx pgx.Tx, _ int) error { return LockOwners(ctx, tx, issues...) }, Work: noWork,
	})
	process.awaitCounts("the first step in line for the held issue", turnCounts{inLine: 1})
	asked := make(chan error, 1000)
	second := process.startStep(turnBackground(t), BackgroundStep{Name: "stored-attribution", Work: noWork, Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
		err := LockOwner(ctx, tx, free)
		asked <- err
		return err
	}})
	_ = testwait.Receive(t, "the second step to ask for the free issue", asked)
	write := process.start(turnRequestContext(t), "a write of the free issue", lockEach(free))
	requireTurnCommit(t, process.granted(write, "the write of the free issue while the other one is held"))
	requireStep(t, "the second step", second)
	release()
	requireStep(t, "the first step", first)
	process.requireNobodyLeft()
}

func TestTheWritesThatWaitWhenAStepEndsGoBeforeTheStepsBehindIt(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "step-ends", defaultTurnLimits)
	var mu sync.Mutex
	var went []string
	goes := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		went = append(went, what)
	}
	works, let := make(chan struct{}), make(chan struct{})
	endFirst := sync.OnceFunc(func() { close(let) })
	t.Cleanup(endFirst)
	start := func(what string, giveWay time.Duration, work func()) <-chan error {
		return process.startStep(turnBackground(t), BackgroundStep{
			Name: "role-copies", GiveWay: giveWay, Opening: lockAtMost(issues),
			Work: func(context.Context, pgx.Tx) error { goes(what); work(); return nil },
		})
	}
	steps := []<-chan error{start("step 1", 0, func() { close(works); <-let })}
	testwait.Receive(t, "step 1 to work", works)
	for _, what := range []string{"step 2", "step 3"} {
		steps = append(steps, start(what, -1, func() {}))
		process.awaitCounts(what, turnCounts{inMemory: len(steps) - 1, working: 1})
	}
	var writes sync.WaitGroup
	for index, what := range []string{"write 1", "write 2"} {
		write := process.start(turnRequestContext(t), what, lockEach(issues[0]))
		process.awaitCounts(what, turnCounts{inMemory: len(steps) + index, working: 1})
		writes.Go(func() {
			got := <-write
			if got.err != nil {
				t.Errorf("%s: %v", what, got.err)
				return
			}
			goes(what)
			if err := got.tx.Commit(context.Background()); err != nil {
				t.Errorf("commit %s: %v", what, err)
			}
		})
	}
	endFirst()
	for index, step := range steps {
		requireStep(t, fmt.Sprintf("step %d", index+1), step)
	}
	writes.Wait()
	if want := []string{"step 1", "write 1", "write 2", "step 2", "step 3"}; !slices.Equal(went, want) {
		t.Errorf("the turns went in the order %q, want %q", went, want)
	}
	process.requireNobodyLeft()
}

func TestNoWriteOfAnotherProcessWaitsForTwoLaterBatches(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		subject func(batch int) string
		hold    time.Duration
		reads   bool // each batch lets the writes go first in a step of its own, reads, and takes its place at once
	}{
		{"of one item", func(int) string { return "one document" }, 0, false},
		{"of an item each that keeps its locks for long", func(batch int) string { return fmt.Sprintf("document %d", batch) }, defaultTurnLimits.Hold / 5, false},
		{"of one item that is read before each", func(int) string { return "one document" }, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(1)
			worker := newTurnProcess(t, database, "batches-worker", defaultTurnLimits)
			api := newTurnProcess(t, database, "batches-api", defaultTurnLimits)
			pass := WithBackgroundPass(turnBackground(t))
			backgroundPassOf(pass).gaveWay.Store(int64(defaultTurnLimits.GiveWay))
			var batches atomic.Int32
			var writes sync.WaitGroup
			write := func(what string) {
				tx, err := api.pool.BeginInTurn(turnRequestContext(t), lockEach(issues[0]))
				if err != nil {
					t.Errorf("%s: %v", what, err)
					return
				}
				if later := batches.Load() - 1; later > 1 {
					t.Errorf("%s waited for %d batches that it did not find at the lock, want 1 at most", what, later)
				}
				time.Sleep(50 * time.Millisecond)
				if err := tx.Commit(context.Background()); err != nil {
					t.Errorf("commit %s: %v", what, err)
				}
			}
			for batch := range 4 {
				giveWay := time.Duration(0)
				if test.reads && batch > 0 {
					if err := worker.pool.InBackground(pass, BackgroundStep{
						Name: "block-index", Subject: test.subject(batch), Opening: lockAtMost(issues), Work: noWork,
					}); err != nil {
						t.Fatalf("let the writes go before batch %d: %v", batch+1, err)
					}
					time.Sleep(20 * time.Millisecond)
					giveWay = -1
				}
				if err := worker.pool.InBackground(pass, BackgroundStep{
					Name: "block-index", Subject: test.subject(batch), GiveWay: giveWay, Opening: lockAtMost(issues),
					Work: func(context.Context, pgx.Tx) error {
						if batches.Add(1) == 1 {
							for index := range 3 {
								writes.Go(func() { write(fmt.Sprintf("write %d", index+1)) })
							}
							api.awaitCounts("the three writes", turnCounts{inLine: 1, inMemory: 2})
						}
						time.Sleep(test.hold)
						return nil
					},
				}); err != nil {
					t.Fatalf("batch %d: %v", batch+1, err)
				}
			}
			writes.Wait()
			worker.requireNobodyLeft()
			api.requireNobodyLeft()
		})
	}
}

func TestAStepGoesOnceItFoundTheLockOfAnotherProcessFreeTwoTimesInARow(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "step-looks-again", defaultTurnLimits)
	for _, test := range []struct {
		name string
		held bool
		want int32
	}{
		{"a lock that another process held", true, 2},
		{"a lock that was free from the start", false, 1},
	} {
		release, found := func() {}, make(chan struct{})
		if test.held {
			release = holdOutside(t, database, issues...)
		}
		var free atomic.Int32
		finds := sync.OnceFunc(func() { close(found) })
		lock := lockAtMost(issues)
		step := process.startStep(turnBackground(t), BackgroundStep{Name: "role-copies", Work: noWork, Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
			defer finds()
			err := lock(ctx, tx, most)
			if err == nil {
				free.Add(1)
			}
			return err
		}})
		testwait.Receive(t, "the step to try "+test.name, found)
		release()
		requireStep(t, "the step", step)
		if got := free.Load(); got != test.want {
			t.Errorf("the step went after it found %s free %d times, want %d", test.name, got, test.want)
		}
	}
	process.requireNobodyLeft()
}

func TestAStepThatStandsForItsFirstLockLetsAWriteOfItsOtherOneGo(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.Round = time.Hour
	process := newTurnProcess(t, database, "step-first-lock", limits)
	pull := AdvisoryLock{Key: "hashtext('pull-request:' || $1)", Arg: "7002"}
	releaseIssue := holdOutside(t, database, issues[0])
	step := process.startStep(turnBackground(t), BackgroundStep{
		Name: "pull-request-heads", GiveWay: -1, Work: noWork,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := LockAdvisory(ctx, tx, pull); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issues[0])
		},
	})
	process.awaitCounts("the step in line for the held issue", turnCounts{inLine: 1})
	releasePull := standOutside(t, database, pull)
	awaitLineFor(t, database, process, pull)
	releaseIssue()
	write := process.start(turnRequestContext(t), "a write of the free issue", lockEach(issues[0]))
	requireTurnCommit(t, process.granted(write, "the write of the free issue while another process has the pull request"))
	releasePull()
	requireStep(t, "the step", step)
	process.requireNobodyLeft()
}

func TestAStepThatLearnsASecondLockOfAListTakesThemInTheOrderOfTheirKeys(t *testing.T) {
	t.Parallel()
	const pulls, branches = "hashtext('pull-request:' || $1)", "hashtext('branch:' || $1)"
	for _, test := range []struct {
		name string
		lock func(ctx context.Context, tx pgx.Tx, heads []string) error
	}{
		{"alone", func(ctx context.Context, tx pgx.Tx, heads []string) error {
			return LockAdvisories(ctx, tx, pulls, heads)
		}},
		{"shared", func(ctx context.Context, tx pgx.Tx, heads []string) error {
			return LockAdvisoriesShared(ctx, tx, pulls, heads)
		}},
		{"behind the branches of their repositories", func(ctx context.Context, tx pgx.Tx, heads []string) error {
			if err := LockAdvisoriesShared(ctx, tx, branches, heads); err != nil {
				return err
			}
			return LockAdvisories(ctx, tx, pulls, heads)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			later, earlier := AdvisoryLock{Key: pulls}, AdvisoryLock{Key: pulls}
			if err := database.Pool.QueryRow(turnBackground(t), `
				select x.n::text, y.n::text from generate_series(1, 50) as x(n), generate_series(1, 50) as y(n)
				where hashtext('pull-request:' || y.n::text) < hashtext('pull-request:' || x.n::text) limit 1`).Scan(&later.Arg, &earlier.Arg); err != nil {
				t.Fatalf("find two pull requests: %v", err)
			}
			limits := quickTurns
			limits.GiveWay, limits.Round, limits.Partial = -1, time.Hour, time.Hour
			process := newTurnProcess(t, database, "step-list", limits)
			releaseLater := holdAdvisoryOutside(t, database, later)
			var learns atomic.Bool
			step := process.startStep(turnBackground(t), BackgroundStep{
				Name: "stored-attribution", Hold: -1, Work: noWork,
				Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
					heads := []string{later.Arg}
					if learns.Load() {
						heads = append(heads, earlier.Arg)
					}
					return test.lock(ctx, tx, heads)
				},
			})
			process.awaitCounts("the step in line for its first pull request", turnCounts{inLine: 1})
			learns.Store(true)
			own := poolguard.ForConcurrentWorker(turnBackground(t))
			other, err := database.Pool.Begin(own)
			if err != nil {
				t.Fatalf("open the other process's transaction: %v", err)
			}
			defer func() { _ = other.Rollback(context.Background()) }()
			if err := LockAdvisory(own, other, earlier); err != nil {
				t.Fatalf("lock the first pull request in the other process: %v", err)
			}
			releaseLater()
			awaitLineFor(t, database, process, earlier)
			if err := LockAdvisory(own, other, later); err != nil {
				t.Errorf("the other process, which takes the pull requests in the order of their keys: %v", err)
			}
			_ = other.Rollback(context.Background())
			requireStep(t, "the step of two pull requests", step)
			process.requireNobodyLeft()
		})
	}
}

func TestAWriteGoesBeforeAStepWhoseRowIsBusy(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	if _, err := database.Pool.Exec(turnBackground(t), `create table step_rows as select 1 as id`); err != nil {
		t.Fatalf("make the step's row: %v", err)
	}
	limits := quickTurns
	limits.GiveWay = -1
	process := newTurnProcess(t, database, "step-row", limits)
	releaseIssue := holdOutside(t, database, issues[0])
	step := process.startStep(turnBackground(t), BackgroundStep{
		Name: "deployed-event", Work: noWork,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if _, err := LockRows(ctx, tx, `select id from step_rows for share`); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issues[0])
		},
	})
	process.awaitCounts("the step in line", turnCounts{inLine: 1})
	write := process.start(turnRequestContext(t), "a write of the issue", lockEach(issues[0]))
	process.awaitCounts("the write behind the step", turnCounts{inLine: 1, inMemory: 1})
	releaseRow := holdLockedOutside(t, database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select id from step_rows for update`)
		return err
	})
	releaseIssue()
	requireTurnCommit(t, process.granted(write, "the write of the free issue while the step's row is busy"))
	releaseRow()
	requireStep(t, "the step", step)
	process.requireNobodyLeft()
}

func TestARefusalNamesNoIssueThatAStepInLineOnlyClaims(t *testing.T) {
	t.Parallel()
	queue, lock := newTurnQueue(TurnLimits{Places: 8}), playLock
	kept, claimed, busy := lock('p'), lock('x'), lock('y')
	worker := queue.join(nil, 0, nil)
	queue.claim(worker, []turnLock{busy}, turnExclusive, true, 0)
	queue.grant(worker)
	step := queue.join(nil, 0, nil)
	step.step = true
	queue.claim(step, []turnLock{claimed, kept}, turnExclusive, true, 0)
	queue.noteFound(step, kept)
	queue.giveBack(step)
	if !queue.claimKnown(step, true) {
		t.Fatal("the step does not go into line for the lock that it found busy, so nothing here is tested")
	}
	write := queue.join(nil, 0, nil)
	if queue.claim(write, []turnLock{claimed, busy}, turnExclusive, true, 0) {
		t.Fatal("the write got both locks beside a step in line and a turn at work, so nothing here is tested")
	}
	queue.giveBack(write)
	if named := queue.busiest(write); named != busy {
		t.Errorf("the wait of the write names %s, want %s, which a turn at work keeps", named.name(), busy.name())
	}
}

func TestARefusalNamesTheIssueThatIsBusyAtTheEnd(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	var inOrder bool
	if err := database.Pool.QueryRow(turnBackground(t), `select hashtext($1) < hashtext($2)`, issues[0].LockKey(), issues[1].LockKey()).Scan(&inOrder); err != nil {
		t.Fatalf("read the order of the two issues' locks: %v", err)
	}
	busy, freed := issues[0], issues[1]
	if !inOrder {
		busy, freed = freed, busy
	}
	limits := refusingTurnLimits
	limits.Wait = 2 * time.Second
	process := newTurnProcess(t, database, "write-names", limits)
	defer holdOutside(t, database, busy)()
	releaseFreed := holdOutside(t, database, freed)
	write := process.start(turnRequestContext(t), "a write", func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, freed, busy) })
	process.awaitCounts("the write in line", turnCounts{inLine: 1})
	releaseFreed()
	result := testwait.Receive(t, "the write to be refused", write)
	var refused *TurnRefusedError
	if !errors.As(result.err, &refused) || refused.Owner != busy {
		t.Errorf("the write got %v, want a refusal that names %s, the issue that is still busy", result.err, busy.LockKey())
	}
	process.requireNobodyLeft()
}

func TestOthersShareALockThatAWriterInLineOnlyFoundBusy(t *testing.T) {
	t.Parallel()
	const marks = "hashtext('turn-test-marks:' || $1)"
	share := func(ctx context.Context, tx pgx.Tx, people ...string) error {
		return LockAdvisoriesShared(ctx, tx, marks, people)
	}
	t.Run("while it stands for its issue", func(t *testing.T) {
		t.Parallel()
		database, issue := openTestStore(t), turnIssues(1)[0]
		process := newTurnProcess(t, database, "turn-shared-issue", defaultTurnLimits)
		issueLock := AdvisoryLock{Key: "hashtext($1)", Arg: issue.LockKey()}
		releaseIssue, releaseMarks := holdOutside(t, database, issue), holdAdvisoryOutside(t, database, AdvisoryLock{Key: marks, Arg: "bob"})
		foundMarks := make(chan struct{}, 100)
		writer := process.start(turnRequestContext(t), "the writer of the issue", func(ctx context.Context, tx pgx.Tx) error {
			if err := LockOwner(ctx, tx, issue); err != nil {
				return err
			}
			err := share(ctx, tx, "bob")
			foundMarks <- struct{}{}
			return err
		})
		awaitLineFor(t, database, process, issueLock)
		releaseNext := standOutside(t, database, AdvisoryLock{Key: fmt.Sprintf("%d, hashtext($1)", OwnerLockNamespace), Arg: issue.LockKey()})
		releaseIssue()
		_ = testwait.Receive(t, "the writer to find the marks busy", foundMarks)
		awaitLineFor(t, database, process, issueLock)
		releaseMarks()
		other := process.start(turnRequestContext(t), "a writer that shares the marks", func(ctx context.Context, tx pgx.Tx) error { return share(ctx, tx, "bob") })
		requireTurnCommit(t, process.granted(other, "the writer that shares the free marks"))
		process.awaitCounts("the writer of the issue still in line", turnCounts{inLine: 1})
		releaseNext()
		requireTurnCommit(t, process.granted(writer, "the writer of the issue"))
		process.requireNobodyLeft()
	})
	t.Run("while it stands for another lock of its list", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		process := newTurnProcess(t, database, "turn-shared-list", defaultTurnLimits)
		var first, second string
		if err := database.Pool.QueryRow(turnBackground(t), `
			select x.n::text, y.n::text from generate_series(1, 50) as x(n), generate_series(1, 50) as y(n)
			where hashtext('turn-test-marks:' || x.n::text) < hashtext('turn-test-marks:' || y.n::text) limit 1`).Scan(&first, &second); err != nil {
			t.Fatalf("find two people: %v", err)
		}
		start := func(what string, people ...string) <-chan turnWriteResult {
			return process.start(turnRequestContext(t), what, func(ctx context.Context, tx pgx.Tx) error { return share(ctx, tx, people...) })
		}
		releaseFirst := holdAdvisoryOutside(t, database, AdvisoryLock{Key: marks, Arg: first})
		releaseSecond := holdAdvisoryOutside(t, database, AdvisoryLock{Key: marks, Arg: second})
		both := start("the writer of both", second, first)
		process.awaitCounts("the writer of both in line", turnCounts{inLine: 1})
		releaseSecond()
		requireTurnCommit(t, process.granted(start("a writer of the second", second), "the writer of the free lock"))
		waits := start("a writer of the first", first)
		process.awaitCounts("the writer of the busy lock behind the one in line", turnCounts{inLine: 1, inMemory: 1})
		releaseFirst()
		commitEach(t, process, []<-chan turnWriteResult{both, waits})
		process.requireNobodyLeft()
	})
}
