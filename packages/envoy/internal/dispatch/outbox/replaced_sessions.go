package outbox

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	endSessionsTimeout = 2 * time.Second
	endedSessionsCheck = 20 * time.Millisecond
)

const (
	endSessionsStatement = `
		select coalesce(array_agg(pid) filter (where pg_terminate_backend(pid)), '{}') from pg_stat_activity
		where datname = current_database() and usename = session_user and pid <> pg_backend_pid()
		  and right(application_name, 36) = $1
		  and exists (select from duty_holds
		    where name = $2 and holder = $3 and token_write = $4 and expires_at > clock_timestamp())`
	openSessionsStatement = `
		select count(*) from pg_stat_activity where pid = any($1::integer[]) and right(application_name, 36) = $2`
)

func (o *Outbox) endReplacedSessions(ctx context.Context, hold *duty.Hold) (stop func()) {
	if hold.Replaced() == uuid.Nil {
		return func() {}
	}
	err := o.endSessions(ctx, o.deps.Store.Pool, hold)
	if err == nil || ctx.Err() != nil {
		return func() {}
	}
	slog.Warn("dispatch outbox: did not end the replaced holder's database sessions; publishing, and trying once more",
		"instance", o.instance, "replaced", hold.Replaced(), "error", err)
	again, cancel := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	var trying sync.WaitGroup
	trying.Go(func() {
		if err := o.endSessions(again, cmp.Or(o.deps.UnsentReads, o.deps.Store.Pool), hold); err != nil && again.Err() == nil {
			slog.Info("dispatch outbox: the second try did not end the replaced holder's database sessions either",
				"instance", o.instance, "replaced", hold.Replaced(), "error", err)
		}
	})
	return func() {
		cancel()
		trying.Wait()
	}
}

func (o *Outbox) endSessions(ctx context.Context, pool *store.Pool, hold *duty.Hold) error {
	if o.pastDeadline(hold) {
		return nil
	}
	bounded, cancel := o.clock.WithTimeout(ctx, endSessionsTimeout)
	defer cancel()
	replaced := hold.Replaced().String()
	var ended []int32
	if err := pool.QueryRow(bounded, endSessionsStatement, replaced, publisherHold, o.instance, hold.TakeID()).Scan(&ended); err != nil {
		return fmt.Errorf("end the sessions: %w", err)
	}
	for open := len(ended); open > 0; {
		check := o.clock.NewTimer(endedSessionsCheck)
		select {
		case <-check.C():
		case <-bounded.Done():
			check.Stop()
		}
		if err := pool.QueryRow(bounded, openSessionsStatement, ended, replaced).Scan(&open); err != nil {
			return fmt.Errorf("wait for %d of %d sessions to end: %w", open, len(ended), err)
		}
	}
	if len(ended) > 0 {
		slog.Info("dispatch outbox: ended the replaced holder's database sessions",
			"instance", o.instance, "replaced", replaced, "sessions", len(ended))
	}
	return nil
}
