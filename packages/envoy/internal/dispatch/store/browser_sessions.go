package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// EnsureSessionIn gets the existing generation or creates the first, using the caller's transaction if supplied.
func EnsureSessionIn(ctx context.Context, q Queryer, login string) (int64, error) {
	var generation int64
	err := q.QueryRow(ctx, `insert into user_sessions (login) values ($1)
		on conflict (login) do nothing returning generation`, login).Scan(&generation)
	if err == nil {
		return generation, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("ensure a login's session: %w", err)
	}
	generation, found, err := CurrentSessionGeneration(ctx, q, login)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, errors.New("ensure a login's session: session row disappeared")
	}
	return generation, nil
}

func CurrentSessionGeneration(ctx context.Context, q Queryer, login string) (int64, bool, error) {
	var generation int64
	if err := q.QueryRow(ctx, `select generation from user_sessions where login = $1`, login).Scan(&generation); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("read a login's session generation: %w", err)
	}
	return generation, true, nil
}

// RevokeBrowserSessionsIn advances the generation whose previous values signed browser cookies.
func RevokeBrowserSessionsIn(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, login string) error {
	_, err := q.Exec(ctx, `insert into user_sessions (login, generation) values ($1, 1)
		on conflict (login) do update set generation = user_sessions.generation + 1`, login)
	return err
}
