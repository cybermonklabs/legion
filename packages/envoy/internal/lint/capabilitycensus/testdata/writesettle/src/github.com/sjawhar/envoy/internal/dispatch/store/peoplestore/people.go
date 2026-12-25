package peoplestore

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

type PgPeopleStore struct{ pool *pgxpool.Pool }

func NewPeople(pool *pgxpool.Pool) *PgPeopleStore { return &PgPeopleStore{pool: pool} }

func (s *PgPeopleStore) Record(ctx context.Context, email string) error {
	_, err := s.pool.Exec(ctx, `
		with stale as (
			update people set last_request_at = now() where email = $1 and (last_request_at is null or last_request_at < now() - interval '1 hour')
			returning 1
		)
		insert into people (email, last_request_at)
		select $1, now() where not exists (select 1 from stale)
		on conflict (email) do nothing
	`, email)
	return err
}

func (s *PgPeopleStore) Confirm(ctx context.Context, email, refreshToken string) error {
	_, err := s.pool.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1`, email, refreshToken)
	return err
}

func (s *PgPeopleStore) ConfirmSubject(ctx context.Context, email, subject, refreshToken string) error {
	_, err := s.pool.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1 and sub is not distinct from $3`, email, refreshToken, subject)
	return err
}

func (s *PgPeopleStore) End(ctx context.Context, email string) error {
	_, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email)
	return err
}

func (s *PgPeopleStore) EndSubject(ctx context.Context, email, subject string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var stored string
	if err := tx.QueryRow(ctx, `select coalesce(sub, '') from people where email = $1 for update`, email).Scan(&stored); err != nil {
		return false, err
	}
	if stored != subject {
		return false, nil
	}
	if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

const revokeSessionsSQL = `
	insert into user_sessions (login, generation) values ($1, 1)
	on conflict (login) do update set generation = user_sessions.generation + 1
`

type PgSessionStore struct{ pool *pgxpool.Pool }

func NewSessions(pool *pgxpool.Pool) *PgSessionStore { return &PgSessionStore{pool: pool} }

func (s *PgSessionStore) RevokeSessions(ctx context.Context, login string) error {
	_, err := s.pool.Exec(ctx, revokeSessionsSQL, login)
	return err
}
