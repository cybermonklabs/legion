package duty_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
)

// dutytest's doubles pick a hold's statements out by their text. They must find the take, and the
// lapse of an unanswered take (duty.LapseHeldBy), and must not take Hold.Lapse's statement, which
// begins the same way, for the latter: a double that failed "the first lapse" would then fail a
// held hold's stop instead of a take's cleanup. A change to duty's SQL that breaks the match fails
// here rather than in each double's test.
func TestDutytestTellsTheHoldStatementsApart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		sql              string
		take, unanswered bool
	}{
		{name: "take", sql: duty.TakeHold, take: true},
		{name: "unanswered take's lapse", sql: duty.LapseUnanswered, unanswered: true},
		{name: "held hold's lapse", sql: duty.LapseHold},
		{name: "renewal", sql: duty.RenewHold},
	} {
		if got := dutytest.IsTake(row.sql); got != row.take {
			t.Errorf("IsTake(%s) = %t, want %t", row.name, got, row.take)
		}
		if got := dutytest.IsUnansweredLapse(row.sql); got != row.unanswered {
			t.Errorf("IsUnansweredLapse(%s) = %t, want %t", row.name, got, row.unanswered)
		}
	}
}

// A double that holds a take before its transaction begins picks the take's transaction out by its
// begin query (dutytest.IsTakeBegin). It must find duty's, at any idle bound, and no other
// transaction, which begins with pgx's plain BEGIN.
func TestDutytestTellsTheTakeTransactionApart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		opts pgx.TxOptions
		take bool
	}{
		{name: "a take's, at the default idle bound", opts: pgx.TxOptions{BeginQuery: duty.TakeBoundsQuery(500 * time.Millisecond)}, take: true},
		{name: "a take's, at an hour", opts: pgx.TxOptions{BeginQuery: duty.TakeBoundsQuery(time.Hour)}, take: true},
		{name: "a plain transaction", opts: pgx.TxOptions{}},
		{name: "a read-only transaction", opts: pgx.TxOptions{AccessMode: pgx.ReadOnly}},
	} {
		if got := dutytest.IsTakeBegin(row.opts); got != row.take {
			t.Errorf("IsTakeBegin(%s) = %t, want %t", row.name, got, row.take)
		}
	}
}
