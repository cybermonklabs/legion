package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"
)

// CommitsChannel is the Postgres channel each Dispatch process announces the commit times of its
// event writes on, once each write has committed (events.Broker.QueueAppend's commit stamp): the
// notice on dispatch_events (migration 0107) is sent inside its transaction, so it cannot carry
// the time the commit returned, and this notice, sent outside any transaction (NotifyCommits),
// carries it to every process that listens.
const CommitsChannel = "dispatch_event_commits"

// notifyCommits is the one statement NotifyCommits sends each batch of stamps in: one notification
// on CommitsChannel for each of its payloads.
const notifyCommits = `select pg_notify('` + CommitsChannel + `', payload) from unnest($1::text[]) as payload`

// execer is what NotifyCommits sends its statement on: a Pool, or a connection outside any
// transaction (*pgx.Conn).
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// NotifyCommits sends one notification on CommitsChannel for each of payloads, on db, outside any
// transaction: how a process's commit stamps reach every process, its own included. Package events
// sends every stamp through it: the process's sender (events.LiveDelivery.SendCommits) on the
// process's pool, and the stamp of a commit through a broker with no timer on the committing
// connection, once its COMMIT has returned.
func NotifyCommits(ctx context.Context, db execer, payloads []string) error {
	_, err := db.Exec(ctx, notifyCommits, payloads)
	return err
}
