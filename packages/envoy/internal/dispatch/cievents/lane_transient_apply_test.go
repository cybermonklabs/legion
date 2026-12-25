package cievents

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A message the intake applies alone whose apply fails on a lock conflict, a deadlock (40P01), a
// serialization failure (40001), a lock timeout (55P03) or a statement timeout (57014), is handed
// back with that error, never parked as poison, so the intake redelivers it; a write Postgres
// refuses for the data (23505 here) still parks it as poison. A handler of the test answers each
// error itself.
//
// Mutant (fails): any of the four parked as poison.
func TestASingletonALockConflictFailsIsHandedBackNotParked(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		code   string
		parked string
	}{{code: "40P01"}, {code: "40001"}, {code: "55P03"}, {code: "57014"}, {code: "23505", parked: ParkedPoison}} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			registry := NewRegistry(recordingHandler("ci_fake", &handlerCalls{}, func(Message) error {
				return fmt.Errorf("apply: %w", &pgconn.PgError{Code: tc.code, Message: "the test's " + tc.code})
			}))
			raw := deliveryRaw(t, fakeKind, applyEpoch, uint64(10+i), "delivery-"+tc.code, `{}`)
			var result Result
			err := commitIn(ctx, pool, func(tx pgx.Tx) error {
				var err error
				result, err = ApplyAlone(ctx, tx, registry, raw)
				return err
			})
			if tc.parked != "" {
				if err != nil || result.Parked != tc.parked {
					t.Errorf("ApplyAlone of an apply refused %s = parked %q, %v; want parked %q", tc.code, result.Parked, err, tc.parked)
				}
				return
			}
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != tc.code || result.Parked != "" {
				t.Errorf("ApplyAlone of an apply refused %s = parked %q, %v; want the error handed back and nothing parked",
					tc.code, result.Parked, err)
			}
			if got := parkedCount(t, pool); got != "0" {
				t.Errorf("%s messages are parked, want none", got)
			}
		})
	}
}

// A message the intake applies alone whose row lock waits past the transaction's statement timeout
// is handed back, never parked: a writer of another build holds A's ci/t row with no advisory lock
// of this build; this build's retry of a newer status of ci/t, under a 200 ms statement timeout,
// waits for the row and is canceled (57014). The retry parks nothing and answers the timeout; once
// the other writer lets the row go, applied again, it applies.
//
// Mutant (fails): a statement timeout parked as poison (the retry parks the status).
func TestASingletonWhoseRowLockHitsTheStatementTimeoutIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	a := headSHA(150)
	statusAt(t, pool, a, "ci/t", 1500, time.Now().Add(-time.Hour), 2)
	newer := rawOf(t, statusAnswer(t, a, "ci/t", []testStatus{{sha: a, context: "ci/t", state: "failure", id: 1501, created: time.Now()}},
		1, time.Now(), 10))
	old := beginOldWriter(t, pool, `select 1 from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2
		and context = 'ci/t' for update`, testRepo, a)
	retry := func(timeout string) (Result, error) {
		var result Result
		err := commitIn(ctx, pool, func(tx pgx.Tx) error {
			if timeout != "" {
				if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, timeout); err != nil {
					return err
				}
			}
			var err error
			result, err = ApplyAlone(ctx, tx, NewRegistry(StatusHandler()), newer)
			return err
		})
		return result, err
	}
	result, err := retry("200ms")
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "57014" || result.Parked != "" {
		t.Errorf("the retry under the statement timeout = parked %q, %v (%v); want the timeout handed back and nothing parked",
			result.Parked, err, result.Err)
	}
	if got := parkedCount(t, pool); got != "0" {
		t.Errorf("%s messages are parked, want none", got)
	}
	if err := old.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if result, err := retry(""); err != nil || result.Parked != "" {
		t.Fatalf("the retry applied again: parked %q, %v", result.Parked, err)
	}
	if got := rowText(t, pool, `select state from ci_commit_statuses where head_sha = $1 and context = 'ci/t'`, a); got != "failure" {
		t.Errorf("A's ci/t is %s, want failure, the retry's", got)
	}
}

// A 57014 an apply alone answers once the caller's own context has ended is no lock conflict: it
// is the intake stopping, not a lock wait a statement_timeout ended. ApplyAlone takes the park,
// whose rollback the ended context refuses, so it returns the context's end, not the 57014, and
// parks nothing. Nothing reads the error's text, which lc_messages translates; the caller's context
// is what tells the two apart.
//
// Mutant (fails): every 57014 read as a lock conflict, whatever the context (the 57014 is handed
// back as a conflict and the context's end is lost).
func TestAQueryCanceledOnceTheCallerLeftIsNoLockConflict(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	applyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	canceled := &pgconn.PgError{Severity: "ERROR", Code: "57014", Message: "canceling statement due to user request"}
	registry := NewRegistry(recordingHandler("ci_fake_canceled", &handlerCalls{}, func(Message) error {
		cancel()
		return canceled
	}))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := ApplyAlone(applyCtx, tx, registry, deliveryRaw(t, fakeKind, applyEpoch, 40, "delivery-canceled", `{}`))
	if !errors.Is(err, context.Canceled) || errors.Is(err, canceled) || result.Parked != "" {
		t.Errorf("ApplyAlone that answered 57014 once its caller left = parked %q, %v; want the context's end returned, not the 57014, and nothing parked",
			result.Parked, err)
	}
	_ = tx.Rollback(ctx)
	if got := parkedCount(t, pool); got != "0" {
		t.Errorf("%s messages are parked, want none", got)
	}
}
