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

// LockWaits orders the sender's comparison and the enrollment snapshot, for which Put takes the same
// lock in its turn. Both transactions use read committed so their reads see the preceding holder's
// writes.
func LockWaits(ctx context.Context, tx pgx.Tx) error {
	_, err := advisorystore.LockPushWaits().Exec(ctx, tx)
	return err
}

func lockPerson(ctx context.Context, tx pgx.Tx, login string) error {
	_, err := store.LockRows(ctx, tx, `select 1 from people where email = $1 for no key update`, login)
	return err
}

type ReadWaitingIDs func(context.Context, store.Queryer, string, time.Time) ([]string, error)

// Put changes the endpoint's owner, its deliveries and the caller's subscription set atomically. It
// waits for its locks in its turn (store.Pool.BeginInTurn), since each enrollment of every person
// takes the lock of the push waits.
func Put(ctx context.Context, pool *store.Pool, s Subscription, canonicalOrigin string, formerOrigins []string, waitingIDs ReadWaitingIDs) error {
	tx, err := pool.BeginInTurnAt(ctx, pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: advisorystore.PushWaitsAdvisoryKey}); err != nil {
			return err
		}
		return lockPerson(ctx, tx, s.Login)
	})
	if err == nil {
		defer func() { _ = store.Rollback(ctx, tx) }()
		if err = put(ctx, tx, s, canonicalOrigin, formerOrigins, waitingIDs); err == nil {
			err = tx.Commit(ctx)
		}
	}
	return subscriptionDBError(ctx, "store the push subscription", err)
}

func put(ctx context.Context, tx pgx.Tx, s Subscription, canonicalOrigin string, formerOrigins []string, waitingIDs ReadWaitingIDs) error {
	var alreadyEnrolled, stored bool
	if err := store.AsOwner(ctx, tx, store.OwnerManagesPushSubscriptions, func(tx pgx.Tx) (err error) {
		alreadyEnrolled, stored, err = storeSubscription(ctx, tx, s)
		return err
	}); err != nil || !stored {
		return err
	}
	if !alreadyEnrolled {
		if err := seedWaits(ctx, tx, s.Login, waitingIDs); err != nil {
			return err
		}
	}
	return store.AsOwner(ctx, tx, store.OwnerManagesPushSubscriptions, func(tx pgx.Tx) error {
		return deleteReplaced(ctx, tx, s, canonicalOrigin, formerOrigins)
	})
}

func storeSubscription(ctx context.Context, tx pgx.Tx, s Subscription) (alreadyEnrolled, stored bool, err error) {
	if err := tx.QueryRow(ctx, `
		select exists (select from push_subscriptions where login = $1)
	`, s.Login).Scan(&alreadyEnrolled); err != nil {
		return false, false, err
	}
	changed, err := tx.Exec(ctx, `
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
	`, s.Endpoint, s.Login, s.P256dh, s.Auth, s.Origin, s.SessionGeneration, s.DeviceLabel)
	return alreadyEnrolled, changed.RowsAffected() != 0, err
}

func deleteReplaced(ctx context.Context, tx pgx.Tx, s Subscription, canonicalOrigin string, formerOrigins []string) error {
	if _, err := tx.Exec(ctx, `delete from push_deliveries where endpoint = $1 and login <> $2`, s.Endpoint, s.Login); err != nil {
		return err
	}
	if s.Origin == canonicalOrigin && len(formerOrigins) != 0 {
		if _, err := tx.Exec(ctx, `
			delete from push_subscriptions where login = $1 and device_label = $2 and origin = any($3::text[])
		`, s.Login, s.DeviceLabel, formerOrigins); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `
		delete from push_subscriptions where login = $1 and endpoint in (
			select endpoint from push_subscriptions where login = $1 and endpoint <> $2
			order by last_success_at desc nulls last, created_at desc, endpoint offset $3
		)
	`, s.Login, s.Endpoint, subscriptionLimit-1)
	return err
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
	err := store.AsOwner(ctx, tx, store.OwnerManagesPushSubscriptions, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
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
	return errors.New(operation)
}
