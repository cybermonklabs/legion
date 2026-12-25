package peoplestore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

const sessionGenerationSQL = `select generation from user_sessions where login = $1`

func (s *PgSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	if s == nil || s.pool == nil {
		return 0, false, errors.New("read session generation: Postgres pool required")
	}
	return scanSessionGeneration(s.pool.QueryRow(ctx, sessionGenerationSQL, login))
}

// CurrentSessionGenerationWithReads sends the generation check ahead of the
// caller's other reads so they can share its database exchange.
func (s *PgSessionStore) CurrentSessionGenerationWithReads(ctx context.Context, login string, reads *pgx.Batch) (int64, bool, error) {
	if s == nil || s.pool == nil {
		return 0, false, errors.New("read session generation: Postgres pool required")
	}
	var generation int64
	var found bool
	var batch pgx.Batch
	batch.Queue(sessionGenerationSQL, login).QueryRow(func(row pgx.Row) error {
		var err error
		generation, found, err = scanSessionGeneration(row)
		return err
	})
	batch.QueuedQueries = append(batch.QueuedQueries, reads.QueuedQueries...)
	if err := s.pool.SendBatch(ctx, &batch).Close(); err != nil {
		return 0, false, err
	}
	return generation, found, nil
}

func scanSessionGeneration(row pgx.Row) (int64, bool, error) {
	var generation int64
	if err := row.Scan(&generation); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("read a login's session generation: %w", err)
	}
	return generation, true, nil
}

const revokeSessionsSQL = `
	insert into user_sessions (login, generation) values ($1, 1)
	on conflict (login) do update set generation = user_sessions.generation + 1
`

func (s *PgSessionStore) RevokeSessions(ctx context.Context, login string) error {
	if s == nil || s.pool == nil {
		return errors.New("revoke sessions: Postgres pool required")
	}
	if _, err := s.pool.Exec(ctx, revokeSessionsSQL, login); err != nil {
		return fmt.Errorf("revoke a login's sessions: %w", err)
	}
	return nil
}

var _ auth.SessionStore = (*PgSessionStore)(nil)
