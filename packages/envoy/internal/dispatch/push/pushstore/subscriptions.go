package pushstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Subscription struct {
	Endpoint, Login, P256dh, Auth, Origin, DeviceLabel string
	SessionGeneration                                  int64
}

const subscriptionLimit = 20

// Put changes the endpoint's owner, its deliveries and the caller's subscription set atomically.
func Put(ctx context.Context, q store.Queryer, s Subscription, canonicalOrigin string, formerOrigins []string) error {
	beginner, ok := q.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("storing a push subscription requires a transaction")
	}
	err := pgx.BeginFunc(ctx, beginner, func(tx pgx.Tx) error {
		// Concurrent devices for the same person must each trim the set left by the last registration.
		if _, err := tx.Exec(ctx, `select 1 from people where email = $1 for no key update`, s.Login); err != nil {
			return err
		}
		// A page reload re-stores the endpoint. That does not make the device new to the sender.
		changed, err := tx.Exec(ctx, `
			insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
			values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (endpoint) do update set
				login = excluded.login, p256dh = excluded.p256dh, auth = excluded.auth,
				origin = excluded.origin, session_generation = excluded.session_generation,
				device_label = excluded.device_label,
				noticed_at = case when push_subscriptions.login = excluded.login
					and push_subscriptions.session_generation = excluded.session_generation
					then push_subscriptions.noticed_at end,
				last_success_at = case when push_subscriptions.login = excluded.login then push_subscriptions.last_success_at end,
				last_failure_at = case when push_subscriptions.login = excluded.login then push_subscriptions.last_failure_at end
			where push_subscriptions.login <> excluded.login
				or push_subscriptions.session_generation <= excluded.session_generation
		`, s.Endpoint, s.Login, s.P256dh, s.Auth, s.Origin, s.SessionGeneration, s.DeviceLabel)
		if err != nil {
			return err
		}
		// An in-flight request from a revoked session cannot overwrite the newer registration.
		if changed.RowsAffected() == 0 {
			return nil
		}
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
		if _, err := tx.Exec(ctx, `
			delete from push_subscriptions where login = $1 and endpoint in (
				select endpoint from push_subscriptions where login = $1 and endpoint <> $2
				order by last_success_at desc nulls last, created_at desc, endpoint offset $3
			)
		`, s.Login, s.Endpoint, subscriptionLimit-1); err != nil {
			return err
		}
		return nil
	})
	return subscriptionDBError("store the push subscription", err)
}

func Delete(ctx context.Context, q store.Queryer, login, endpoint string) (bool, error) {
	var removed bool
	err := q.QueryRow(ctx, `delete from push_subscriptions where login = $1 and endpoint = $2 returning true`, login, endpoint).Scan(&removed)
	return scanDeleted(removed, err)
}

// DeleteByID compares the digest only with the caller's subscriptions, whose number is bounded.
// Using the digest in the route keeps the endpoint credential out of URLs and their logs.
func DeleteByID(ctx context.Context, q store.Queryer, login string, digest []byte) (bool, error) {
	var removed bool
	err := q.QueryRow(ctx, `
		delete from push_subscriptions
		where login = $1 and sha256(convert_to(endpoint, 'UTF8')) = $2
		returning true
	`, login, digest).Scan(&removed)
	return scanDeleted(removed, err)
}

func scanDeleted(removed bool, err error) (bool, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, subscriptionDBError("remove the caller's push subscription", err)
	}
	return removed, nil
}

func ForLogins(ctx context.Context, q store.Queryer, logins []string) ([]Subscription, error) {
	if len(logins) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select endpoint, login, p256dh, auth, origin, device_label, session_generation
		from push_subscriptions where login = any($1::text[]) order by login, endpoint
	`, logins)
	if err != nil {
		return nil, subscriptionDBError("read push subscriptions", err)
	}
	rowsOfPeople, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Subscription, error) {
		var s Subscription
		err := row.Scan(&s.Endpoint, &s.Login, &s.P256dh, &s.Auth, &s.Origin, &s.DeviceLabel, &s.SessionGeneration)
		return s, err
	})
	if err != nil {
		return nil, subscriptionDBError("read push subscriptions", err)
	}
	return rowsOfPeople, nil
}

func Logins(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct login from push_subscriptions order by login`)
	if err != nil {
		return nil, subscriptionDBError("read push subscribers", err)
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, subscriptionDBError("read push subscribers", err)
	}
	return logins, nil
}

func DeleteForLogin(ctx context.Context, q store.Queryer, login string) error {
	rows, err := q.Query(ctx, `delete from push_subscriptions where login = $1`, login)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	return subscriptionDBError("remove push subscriptions", err)
}

// A driver error can contain a subscription's endpoint or device keys. Keep only the
// operation, the database error code, and cancellation sentinels, never the driver message.
func subscriptionDBError(operation string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	}
	if pg := store.ReadSQLState(err).PgError(); pg != nil {
		return &pgconn.PgError{Code: pg.Code, Message: operation}
	}
	return errors.New(operation)
}
