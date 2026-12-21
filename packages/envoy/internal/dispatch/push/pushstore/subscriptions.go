package pushstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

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
	return pgx.BeginFunc(ctx, beginner, func(tx pgx.Tx) error {
		// Concurrent devices for the same person must each trim the set left by the last PUT.
		if _, err := tx.Exec(ctx, `select 1 from people where email = $1 for no key update`, s.Login); err != nil {
			return fmt.Errorf("lock the push subscriber: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
			values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (endpoint) do update set
				login = excluded.login, p256dh = excluded.p256dh, auth = excluded.auth,
				origin = excluded.origin, session_generation = excluded.session_generation,
				device_label = excluded.device_label, noticed_at = null,
				last_success_at = case when push_subscriptions.login = excluded.login then push_subscriptions.last_success_at end,
				last_failure_at = case when push_subscriptions.login = excluded.login then push_subscriptions.last_failure_at end
		`, s.Endpoint, s.Login, s.P256dh, s.Auth, s.Origin, s.SessionGeneration, s.DeviceLabel); err != nil {
			return fmt.Errorf("store the push subscription: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from push_deliveries where endpoint = $1 and login <> $2`, s.Endpoint, s.Login); err != nil {
			return fmt.Errorf("remove the previous subscriber's push deliveries: %w", err)
		}
		if s.Origin == canonicalOrigin && len(formerOrigins) != 0 {
			if _, err := tx.Exec(ctx, `
				delete from push_subscriptions where login = $1 and device_label = $2 and origin = any($3::text[])
			`, s.Login, s.DeviceLabel, formerOrigins); err != nil {
				return fmt.Errorf("remove the former-address push subscription: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `
			delete from push_subscriptions where login = $1 and endpoint in (
				select endpoint from push_subscriptions where login = $1 and endpoint <> $2
				order by last_success_at desc nulls last, created_at desc, endpoint offset $3
			)
		`, s.Login, s.Endpoint, subscriptionLimit-1); err != nil {
			return fmt.Errorf("trim the subscriber's devices: %w", err)
		}
		return nil
	})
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
		return false, fmt.Errorf("remove the caller's push subscription: %w", err)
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
		return nil, fmt.Errorf("read push subscriptions: %w", err)
	}
	rowsOfPeople, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Subscription, error) {
		var s Subscription
		err := row.Scan(&s.Endpoint, &s.Login, &s.P256dh, &s.Auth, &s.Origin, &s.DeviceLabel, &s.SessionGeneration)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("read push subscriptions: %w", err)
	}
	return rowsOfPeople, nil
}

func Logins(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct login from push_subscriptions order by login`)
	if err != nil {
		return nil, fmt.Errorf("read push subscribers: %w", err)
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read push subscribers: %w", err)
	}
	return logins, nil
}

func DeleteForLogin(ctx context.Context, q store.Queryer, login string) error {
	return deleteSubscriptions(ctx, q, `delete from push_subscriptions where login = $1`, login)
}

func DeleteEndpoint(ctx context.Context, q store.Queryer, endpoint string) error {
	return deleteSubscriptions(ctx, q, `delete from push_subscriptions where endpoint = $1`, endpoint)
}

func deleteSubscriptions(ctx context.Context, q store.Queryer, sql, arg string) error {
	rows, err := q.Query(ctx, sql, arg)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	if err != nil {
		return fmt.Errorf("remove push subscriptions: %w", err)
	}
	return nil
}
