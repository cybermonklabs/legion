package store

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func reviewerWithin(t *testing.T, result <-chan turnWriteResult, bound time.Duration) (turnWriteResult, bool) {
	t.Helper()
	select {
	case got := <-result:
		return got, true
	case <-time.After(bound):
		return turnWriteResult{}, false
	}
}

func TestReviewerAWriteBehindASecondStepGoesWhileTheHeldIssueIsBusy(t *testing.T) {
	for _, test := range []struct {
		name   string
		second bool
	}{
		{"control: no second step", false},
		{"a second step of the free issue came first", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			database, issues := openTestStore(t), turnIssues(2)
			held, free := issues[0], issues[1]
			limits := quickTurns
			limits.GiveWay = -1
			process := newTurnProcess(t, database, "review-three", limits)
			release := holdOutside(t, database, held)
			asked := make(chan int, 10000)
			first := process.startStep(turnBackground(t), BackgroundStep{
				Name: "stored-attribution",
				Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
					asked <- most
					return LockOwners(ctx, tx, issues...)
				},
				Work: noWork,
			})
			for testwait.Receive(t, "the first step to have one owner left", asked) != 1 {
			}
			var second <-chan error
			waiting := 0
			if test.second {
				second = process.startStep(turnBackground(t), BackgroundStep{Name: "deploy-fan-out", Opening: lockAtMost([]Owner{free}), Work: noWork})
				waiting++
				testwait.Eventually(t, "the second step to wait", func() bool { c := process.counts(); return c.inMemory+c.inLine >= 1+waiting })
			}
			write := process.start(turnRequestContext(t), "a write of the free issue", lockEach(free))
			began := time.Now()
			got, came := reviewerWithin(t, write, 8*time.Second)
			t.Logf("MEASURE %s: granted=%v after=%s err=%v tries of the first step so far=%d", test.name, came && got.err == nil, time.Since(began).Round(time.Millisecond), got.err, len(asked))
			if !came {
				t.Errorf("the write of the free issue still waits after 8 s, while only the other issue is busy")
			}
			release()
			if !came {
				got = testwait.Receive(t, "the write after the held issue is free", write)
				t.Logf("MEASURE %s: granted only after the held issue was free, err=%v", test.name, got.err)
			}
			if got.err == nil {
				_ = got.tx.Commit(context.Background())
			}
			requireStep(t, "the first step", first)
			if second != nil {
				requireStep(t, "the second step", second)
			}
		})
	}
}

func TestReviewerAStepThatLearnsASecondHeadTakesBothInTheOrderOfTheirKeys(t *testing.T) {
	database := openTestStore(t)
	const key = "hashtext('pull-request:' || $1)"
	var later, earlier string
	if err := database.Pool.QueryRow(turnBackground(t), `
		select x.n::text, y.n::text from generate_series(1, 50) as x(n), generate_series(1, 50) as y(n)
		where hashtext('pull-request:' || y.n::text) < hashtext('pull-request:' || x.n::text) limit 1`).Scan(&later, &earlier); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		first []string
	}{
		{"control: both heads from the start", []string{later, earlier}},
		{"one head at first, the other later", []string{later}},
	} {
		t.Run(test.name, func(t *testing.T) {
			limits := quickTurns
			limits.GiveWay, limits.Round, limits.Partial = -1, time.Hour, defaultTurnLimits.Partial
			process := newTurnProcess(t, database, "review-order", limits)
			release := holdAdvisoryOutside(t, database, AdvisoryLock{Key: key, Arg: later})
			var both atomic.Bool
			step := process.startStep(turnBackground(t), BackgroundStep{
				Name: "stored-attribution",
				Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
					args := test.first
					if both.Load() {
						args = []string{later, earlier}
					}
					return LockAdvisories(ctx, tx, key, args)
				},
				Work: noWork,
			})
			process.awaitCounts("the step in line", turnCounts{inLine: 1})
			both.Store(true)
			own := poolguard.ForConcurrentWorker(turnBackground(t))
			other, err := database.Pool.Begin(own)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Rollback(context.Background()) }()
			if len(test.first) == 2 {
				release()
				requireStep(t, "the step", step)
				step = process.startStep(turnBackground(t), BackgroundStep{Name: "stored-attribution", Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
					return LockAdvisories(ctx, tx, key, []string{later, earlier})
				}, Work: noWork})
				requireStep(t, "the step", step)
			}
			if _, err := other.Exec(own, `select pg_advisory_xact_lock(hashtext('pull-request:' || $1::text))`, earlier); err != nil {
				t.Fatal(err)
			}
			if len(test.first) == 2 {
				step = process.startStep(turnBackground(t), BackgroundStep{Name: "stored-attribution", Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
					return LockAdvisories(ctx, tx, key, []string{later, earlier})
				}, Work: noWork})
			}
			release()
			testwait.Eventually(t, "the step to wait for the head that the other process has", func() bool {
				var waits bool
				if err := database.Pool.QueryRow(turnBackground(t), `select exists (select 1 from pg_locks where locktype = 'advisory' and not granted
					and objid = (hashtext('pull-request:' || $1::text)::bigint & 4294967295)::oid)`, earlier).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			})
			began := time.Now()
			_, err = other.Exec(own, `select pg_advisory_xact_lock(hashtext('pull-request:' || $1::text))`, later)
			t.Logf("MEASURE %s: the other process, which takes the heads in the order of their keys, waited %s for its second head, err=%v", test.name, time.Since(began).Round(time.Millisecond), err)
			_ = other.Rollback(context.Background())
			stepErr := testwait.Receive(t, "the step to end", step)
			t.Logf("MEASURE %s: the step ended with err=%v", test.name, stepErr)
			if err != nil || stepErr != nil {
				t.Errorf("PostgreSQL ended one of the two writers: the other process %v, the step %v", err, stepErr)
			}
		})
	}
}

