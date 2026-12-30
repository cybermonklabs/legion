package events

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var eventLogIdentitySQL = store.StorageIdentity{
	Tables: []string{"public.events", "public.events_id_seq"},
}.SQL()

var eventLogIdentityQuery = `select ` + eventLogIdentitySQL

func eventLogIdentity(ctx context.Context, q store.Queryer) (string, error) {
	var log string
	if err := q.QueryRow(ctx, eventLogIdentityQuery).Scan(&log); err != nil {
		return "", err
	}
	return log, knownEventLog(log)
}

// OnLog is query with the identity of the log that it read as its last column. Query reads events
// and names their ids id. The rows come in id order, and a query that finds none answers one row
// that holds the identity alone.
// One statement tells of one log: it locks events before it takes its snapshot and until it ends,
// so no truncate falls between, and the identity is empty where the files that the snapshot shows
// are no longer the current ones, as after a reset beside the statement that restarted the ids.
func OnLog(query string) string {
	return `
		select stored.*, log.identity
		from (select ` + eventLogIdentitySQL + ` as identity) log
		left join (` + query + `) stored on true
		order by stored.id
	`
}

func knownEventLog(log string) error {
	if log == "none" {
		return errors.New("the event log's identity is not known: its storage is changing, or is not permanent")
	}
	return nil
}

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
