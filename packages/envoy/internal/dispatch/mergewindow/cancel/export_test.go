package cancel

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (w *Worker) SetClaimTiming(span, renewEvery time.Duration) {
	w.claimSpan, w.renewEvery = span, renewEvery
}

// PassGap is passGap, for the rows whose pass starts up to it, and past it, after its due time.
const PassGap = passGap

var eventColumns = strings.Join(eventColumnNames, ", ")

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
