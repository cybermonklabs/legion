//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Controls: a limit that starts after the opening lets each of the three go on, and "works on" saves its row.
// A try that the limit stopped and that counts as one of a busy lock runs the opening again.
func TestAnOpeningThatKeepsItsLocksTooLongEndsTheStepAndSavesNothing(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-opening")
	busy := IssueOwner("TRN-2")
	release := holdLockedOutside(t, s.database, func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, busy) })
	defer release()
	for what, goesOn := range map[string]func(context.Context, pgx.Tx) error{
		"works on": func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_sleep(20)`)
			return err
		},
		"sees no end":       func(ctx context.Context, _ pgx.Tx) error { <-ctx.Done(); return nil },
		"asks for one more": func(ctx context.Context, tx pgx.Tx) error { <-ctx.Done(); return LockOwner(ctx, tx, busy) },
	} {
		step, runs := s.step(what, 100*time.Millisecond, noWork), 0
		locks := step.Opening
		step.Opening = func(ctx context.Context, tx pgx.Tx, most int) error {
			runs++
			if err := locks(ctx, tx, most); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into step_rows (what) values ($1)`, what); err != nil {
				return err
			}
			return goesOn(ctx, tx)
		}
		began := time.Now()
		err := s.process.pool.InBackground(turnBackground(t), step)
		var ended *HoldEndedError
		if !errors.As(err, &ended) || ended.Limit != 100*time.Millisecond || runs != 1 || s.stored(t, what) != 0 {
			t.Errorf("an opening that %s past its limit: %v after %d runs, with %d rows, want a HoldEndedError after one run, and none", what, err, runs, s.stored(t, what))
		}
		if took := time.Since(began); took > 10*time.Second {
			t.Errorf("an opening that %s was stopped only after %s", what, took)
		}
	}
	s.requireCounts(t, 3, 0, 0)
	s.process.requireNobodyLeft()
}

// Control: a limit that goes on from the first try stops the third one.
func TestEachTryOfAnOpeningHasTheWholeTimeOfTheLimit(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-tries")
	if _, err := s.database.Pool.Exec(t.Context(), `insert into step_rows (what) values ('busy')`); err != nil {
		t.Fatal(err)
	}
	release := holdLockedOutside(t, s.database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select from step_rows where what = 'busy' for update`)
		return err
	})
	defer release()
	step, runs := s.step("tries again", 3*time.Second, noWork), 0
	locks := step.Opening
	step.Opening = func(ctx context.Context, tx pgx.Tx, most int) error {
		runs++
		if err := locks(ctx, tx, most); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_sleep(1)`); err != nil {
			return err
		}
		if runs == 3 {
			release()
		}
		_, err := LockRows(ctx, tx, `select from step_rows where what = 'busy' for update`)
		return err
	}
	if err := s.process.pool.InBackground(turnBackground(t), step); err != nil || runs != 3 || s.stored(t, "tries again") != 1 {
		t.Errorf("a step whose third try gets its locks: %v after %d tries, with %d rows, want it stored after 3", err, runs, s.stored(t, "tries again"))
	}
	s.requireCounts(t, 0, 0, 0)
	s.process.requireNobodyLeft()
}

func TestAnOpeningThatPanicsPastItsLimitGivesItsLocksBack(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-panic")
	step := s.step("panics", 100*time.Millisecond, noWork)
	locks := step.Opening
	step.Opening = func(ctx context.Context, tx pgx.Tx, most int) error {
		if err := locks(ctx, tx, most); err != nil {
			return err
		}
		<-ctx.Done()
		panic("the opening's own")
	}
	func() {
		defer func() {
			if got := recover(); got != "the opening's own" {
				t.Errorf("the step panicked with %v, want the panic of its opening", got)
			}
		}()
		err := s.process.pool.InBackground(turnBackground(t), step)
		t.Errorf("the step ended with %v, want the panic of its opening", err)
	}()
	s.process.requireNobodyLeft()
}
