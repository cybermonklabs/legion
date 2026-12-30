//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func sqlstateSiteError(code string) error {
	return fmt.Errorf("statement failed: %w", &pgconn.PgError{Code: code})
}

func TestClosureBoundHitReadsTheBound(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"query canceled, regardless of caller", sqlstateSiteError(pgerrcode.QueryCanceled), true},
		{"closure budget spent", fmt.Errorf("closure: %w", api.ErrClosureBudgetSpentForTest), true},
		{"context deadline", context.DeadlineExceeded, true},
		{"context canceled", context.Canceled, false},
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := api.ClosureBoundHitForTest(tt.err); got != tt.want {
				t.Errorf("closureBoundHit(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestSearchFailedTellsATimeoutFromACallerThatLeft(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	canceled := sqlstateSiteError(pgerrcode.QueryCanceled)
	outOfTime := fmt.Errorf("read exact-number sources: %w", core.ErrSearchOutOfTimeForTest)
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		wrap error
	}{
		{"statement timeout", live, canceled, core.ErrSearchTimedOutForTest},
		{"query canceled after caller left", ended, canceled, context.Canceled},
		{"out of time between statements", live, outOfTime, core.ErrSearchTimedOutForTest},
		{"out of time after caller left", ended, outOfTime, context.Canceled},
		{"context error", ended, context.Canceled, nil},
		{"different code", live, sqlstateSiteError(pgerrcode.UniqueViolation), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := core.SearchFailedForTest(tt.ctx, tt.err)
			if tt.wrap == nil {
				if got != tt.err {
					t.Errorf("searchFailed = %v, want the original error %v", got, tt.err)
				}
				return
			}
			if !errors.Is(got, tt.wrap) || !errors.Is(got, tt.err) {
				t.Errorf("searchFailed = %v, want it to wrap %v and keep the original error", got, tt.wrap)
			}
			if errors.Is(got, core.ErrSearchTimedOutForTest) == errors.Is(got, context.Canceled) {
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
		{"out of time between statements", fmt.Errorf("read exact-number sources: %w", core.ErrSearchOutOfTimeForTest), true},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := core.SearchStatementEndedForTest(tt.err); got != tt.want {
				t.Errorf("searchStatementEnded(%v) = %v, want %v", tt.err, got, tt.want)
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
			if got := core.IsUniqueViolationForTest(tt.err); got != tt.want {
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
			if got := core.RelatedRecordRetryableForTest(tt.err); got != tt.want {
				t.Errorf("relatedRecordRetryable(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestNearCopyNotMadeReasonReadsATimeoutAndALeftCallerAsTheBound(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"query canceled, regardless of caller", sqlstateSiteError(pgerrcode.QueryCanceled), core.NearCopyNotMadeBoundForTest},
		{"context deadline", context.DeadlineExceeded, core.NearCopyNotMadeBoundForTest},
		{"context canceled", context.Canceled, core.NearCopyNotMadeBoundForTest},
		{"unique violation", sqlstateSiteError(pgerrcode.UniqueViolation), core.NearCopyNotMadeFailedForTest},
		{"no error", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := core.NearCopyNotMadeReasonForTest(tt.err); got != tt.want {
				t.Errorf("nearCopyNotMadeReason(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
