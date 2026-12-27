package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MaxSessionIDBytes is the longest session id that agent_sessions records, the longest address of a
// graph node. A longer one has no row, so it belongs to no project and no person is its only user.
const MaxSessionIDBytes = 1024

// SessionLockNamespace is the class of a session's first-use lock, apart from OwnerLockNamespace, so that no session
// shares a lock with a room.
const SessionLockNamespace int32 = 0x53455353

const firstUseLock = `select pg_advisory_xact_lock($1, hashtext($2::text))`

const limitSessionUse = `
	select set_config('transaction_timeout', '0', true) where current_setting('transaction_timeout')::interval > interval '5 s';
	select set_config('transaction_timeout', '5s', true) where current_setting('transaction_timeout') = '0';
	select set_config('lock_timeout', ceil(extract(epoch from current_setting('transaction_timeout')::interval) * 800)::text, true)
	where current_setting('lock_timeout')::interval not between interval '1 ms' and current_setting('transaction_timeout')::interval * 0.8`

func lockFirstUse(ctx context.Context, tx pgx.Tx, session string) error {
	return ExecLockWait(ctx, tx, firstUseLock, SessionLockNamespace, session)
}

func tryLockFirstUses(ctx context.Context, tx pgx.Tx, sessions []string) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select coalesce(bool_and(pg_try_advisory_xact_lock($1, hashtext(named.session))), true)
		from (select distinct unnest($2::text[]) as session) named`, SessionLockNamespace, sessions).Scan(&held); err != nil {
		return false, fmt.Errorf("try the first-use locks of %d sessions: %w", len(sessions), err)
	}
	return held, nil
}

// SessionUse is one use of an agent session: a credential proved the session, or named it as the
// writer of a request.
type SessionUse struct {
	Session string
	// Person is the canonical login of the person whom the credential acts for, and empty for a
	// credential of no person.
	Person string
	// Project is the one project that the credential itself is held to, whoever it acts for.
	Project string
	// Projects are the projects that the credential's list names.
	Projects []string
	// Broker says that the secrets broker issued the credential, and not Dispatch.
	Broker bool
}

// RecordSessionUse records use in the session's row of agent_sessions, and makes the row at the
// session's first use. The first credential that is held to one project gives the session that
// project for good: a broker token of one project, or a token of a limited member whose list names
// one. A limited member's personal token gives it only while that member is the session's only user.
// The row names the only person whose credentials used the session, and nobody once another person's
// credential, or one of no person, has, or where Dispatch held writes or an owner of the session
// before the row.
//
// It answers false while a later identical use can still place the session: its project may not
// exist yet, or its only project is not held until the person becomes a limited member.
//
// Every write that names a session with no row waits for that session's first use, and a process that hangs ends
// nothing itself. So Postgres ends the transaction of a use after at most 5 seconds and closes its connection, and
// ends a wait for a lock sooner, which keeps the connection. A longer limit goes to 0 first, since Postgres arms the
// limit of a running transaction anew only from 0, and a stricter one stays. A caller does no other work in a
// transaction that it passes.
func RecordSessionUse(ctx context.Context, q Queryer, use SessionUse) (bool, error) {
	if len(use.Session) > MaxSessionIDBytes {
		return true, nil
	}
	if tx, ok := q.(pgx.Tx); ok {
		return recordSessionUseIn(ctx, tx, use)
	}
	pool, ok := q.(*Pool)
	if !ok {
		return false, fmt.Errorf("record session use: %T is neither a transaction nor a pool", q)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	settled, err := recordSessionUseIn(ctx, tx, use)
	if err != nil {
		return false, err
	}
	return settled, tx.Commit(ctx)
}

func recordSessionUseIn(ctx context.Context, tx pgx.Tx, use SessionUse) (bool, error) {
	if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
		return false, fmt.Errorf("limit the transaction that records a use of the session %s: %w", use.Session, err)
	}
	var known bool
	if err := tx.QueryRow(ctx, `select exists (select from public.agent_sessions where id = $1)`, use.Session).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether the session %s was used before: %w", use.Session, err)
	}
	// The statement that decides the first use must start after the lock: it cannot see what committed during its own wait.
	if !known {
		if err := lockFirstUse(ctx, tx, use.Session); err != nil {
			return false, fmt.Errorf("wait for what names the session %s: %w", use.Session, err)
		}
	}
	projects := use.Projects
	if projects == nil {
		projects = []string{}
	}
	var settled bool
	if err := tx.QueryRow(ctx, recordSessionUse, use.Session, use.Person, use.Project, projects, use.Broker).Scan(&settled); err != nil {
		return false, fmt.Errorf("record a use of the session %s: %w", use.Session, err)
	}
	return settled, nil
}

const recordSessionUse = `
	with credential as (
		select nullif($2::text, '') as person, $5::boolean as broker, $4::text[] as projects, held.project as named,
			(select p.key from public.projects p where p.key = held.project) as project
		from (select case when $3::text <> '' then $3::text
			when cardinality($4::text[]) = 1 and exists (
				select from public.people member where member.email = $2::text and member.member_kind = 'restricted')
				then ($4::text[])[1] end as project) held
	), first_use as (
		select case when exists (select from public.agent_sessions s where s.id = $1::text) then false
			else not exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = $1::text)
				and not exists (select from public.session_owners o where o.session_id = $1::text)
				and not exists (select from public.events e where e.actor -> 'act' ->> 'session' = $1::text)
			end as is_first
	), written as (
		insert into public.agent_sessions as held (id, person, project_key, placed_by_broker, target_project_keys)
		select $1::text, case when first_use.is_first then c.person end, placed.project, case when placed.project is not null then c.broker end,
			array(select distinct listed from unnest(c.projects) listed order by listed)
		from credential c left join first_use on true
		cross join lateral (select case when c.broker or (first_use.is_first and c.person is not null) then c.project end as project) placed
		on conflict (id) do update set
			person = case when held.person = $2::text then held.person end,
			project_key = coalesce(held.project_key, (select c.project from credential c where c.broker or held.person = c.person)),
			placed_by_broker = coalesce(held.placed_by_broker, (select c.broker from credential c where c.project is not null and (c.broker or held.person = c.person))),
			target_project_keys = array(select distinct listed from unnest(held.target_project_keys || $4::text[]) listed order by listed)
		where held.person <> $2::text
			or not held.target_project_keys @> $4::text[]
			or held.project_key is null and exists (select from credential c where c.project is not null and (c.broker or held.person = c.person))
		returning project_key, person
	)
	select coalesce(
		(select s.project_key is not null or (not c.broker and s.person is distinct from c.person) from written s),
		(select s.project_key is not null or (not c.broker and s.person is distinct from c.person)
			from public.agent_sessions s where s.id = $1::text), false)
		or (c.named is null and (c.person is null or cardinality(c.projects) <> 1))
	from credential c`

// sessionEvents names the sessions, with their projects and people, of the events that were written
// on the given side of the migration that made agent_sessions.
func sessionEvents(side string) string {
	return `
	with named as (
		select distinct writer.session, writer.project, lower(writer.person) as person
		from public.events e
		cross join lateral (values
			(case when e.actor ->> 'kind' = 'session' then e.actor ->> 'id' end, e.actor ->> 'project', e.actor ->> 'owner'),
			(e.actor -> 'act' ->> 'session', null, case when e.actor ->> 'kind' = 'user' then e.actor ->> 'id' else e.actor ->> 'owner' end)
		) writer (session, project, person)
		where e.ctid >= $1::tid and e.ctid < $2::tid
			and e.created_at ` + side + ` (select migration.applied_at from public.schema_migrations migration where migration.name like '%\_agent\_sessions.up.sql')
			and writer.session <> '' and octet_length(writer.session) <= 1024
	)`
}

const sessionsWithoutARow = `
	select coalesce(array_agg(distinct named.session order by named.session), '{}') from named
	where not exists (select from public.agent_sessions held where held.id = named.session)`

// newSessionsOfEvents names the sessions that sessionsOfEvents makes a row for in the same blocks, and
// newSessionsOfLaterEvents those of sessionsOfLaterEvents.
var (
	newSessionsOfEvents      = sessionEvents("<") + sessionsWithoutARow
	newSessionsOfLaterEvents = sessionEvents(">=") + sessionsWithoutARow
)

// sessionsOfLaterEvents adds what an older build wrote beside the first release that recorded a session's
// uses: a project that a later event names, and that a second person used the session, or one unknown.
var sessionsOfLaterEvents = sessionEvents(">=") + `, stored as (
		select session, coalesce(array_agg(distinct project) filter (where project <> ''), '{}') as projects,
			case when count(*) filter (where coalesce(person, '') = '') = 0 and count(distinct person) = 1 then max(person) end as person
		from named group by session
	), stale as materialized (
		select stored.session, stored.projects, case when lower(held.person) = stored.person then held.person end as person
		from stored left join public.agent_sessions held on held.id = stored.session
		where held.id is null or lower(held.person) is distinct from stored.person and held.person is not null
			or not held.target_project_keys @> stored.projects
	), written as (
		insert into public.agent_sessions as held (id, person, target_project_keys)
		select session, person, projects from stale
		on conflict (id) do update set person = case when held.person = excluded.person then held.person end,
			target_project_keys = array(select distinct listed from unnest(held.target_project_keys || excluded.target_project_keys) listed order by listed)
	)
	select count(*) from stale`

// sessionsOfOtherOwners clears the person of a session that session_owners ties to another one.
const sessionsOfOtherOwners = `
	with changed as (
		update public.agent_sessions held set person = null
		where held.ctid >= $1::tid and held.ctid < $2::tid and held.person is not null
			and exists (select from public.session_owners tied where tied.session_id = held.id and lower(tied.login) <> lower(held.person))
		returning 1
	)
	select count(*) from changed`

var sessionsOfEvents = sessionEvents("<") + `, stored as (
		select session, coalesce(array_agg(distinct project) filter (where project <> ''), '{}') as projects from named group by session
	), stale as materialized (
		select stored.* from stored left join public.agent_sessions held on held.id = stored.session
		where held.id is null or held.person is not null or not held.target_project_keys @> stored.projects
	), written as (
		insert into public.agent_sessions as held (id, target_project_keys)
		select session, projects from stale
		on conflict (id) do update set person = null,
			target_project_keys = array(select distinct listed from unnest(held.target_project_keys || excluded.target_project_keys) listed order by listed)
	)
	select count(*) from stale`
