//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
)

func sqlstateSiteError(code string) error {
	return fmt.Errorf("statement failed: %w", &pgconn.PgError{Code: code})
}

type refusedSavepointEnd struct {
	pgx.Tx
	code string
	ends int
}

func (tx *refusedSavepointEnd) Begin(context.Context) (pgx.Tx, error) { return tx, nil }

func (tx *refusedSavepointEnd) RollbackAndRelease(context.Context) error {
	tx.ends++
	if tx.ends == 1 {
		return sqlstateSiteError(tx.code)
	}
	return nil
}

func TestReadOnSavepointEndsAgainOnlyAfterTheStatementsOwnBound(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	for _, tt := range []struct {
		name  string
		ctx   context.Context
		code  string
		again bool
	}{
		{"statement timeout", live, pgerrcode.QueryCanceled, true},
		{"query canceled after caller left", ended, pgerrcode.QueryCanceled, false},
		{"different code", live, pgerrcode.UniqueViolation, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tx := &refusedSavepointEnd{code: tt.code}
			readErr, lostErr := documentkit.ReadOnSavepoint(tt.ctx, tx, func(pgx.Tx) error { return nil })
			if again := tx.ends == 2; again != tt.again || (readErr != nil) != tt.again || (lostErr == nil) != tt.again {
				t.Errorf("ReadOnSavepoint whose first rollback answered %s = %v, %v after %d rollbacks, want a second rollback and only the read's error: %v",
					tt.code, readErr, lostErr, tx.ends, tt.again)
			}
		})
	}
}

type openedTx struct{ pgx.Tx }

func (tx openedTx) Begin(context.Context) (pgx.Tx, error) { return tx, nil }

func (openedTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (openedTx) Rollback(context.Context) error { return nil }

func TestReadWithinCutsAReadOnlyAtItsOwnBound(t *testing.T) {
	t.Parallel()
	stays := func(context.CancelFunc) {}
	leaves := func(leave context.CancelFunc) { leave() }
	for _, tt := range []struct {
		name           string
		before, during func(leave context.CancelFunc)
		code           string
		cut            bool
	}{
		{"statement timeout", stays, stays, pgerrcode.QueryCanceled, true},
		{"query canceled after the caller left", leaves, stays, pgerrcode.QueryCanceled, false},
		{"query canceled as the caller leaves during the read", stays, leaves, pgerrcode.QueryCanceled, false},
		{"different code", stays, stays, pgerrcode.UniqueViolation, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			tt.before(leave)
			refused := sqlstateSiteError(tt.code)
			cut, err := core.ReadWithin(ctx, openedTx{}, time.Minute, func(pgx.Tx) error {
				tt.during(leave)
				return refused
			})
			if cut != tt.cut || (err == nil) != tt.cut || (err != nil && !errors.Is(err, refused)) {
				t.Errorf("ReadWithin of a read that answered %s = cut %v, %v, want cut %v and the read's error only where it is not cut", tt.code, cut, err, tt.cut)
			}
		})
	}
}

func TestClosureBoundHitReadsTheBound(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"query canceled on a live request", live, sqlstateSiteError(pgerrcode.QueryCanceled), true},
		{"query canceled once the request ended", ended, sqlstateSiteError(pgerrcode.QueryCanceled), false},
		{"closure budget spent", live, fmt.Errorf("closure: %w", issues.ErrClosureBudgetSpentForTest), true},
		{"context deadline", live, context.DeadlineExceeded, true},
		{"context canceled", ended, context.Canceled, false},
		{"unique violation", live, sqlstateSiteError(pgerrcode.UniqueViolation), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := issues.ClosureBoundHitForTest(tt.ctx, tt.err); got != tt.want {
				t.Errorf("closureBoundHit(%v, %v) = %v, want %v", tt.ctx.Err(), tt.err, got, tt.want)
			}
		})
	}
}

func TestSearchFailedTellsATimeoutFromACallerThatLeft(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	pastDeadline, release := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer release()
	canceled := sqlstateSiteError(pgerrcode.QueryCanceled)
	outOfTime := fmt.Errorf("read exact-number sources: %w", searchkit.ErrSearchOutOfTimeForTest)
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		wrap error
	}{
		{"statement timeout", live, canceled, searchkit.ErrSearchTimedOutForTest},
		{"query canceled after caller left", ended, canceled, context.Canceled},
		{"statement timeout past the caller's own deadline", pastDeadline, canceled, searchkit.ErrSearchTimedOutForTest},
		{"out of time between statements", live, outOfTime, searchkit.ErrSearchTimedOutForTest},
		{"out of time after caller left", ended, outOfTime, context.Canceled},
		{"context error", ended, context.Canceled, nil},
		{"different code", live, sqlstateSiteError(pgerrcode.UniqueViolation), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := searchkit.SearchFailedForTest(tt.ctx, tt.err)
			if tt.wrap == nil {
				if got != tt.err {
					t.Errorf("searchFailed = %v, want the original error %v", got, tt.err)
				}
				return
			}
			if !errors.Is(got, tt.wrap) || !errors.Is(got, tt.err) {
				t.Errorf("searchFailed = %v, want it to wrap %v and keep the original error", got, tt.wrap)
			}
			if errors.Is(got, searchkit.ErrSearchTimedOutForTest) == errors.Is(got, context.Canceled) {
				t.Errorf("searchFailed = %v, classified as both a timeout and a caller that left", got)
			}
		})
	}
}

