package outbox

import (
	"cmp"
	"context"
	"errors"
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
		  and right(application_name, 36) = $1 and backend_start < $5
		  and exists (select from duty_holds
		    where name = $2 and holder = $3 and token_write = $4 and expires_at > clock_timestamp())`
	openSessionsStatement = `
		select count(*) from pg_stat_activity where pid = any($1::integer[]) and right(application_name, 36) = $2`
)

func (o *Outbox) endReplacedSessions(ctx context.Context, hold *duty.Hold) {
	if replaced := hold.Replaced(); replaced.Holder != uuid.Nil {
		o.unended = replaced
	}
	if o.unended.Holder == uuid.Nil {
		return
	}
	err := o.endSessions(ctx, o.deps.Store.Pool, hold, o.unended)
	if err == nil {
		o.unended = duty.ReplacedHold{}
	} else if ctx.Err() == nil {
		slog.Warn("dispatch outbox: did not end the replaced holder's database sessions before the first batch",
			"instance", o.instance, "replaced", o.unended.Holder, "error", err)
	}
}

func (o *Outbox) endReplacedSessionsAgain(ctx context.Context, hold *duty.Hold) (stop func()) {
	if o.unended.Holder == uuid.Nil || o.pastDeadline(hold) {
		return func() {}
	}
	replaced := o.unended
	again, cancel := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	var trying sync.WaitGroup
	trying.Go(func() {
		err := o.endSessions(again, cmp.Or(o.deps.UnsentReads, o.deps.Store.Pool), hold, replaced)
		if again.Err() != nil {
			return
		}
		o.unended = duty.ReplacedHold{}
		if err != nil {
			slog.Info("dispatch outbox: the second try did not end the replaced holder's database sessions either",
				"instance", o.instance, "replaced", replaced.Holder, "error", err)
		}
	})
	return func() {
		cancel()
		trying.Wait()
	}
}

func (o *Outbox) endSessions(ctx context.Context, pool *store.Pool, hold *duty.Hold, replaced duty.ReplacedHold) error {
	if o.pastDeadline(hold) {
		return errors.New("the hold's deadline has passed")
	}
	bounded, cancel := o.clock.WithTimeout(ctx, endSessionsTimeout)
	defer cancel()
	identity := replaced.Holder.String()
	var ended []int32
	if err := pool.QueryRow(bounded, endSessionsStatement, identity, publisherHold, o.instance, hold.TakeID(), replaced.ExpiresAt).Scan(&ended); err != nil {
		return fmt.Errorf("end the sessions: %w", err)
	}
	for open := len(ended); open > 0; {
		check := o.clock.NewTimer(endedSessionsCheck)
		select {
		case <-check.C():
		case <-bounded.Done():
			check.Stop()
		}
		if err := pool.QueryRow(bounded, openSessionsStatement, ended, identity).Scan(&open); err != nil {
			return fmt.Errorf("wait for %d of %d sessions to end: %w", open, len(ended), err)
		}
	}
	if len(ended) > 0 {
		slog.Info("dispatch outbox: ended the replaced holder's database sessions",
			"instance", o.instance, "replaced", replaced.Holder, "sessions", len(ended))
	}
	return nil
}
