package pushstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type Subscription struct {
	Endpoint, Login, P256dh, Auth, Origin, DeviceLabel string
	SessionGeneration                                  int64
}

const subscriptionLimit = 20

// LockWaits orders the sender's comparison and the enrollment snapshot. Both transactions
// use read committed so their reads see the preceding holder's writes.
func LockWaits(ctx context.Context, tx pgx.Tx) error {
	_, err := advisorystore.LockPushWaits().Exec(ctx, tx)
	return err
}

func queuePersonLock(b *store.LockBatch, login string) {
	store.QueueLockWait(b, "", `select 1 from people where email = $1 for no key update`, login)
}

type ReadWaitingIDs func(context.Context, store.Queryer, string, time.Time) ([]string, error)

// Put changes the endpoint's owner, its deliveries and the caller's subscription set atomically.
func Put(ctx context.Context, q store.Queryer, s Subscription, canonicalOrigin string, formerOrigins []string, waitingIDs ReadWaitingIDs) error {
	beginner, ok := q.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("storing a push subscription requires a transaction")
	}
	err := pgx.BeginTxFunc(ctx, beginner, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := LockWaits(ctx, tx); err != nil {
			return err
		}
		var alreadyEnrolled, stored bool
		enrollment := &store.LockBatch{}
		if err := enrollment.QueueReadAsOwner(ctx, tx, store.OwnerManagesPushSubscriptions, func(*pgx.Batch) {
			queuePersonLock(enrollment, s.Login)
			queueSubscription(enrollment, s, &alreadyEnrolled, &stored)
		}); err != nil {
			return err
		}
		if err := store.SendBatch(ctx, tx, enrollment); err != nil || !stored {
			return err
		}
		if !alreadyEnrolled {
			if err := seedWaits(ctx, tx, s.Login, waitingIDs); err != nil {
				return err
			}
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			store.QueueAsOwner(b, store.OwnerManagesPushSubscriptions, func(b *store.WriteBatch) {
				queueDeleteReplaced(b, s, canonicalOrigin, formerOrigins)
			})
			return nil
		})
	})
	return subscriptionDBError(ctx, "store the push subscription", err)
}

func queueSubscription(b *store.LockBatch, s Subscription, alreadyEnrolled, stored *bool) {
	b.Queue(`
		select exists (select from push_subscriptions where login = $1)
	`, s.Login).QueryRow(func(row pgx.Row) error { return row.Scan(alreadyEnrolled) })
	b.Queue(`
		insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (endpoint) do update set
			login = excluded.login, p256dh = excluded.p256dh, auth = excluded.auth,
			origin = excluded.origin, session_generation = excluded.session_generation,
			device_label = excluded.device_label,
			last_success_at = case when push_subscriptions.login = excluded.login then push_subscriptions.last_success_at end,
			last_failure_at = case when push_subscriptions.login = excluded.login then push_subscriptions.last_failure_at end
		where push_subscriptions.login <> excluded.login
			or push_subscriptions.session_generation <= excluded.session_generation
	`, s.Endpoint, s.Login, s.P256dh, s.Auth, s.Origin, s.SessionGeneration, s.DeviceLabel).Exec(func(tag pgconn.CommandTag) error {
		*stored = tag.RowsAffected() != 0
		return nil
	})
}

func queueDeleteReplaced(b *store.WriteBatch, s Subscription, canonicalOrigin string, formerOrigins []string) {
	b.Queue("", `delete from push_deliveries where endpoint = $1 and login <> $2`, s.Endpoint, s.Login)
	if s.Origin == canonicalOrigin && len(formerOrigins) != 0 {
		b.Queue("", `
			delete from push_subscriptions where login = $1 and device_label = $2 and origin = any($3::text[])
		`, s.Login, s.DeviceLabel, formerOrigins)
	}
	b.Queue("", `
		delete from push_subscriptions where login = $1 and endpoint in (
			select endpoint from push_subscriptions where login = $1 and endpoint <> $2
			order by last_success_at desc nulls last, created_at desc, endpoint offset $3
		)
	`, s.Login, s.Endpoint, subscriptionLimit-1)
}

func seedWaits(ctx context.Context, tx pgx.Tx, login string, waitingIDs ReadWaitingIDs) error {
	var now time.Time
	if err := tx.QueryRow(ctx, `select statement_timestamp()`).Scan(&now); err != nil {
		return err
	}
	ids, err := waitingIDs(ctx, tx, login, now)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		with baseline as (select unnest($2::text[])::uuid as ask_id),
		ended as (
			delete from push_waits w where w.login = $1
			and not exists (select from baseline b where b.ask_id = w.ask_id)
		)
		insert into push_waits (ask_id, login, found_at)
		select ask_id, $1, $3 from baseline on conflict (ask_id, login) do nothing
	`, login, ids, now)
	return err
}

func Delete(ctx context.Context, q store.Queryer, login, endpoint string) (bool, error) {
	var removed bool
	err := q.QueryRow(ctx, `delete from push_subscriptions where login = $1 and endpoint = $2 returning true`, login, endpoint).Scan(&removed)
	return scanDeleted(ctx, removed, err)
}

// DeleteByID compares the digest only with the caller's subscriptions, whose number is bounded.
// Using the digest in the route keeps the endpoint credential out of URLs and their logs.
func DeleteByID(ctx context.Context, tx pgx.Tx, login string, digest []byte) (bool, error) {
	var removed bool
	err := store.AsOwnerIn(ctx, tx, store.OwnerManagesPushSubscriptions, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			delete from push_subscriptions
			where login = $1 and sha256(convert_to(endpoint, 'UTF8')) = $2
			returning true
		`, login, digest).Scan(&removed)
	})
	return scanDeleted(ctx, removed, err)
}

func scanDeleted(ctx context.Context, removed bool, err error) (bool, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, subscriptionDBError(ctx, "remove the caller's push subscription", err)
	}
	return removed, nil
}

func Logins(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct login from push_subscriptions order by login`)
	if err != nil {
		return nil, subscriptionDBError(ctx, "read push subscribers", err)
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, subscriptionDBError(ctx, "read push subscribers", err)
	}
	return logins, nil
}

// DeleteOfEndedSessions deletes the login's subscriptions that a session of an earlier generation
// stored, and keeps those of a sign-in made since the sessions ended.
func DeleteOfEndedSessions(ctx context.Context, q store.Queryer, login string) error {
	rows, err := q.Query(ctx, `
		delete from push_subscriptions s using user_sessions u
		where s.login = $1 and u.login = s.login and s.session_generation < u.generation
	`, login)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	return subscriptionDBError(ctx, "remove push subscriptions", err)
}

func subscriptionDBError(ctx context.Context, operation string, err error) error {
	switch {
	case err == nil:
		return nil
	case store.ClientLeft(ctx, err):
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	}
	if pg := store.ReadSQLState(err).PgError(); pg != nil {
		*pg = pgconn.PgError{Code: pg.Code, Message: operation}
		return pg
	}
	if refused, ok := errors.AsType[*store.BeforeCommitError](err); ok {
		return fmt.Errorf("%s: %w", operation, refused)
	}
	return errors.New(operation)
}
