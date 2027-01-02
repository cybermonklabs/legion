package peoplestore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}
type PgSessionStore struct {
	pool *store.Pool
}

func NewPgSessionStore(pool *store.Pool) *PgSessionStore {
	return &PgSessionStore{pool: pool}
}

func (s *PgSessionStore) EnsureSession(ctx context.Context, login string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("ensure session: Postgres pool required")
	}
	return store.EnsureSessionIn(ctx, s.pool, login)
}

func (s *PgSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	if s == nil || s.pool == nil {
		return 0, false, errors.New("read session generation: Postgres pool required")
	}
	return s.CurrentSessionGenerationOn(ctx, s.pool, login)
}

// CurrentSessionGenerationOn rechecks the session on the connection already
// held by a command transaction.
func (s *PgSessionStore) CurrentSessionGenerationOn(ctx context.Context, q RowQuerier, login string) (int64, bool, error) {
	if s == nil || s.pool == nil || q == nil {
		return 0, false, errors.New("read session generation: Postgres pool required")
	}
	var generation int64
	if err := q.QueryRow(ctx, `select generation from user_sessions where login = $1`, login).Scan(&generation); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("read a login's session generation: %w", err)
	}
	return generation, true, nil
}

func (s *PgSessionStore) RevokeSessions(ctx context.Context, login string) error {
	if s == nil || s.pool == nil {
		return errors.New("revoke sessions: Postgres pool required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the revoke of a login's sessions: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := store.RevokeBrowserSessionsIn(ctx, tx, login); err != nil {
		return fmt.Errorf("revoke a login's sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the revoke of a login's sessions: %w", err)
	}
	return nil
}

var _ auth.SessionStore = (*PgSessionStore)(nil)
