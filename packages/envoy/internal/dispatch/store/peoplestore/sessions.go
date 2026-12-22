package peoplestore

import (
	"context"
	"errors"
	"fmt"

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
	return store.EnsureSessionIn(ctx, s.pool, login)
}

// CurrentSessionGeneration reads the current generation. A missing row does
// not authenticate a signed browser cookie.
func (s *PgSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	if s == nil || s.pool == nil {
		return 0, false, errors.New("read session generation: Postgres pool required")
	}
	return store.CurrentSessionGeneration(ctx, s.pool, login)
}

// RevokeSessions advances the user's generation, invalidating every previously
// issued signed browser cookie for that login.
func (s *PgSessionStore) RevokeSessions(ctx context.Context, login string) error {
	if s == nil || s.pool == nil {
		return errors.New("revoke sessions: Postgres pool required")
	}
	if err := store.RevokeBrowserSessionsIn(ctx, s.pool, login); err != nil {
		return fmt.Errorf("revoke a login's sessions: %w", err)
	}
	return nil
}

var _ auth.SessionStore = (*PgSessionStore)(nil)