func TestReviewerAWriteGoesBeforeAStepWhoseRowIsBusy(t *testing.T) {
	database, issues := openTestStore(t), turnIssues(1)
	setup := turnBackground(t)
	for _, sql := range []string{`create table zz_lease (id int primary key)`, `insert into zz_lease values (1)`} {
		if _, err := database.Pool.Exec(setup, sql); err != nil {
			t.Fatal(err)
		}
	}
	limits := quickTurns
	limits.GiveWay = -1
	process := newTurnProcess(t, database, "review-row", limits)
	release := holdOutside(t, database, issues[0])
	step := process.startStep(turnBackground(t), BackgroundStep{
		Name: "deployed-event",
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if _, err := LockRows(ctx, tx, `select id from zz_lease where id = 1 for share`); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issues[0])
		},
		Work: noWork,
	})
	process.awaitCounts("the step in line", turnCounts{inLine: 1})
	write := process.start(turnRequestContext(t), "a write of the issue", lockEach(issues[0]))
	process.awaitCounts("the write behind the step", turnCounts{inLine: 1, inMemory: 1})
	releaseRow := holdLockedOutside(t, database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select id from zz_lease where id = 1 for update`)
		return err
	})
	release()
	began := time.Now()
	got, came := reviewerWithin(t, write, 5*time.Second)
	t.Logf("MEASURE row: granted=%v after=%s err=%v", came && got.err == nil, time.Since(began).Round(time.Millisecond), got.err)
	if !came {
		t.Errorf("the write of the free issue still waits after 5 s, while only the step's row is busy")
	}
	releaseRow()
	if !came {
		got = testwait.Receive(t, "the write", write)
	}
	if got.err == nil {
		_ = got.tx.Commit(context.Background())
	}
	requireStep(t, "the step", step)
}

func TestReviewerARefusalNamesTheIssueThatIsBusyAtTheEnd(t *testing.T) {
	database, issues := openTestStore(t), turnIssues(2)
	var inOrder bool
	if err := database.Pool.QueryRow(turnBackground(t), `select hashtext($1) < hashtext($2)`, issues[0].LockKey(), issues[1].LockKey()).Scan(&inOrder); err != nil {
		t.Fatal(err)
	}
	busy, freed := issues[0], issues[1]
	if !inOrder {
		busy, freed = freed, busy
	}
	limits := refusingTurnLimits
	limits.Wait = 2 * time.Second
	process := newTurnProcess(t, database, "review-name", limits)
	defer holdOutside(t, database, busy)()
	releaseFreed := holdOutside(t, database, freed)
	write := process.start(turnRequestContext(t), "a write", func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, freed, busy) })
	process.awaitCounts("the write in line", turnCounts{inLine: 1})
	releaseFreed()
	result := testwait.Receive(t, "the write to be refused", write)
	var refused *TurnRefusedError
	if !errors.As(result.err, &refused) {
		t.Fatalf("the write got %v, want a refusal", result.err)
	}
	t.Logf("MEASURE name: busy=%s freed=%s named=%s", busy.LockKey(), freed.LockKey(), refused.Owner.LockKey())
	if refused.Owner != busy {
		t.Errorf("the refusal names %s, which is free, and not %s, which is busy", refused.Owner.LockKey(), busy.LockKey())
	}
}