func TestSearchStatementEndedReadsA57014WhoeverCancelled(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"query canceled, regardless of caller", sqlstateSiteError(pgerrcode.QueryCanceled), true},
		{"out of time between statements", fmt.Errorf("read exact-number sources: %w", searchkit.ErrSearchOutOfTimeForTest), true},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := searchkit.SearchStatementEndedForTest(tt.err); got != tt.want {
				t.Errorf("SearchStatementEnded(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestIsUniqueViolation(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), true},
		{"query canceled, regardless of caller", sqlstateSiteError(pgerrcode.QueryCanceled), false},
		{"context canceled", context.Canceled, false},
		{"different integrity violation", sqlstateSiteError(pgerrcode.ForeignKeyViolation), false},
		{"no error", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := issuekit.IsUniqueViolationForTest(tt.err); got != tt.want {
				t.Errorf("isUniqueViolation(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestUnaddressedReadsNoRowAndAMalformedUUID(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"no rows", fmt.Errorf("load address: %w", pgx.ErrNoRows), true},
		{"malformed UUID", sqlstateSiteError(pgerrcode.InvalidTextRepresentation), true},
		{"query canceled, regardless of caller", sqlstateSiteError(pgerrcode.QueryCanceled), false},
		{"context canceled", context.Canceled, false},
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := core.UnaddressedForTest(tt.err); got != tt.want {
				t.Errorf("unaddressed(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestRelatedRecordRetryableKeepsItsClasses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"serialization failure", sqlstateSiteError(pgerrcode.SerializationFailure), true},
		{"unlisted transaction rollback", sqlstateSiteError(pgerrcode.TransactionRollback[:2] + "ZZZ"), true},
		{"lock not available", sqlstateSiteError(pgerrcode.LockNotAvailable), true},
		{"unlisted object not in prerequisite state", sqlstateSiteError(pgerrcode.ObjectNotInPrerequisiteState[:2] + "ZZZ"), true},
		{"query canceled, regardless of caller", sqlstateSiteError(pgerrcode.QueryCanceled), false},
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), false},
		{"invalid text representation", sqlstateSiteError(pgerrcode.InvalidTextRepresentation), false},
		{"context canceled", context.Canceled, true},
		{"context deadline", context.DeadlineExceeded, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := searchkit.RelatedRecordRetryableForTest(tt.err); got != tt.want {
				t.Errorf("relatedRecordRetryable(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestNearCopyNotMadeReasonReadsATimeoutAndALeftCallerAsTheBound(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	cancelAnswered := fmt.Errorf("statement failed: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"query canceled on a live request", live, sqlstateSiteError(pgerrcode.QueryCanceled), graphkit.NearCopyNotMadeBoundForTest},
		{"the cancel's answer once the request ended", ended, cancelAnswered, graphkit.NearCopyNotMadeBoundForTest},
		{"context deadline", live, context.DeadlineExceeded, graphkit.NearCopyNotMadeBoundForTest},
		{"context canceled", ended, context.Canceled, graphkit.NearCopyNotMadeBoundForTest},
		{"unique violation", live, sqlstateSiteError(pgerrcode.UniqueViolation), graphkit.NearCopyNotMadeFailedForTest},
		{"no error", live, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := graphkit.NearCopyNotMadeReasonForTest(tt.ctx, tt.err); got != tt.want {
				t.Errorf("nearCopyNotMadeReason(%v, %v) = %q, want %q", tt.ctx.Err(), tt.err, got, tt.want)
			}
		})
	}
}

func TestProofStoreFaultReadsAClientsCloseAsCanceled(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	cancelAnswered := fmt.Errorf("record the proof: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"the cancel's answer once the request ended", ended, cancelAnswered, "canceled"},
		{"context canceled", ended, fmt.Errorf("record the proof: %w", context.Canceled), "canceled"},
		{"the same answer on a live request", live, cancelAnswered, "sqlstate " + pgerrcode.QueryCanceled},
		{"context deadline", live, context.DeadlineExceeded, "timeout"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := core.ProofStoreFaultForTest(tt.ctx, tt.err); got != tt.want {
				t.Errorf("proofStoreFault(%v, %v) = %q, want %q", tt.ctx.Err(), tt.err, got, tt.want)
			}
		})
	}
}
