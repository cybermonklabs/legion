package events

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func EventCursorCheck(ctx context.Context, q store.Queryer, cursor int64) (maxID int64, cursorAt *time.Time, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), (select created_at from events where id = $1)
	`, cursor).Scan(&maxID, &cursorAt); err != nil {
		return 0, nil, err
	}
	return maxID, cursorAt, nil
}

func EventLogWasReset(cursor int64, at time.Time, maxID int64, cursorAt *time.Time) bool {
	return maxID < cursor || (cursor > 0 && (cursorAt == nil || !cursorAt.Equal(at)))
}
