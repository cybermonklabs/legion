package api

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

func (s *server) resolveStores(ctx context.Context, pool *pgxpool.Pool) error {
	people, sessions := peoplestore.NewPeople(pool), peoplestore.NewSessions(pool)
	_, spent := dpopreplay.New(pool).CheckAndSetDPoPProofUsed(ctx, "", "", nil, nil)
	_, ended := people.EndSubject(ctx, "", "")
	return firstError(s.lookUpPersonalToken(ctx, pool, pool == nil), access.TieSession(ctx, pool, "", ""), spent, people.Record(ctx, ""),
		people.Confirm(ctx, "", ""), people.ConfirmSubject(ctx, "", "", ""), people.End(ctx, ""), sessions.RevokeSessions(ctx, ""), ended,
		tieSessionSettingTheSession(ctx, pool), tieSessionLockingTwice(ctx, pool), tieSessionCallingUnproven(ctx, pool), endSubjectCallingUnproven(ctx, pool))
}

const agentTokenUse = `set last_used_at = now()
		where token_hash = $1
		  and revoked_at is null
		  and expires_at > now()
		  and (last_used_at is null or last_used_at < now() - interval '1 minute')`

func (s *server) lookUpPersonalToken(ctx context.Context, pool *pgxpool.Pool, readOnly bool) error {
	recordUse := `update agent_tokens ` + agentTokenUse
	if readOnly {
		recordUse = `update agent_read_tokens ` + agentTokenUse
	}
	_, err := pool.Exec(ctx, recordUse, "")
	return err
}

func tieSessionSettingTheSession(ctx context.Context, pool *pgxpool.Pool) error {
	return pool.QueryRow(ctx, `with locked as (select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))), written as (insert into session_owners (session_id, login) select $1, $2 from locked where not exists (select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2) returning 1) select count(*), set_config('dispatch.owner', $2, false), (select pg_notify('dispatch_session_access_changed', '') from written limit 1) from written`, "", "", "").Scan(nil, nil, nil)
}

func tieSessionLockingTwice(ctx context.Context, pool *pgxpool.Pool) error {
	return pool.QueryRow(ctx, `with locked as (select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text)), pg_advisory_xact_lock_shared(hashtext($1), 0)), written as (insert into session_owners (session_id, login) select $1, $2 from locked where not exists (select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2) returning 1) select count(*), (select pg_notify('dispatch_session_access_changed', '') from written limit 1) from written`, "", "", "").Scan(nil, nil)
}

func tieSessionCallingUnproven(ctx context.Context, pool *pgxpool.Pool) error {
	return pool.QueryRow(ctx, `with locked as (select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))), written as (insert into session_owners (session_id, login) select $1, $2 from locked where not exists (select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2) returning 1) select count(*), session_audit($1), (select pg_notify('dispatch_session_access_changed', '') from written limit 1) from written`, "", "", "").Scan(nil, nil, nil)
}

func endSubjectCallingUnproven(ctx context.Context, pool *pgxpool.Pool) error {
	var stored string
	return pool.QueryRow(ctx, `select coalesce(sub, '') || subject_audit($1) from people where email = $1 for update`, "").Scan(&stored)
}
