// Package access stands in for the access predicate a write answers not found by.
package access

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

func CredentialCovers(project string) bool { return project != "" }

const announceSessionAccess = `pg_notify('` + sessionAccessChannel + `', '')`

const sessionAccessChannel = "dispatch_session_access_changed"

func TieSession(ctx context.Context, pool *pgxpool.Pool, session, login string) error {
	var written int
	return pool.QueryRow(ctx, `
		with locked as (
			select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))
		), written as (
			insert into session_owners (session_id, login)
			select $1, $2 from locked
			where not exists (
				select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)
			returning 1
		)
		select count(*), (select `+announceSessionAccess+` from written limit 1) from written
	`, session, login, "session owner").Scan(&written, nil)
}
