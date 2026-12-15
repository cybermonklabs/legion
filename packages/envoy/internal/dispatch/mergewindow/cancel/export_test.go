package cancel

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// SetClaimTiming gives w a claim span and a renewal interval of a test's own, in place of
// defaultClaimSpan and defaultRenewEvery: TestMergeGroupCancelCases's lost-claim row holds a
// renewal off past the claim's expiry.
func (w *Worker) SetClaimTiming(span, renewEvery time.Duration) {
	w.claimSpan, w.renewEvery = span, renewEvery
}

// Identity is w's identity, which ReleaseWaiting names: a test releases the events w left waiting
// as w's process would as it stops.
func (w *Worker) Identity() string { return w.identity() }

// KeepListingAt makes a listing of entry that began at began, naming no run, w's last: a test
// stands for a listing another event's pass of w made.
func (w *Worker) KeepListingAt(entry Entry, began time.Time) {
	w.keepListing(entry, listing{began: began})
}

// eventColumns is eventColumnNames as a select list.
var eventColumns = strings.Join(eventColumnNames, ", ")

// DueEvents answers every open event due at now (next_due_at at or before it), held by a pass or
// not, in the order they fell due.
func DueEvents(ctx context.Context, db DB, now time.Time) ([]Event, error) {
	rows, err := db.Query(ctx, `select `+eventColumns+` from merge_group_cancel_events
		where decided_at is null and next_due_at <= $1 order by next_due_at, id`, now)
	if err != nil {
		return nil, fmt.Errorf("read the due merge group events: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) { return scanEvent(row) })
	if err != nil {
		return nil, fmt.Errorf("read the due merge group events: %w", err)
	}
	return events, nil
}
