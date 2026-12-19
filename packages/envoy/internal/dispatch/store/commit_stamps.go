package store

import "context"

// CommitsChannel is the Postgres channel each Dispatch process announces the commit times of its
// event writes on, once each write has committed (events.LiveDelivery.SendCommits): the notice on
// dispatch_events (migration 0107) is sent inside its transaction, so it cannot carry the time the
// commit returned, and this notice, sent outside any transaction (NotifyCommits), carries it to
// every process that listens.
const CommitsChannel = "dispatch_event_commits"

// notifyCommits is the one statement NotifyCommits sends each batch of stamps in: one notification
// on CommitsChannel for each of its payloads.
const notifyCommits = `select pg_notify('` + CommitsChannel + `', payload) from unnest($1::text[]) as payload`

// NotifyCommits sends one notification on CommitsChannel for each of payloads, on pool, outside any
// transaction: how a process's commit stamps reach every process, its own included. Package events
// runs no SQL of its own, so events.LiveDelivery.SendCommits passes a closure over this.
func NotifyCommits(ctx context.Context, pool *Pool, payloads []string) error {
	_, err := pool.Exec(ctx, notifyCommits, payloads)
	return err
}
