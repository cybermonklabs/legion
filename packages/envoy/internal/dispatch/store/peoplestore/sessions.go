package peoplestore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PgSessionStore records the generation used to revoke signed browser sessions. Its errors say
// what failed and never whose login it was, as PgPeopleStore's do: a caller that logs one and
// means to name the person names the login beside it, as the sign-in routes' lines do, and one
// that logs it alone names nobody.
type PgSessionStore struct {
	pool *store.Pool
}

// NewPgSessionStore returns a SessionStore backed by pool.
func NewPgSessionStore(pool *store.Pool) *PgSessionStore {
	return &PgSessionStore{pool: pool}
}

func (s *PgSessionStore) EnsureSession(ctx context.Context, login string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("ensure session: Postgres pool required")
	}
	var generation int64
	err := s.pool.QueryRow(ctx, `
		insert into user_sessions (login) values ($1)
		on conflict (login) do nothing
		returning generation
	`, login).Scan(&generation)
	if err == nil {
		return generation, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("ensure a login's session: %w", err)
	}
	generation, found, err := s.CurrentSessionGeneration(ctx, login)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, errors.New("ensure a login's session: session row disappeared")
	}
	return generation, nil
}

// CurrentSessionGeneration reads the current generation through the store's pool
// (SessionGenerationOn).
func (s *PgSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	if s == nil || s.pool == nil {
		return 0, false, errors.New("read session generation: Postgres pool required")
	}
	return SessionGenerationOn(ctx, s.pool, login)
}

// SessionGenerationOn reads login's current session generation through q, a pool or a
// transaction; found is false where login holds none. A missing row does not authenticate a
// signed browser cookie.
func SessionGenerationOn(ctx context.Context, q store.Queryer, login string) (generation int64, found bool, err error) {
	if err := q.QueryRow(ctx, `select generation from user_sessions where login = $1`, login).Scan(&generation); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("read a login's session generation: %w", err)
	}
	return generation, true, nil
}

// revokeSessionsSQL advances $1's session generation, creating its row at generation 1. The
// domain-mode people writes run it inside their own transaction, under the people row's lock: a
// sign-in under another subject (PgPeopleStore.SignInSubject) and a confirmation's end
// (PgPeopleStore.EndSubject).
const revokeSessionsSQL = `
	insert into user_sessions (login, generation) values ($1, 1)
	on conflict (login) do update set generation = user_sessions.generation + 1
`

// RevokeSessions advances the user's generation, invalidating every previously
// issued signed browser cookie for that login. It writes in a transaction of its own: a write
// attempt records a bare write as durable before it is sent (store's bareStatement), so only a
// conflict PostgreSQL answers inside a transaction leaves the attempt free to run again.
func (s *PgSessionStore) RevokeSessions(ctx context.Context, login string) error {
	if s == nil || s.pool == nil {
		return errors.New("revoke sessions: Postgres pool required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the revoke of a login's sessions: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, revokeSessionsSQL, login); err != nil {
		return fmt.Errorf("revoke a login's sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the revoke of a login's sessions: %w", err)
	}
	return nil
}

var _ auth.SessionStore = (*PgSessionStore)(nil)
