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

const sessionRowLock = `select from public.agent_sessions where id = $1 for update`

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

// SessionUse is one use of an agent session: a credential proved the session, or named it as the writer of a request.
// Person is the canonical login of the person whom the credential acts for, and empty for a credential of no person.
// Project is the one project that the credential itself is held to, whoever it acts for. Projects are the projects that
// its list names, and none where it has no list. Broker says that the secrets broker issued it, and not Dispatch. AtEdge
// says that an edge listener reports the use: it stands at a public address, and whoever breaks into it can name any
// session and any credential.
type SessionUse struct {
	Session  string
	Person   string
	Project  string
	Projects []string
	Broker   bool
	AtEdge   bool
}

func (use SessionUse) proves() bool { return use.Broker && !use.AtEdge }

// RecordSessionUse records use in the session's row of agent_sessions, and makes the row at the
// session's first use. The first credential that is held to one project gives the session that
// project for good: a broker token of one project, or a token of a limited member whose list names
// one. A limited member's personal token gives it only while that member is the session's only user,
// and after the first use only where dispatch_session_reader_person says so: the row can miss a use
// from before it was made.
// The row also keeps each person whose credential without a list used the session, and an empty text for a credential of
// no person (used_without_list_by), since such a use sees whatever that person sees. A row that the key fill or an older
// build made keeps null, for no recorded use, until such a use.
// The row names the only person whose credentials used the session, and nobody once another person's
// credential, or one of no person, has, or where Dispatch held writes or an owner of the session
// before the row.
//
// The report of an edge listener only hides a session. It adds its projects to those that a reader of
// the transcript must see, and ends another only person. Where the session has no row, it makes one
// with its project, so that the session is hidden from the start, and marks it (placed_by_edge). A
// marked row gives nobody the transcript, a message or a person's rights. The first use by a broker's
// credential that no edge reports proves the session: it decides the row as a first use does, without
// a person if another use came before it, and takes the mark away.
//
// It answers false while a later identical use can still place the session: its project may not
// exist yet, its only project is not held until the person becomes a limited member, or nothing
// proves yet that the person is the session's only user.
//
// Every write that names a session with no row waits for that session's first use, and a process that hangs ends
// nothing itself. So Postgres ends the transaction of a use after at most 5 seconds and closes its connection, and
// ends a wait for a lock sooner, which keeps the connection. A longer limit goes to 0 first, since Postgres arms the
// limit of a running transaction anew only from 0, and a stricter one stays. A caller does no other work in a
// transaction that it passes. The first use takes its locks in statements of their own, because a statement does not see
// what committed while it waited.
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
	if err := tx.QueryRow(ctx, `select exists (select from public.agent_sessions where id = $1 and not (placed_by_edge and $2))`,
		use.Session, use.proves()).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether the session %s was used before: %w", use.Session, err)
	}
	if !known {
		locks := &pgx.Batch{}
		QueueLockWait(locks, "wait for what names the session "+use.Session, firstUseLock, SessionLockNamespace, use.Session)
		// A writer that names a session with a row holds the row, and not the first-use lock.
		QueueLockWait(locks, "wait for what names the reported session "+use.Session, sessionRowLock, use.Session)
		if err := tx.SendBatch(ctx, locks).Close(); err != nil {
			return false, err
		}
	}
	projects := use.Projects
	if projects == nil {
		projects = []string{}
	}
	var settled bool
	if err := tx.QueryRow(ctx, recordSessionUse, use.Session, use.Person, use.Project, projects, use.Broker, use.AtEdge, use.proves()).Scan(&settled); err != nil {
		return false, fmt.Errorf("record a use of the session %s: %w", use.Session, err)
	}
	return settled, nil
}

const laterUsePlaces = `c.project is not null and (c.broker or held.person = c.person
	and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null)`

const recordSessionUse = `
	with credential as (
		select nullif($2::text, '') as person, $5::boolean as broker, $4::text[] as projects, held.project as named,
			(select p.key from public.projects p where p.key = held.project) as project
		from (select case when $3::text <> '' then $3::text
			when cardinality($4::text[]) = 1 and exists (
				select from public.people member where member.email = $2::text and member.member_kind is distinct from 'full')
				then ($4::text[])[1] end as project) held
	), first_use as (
		select case when exists (select from public.agent_sessions s where s.id = $1::text and (not s.placed_by_edge or s.seen_before)) then false
			else not exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = $1::text)
				and not exists (select from public.session_owners o where o.session_id = $1::text)
				and not exists (select from public.events e where e.actor -> 'act' ->> 'session' = $1::text)
			end as is_first
	), written as (
		insert into public.agent_sessions as held (id, person, project_key, placed_by_broker, placed_by_edge, target_project_keys, used_without_list_by)
		select $1::text, case when first_use.is_first and not $6::boolean then c.person end, placed.project,
			case when placed.project is not null and not $6::boolean then c.broker end, $6::boolean,
			array(select distinct listed from unnest(c.projects) listed order by listed),
			case when cardinality(c.projects) = 0 then array[coalesce(c.person, '')] else '{}' end
		from credential c left join first_use on true
		cross join lateral (select case when $7::boolean or (first_use.is_first and (c.broker or c.person is not null)) then c.project end as project) placed
		on conflict (id) do update set
			person = case when held.placed_by_edge and $7::boolean then excluded.person when held.person = $2::text then held.person end,
			project_key = case when held.placed_by_edge and $7::boolean then excluded.project_key when held.placed_by_edge or $6::boolean then held.project_key
				else coalesce(held.project_key, (select c.project from credential c where ` + laterUsePlaces + `)) end,
			placed_by_broker = case when held.placed_by_edge and $7::boolean then excluded.placed_by_broker when held.placed_by_edge or $6::boolean then held.placed_by_broker
				else coalesce(held.placed_by_broker, (select c.broker from credential c where ` + laterUsePlaces + `)) end,
			placed_by_edge = held.placed_by_edge and not $7::boolean,
			seen_before = held.seen_before or (held.placed_by_edge and not $5::boolean and not $6::boolean),
			target_project_keys = array(select distinct listed from unnest(held.target_project_keys || $4::text[]) listed order by listed),
			used_without_list_by = case when cardinality($4::text[]) = 0
				then array(select distinct used from unnest(held.used_without_list_by || $2::text) used order by used)
				else held.used_without_list_by end
		where held.person <> $2::text
			or not held.target_project_keys @> $4::text[]
			or cardinality($4::text[]) = 0 and not coalesce(held.used_without_list_by @> array[$2::text], false)
			or held.placed_by_edge and ($7::boolean or not ($5::boolean or $6::boolean or held.seen_before))
			or not (held.placed_by_edge or $6::boolean) and held.project_key is null and exists (select from credential c where ` + laterUsePlaces + `)
		returning project_key, person, placed_by_edge
	)
	select coalesce(
		(select not s.placed_by_edge and (s.project_key is not null or (not c.broker and s.person is distinct from c.person)) from written s),
		(select not s.placed_by_edge and (s.project_key is not null or (not c.broker and s.person is distinct from c.person))
			from public.agent_sessions s where s.id = $1::text), false)
		or (c.named is null and (c.person is null or cardinality(c.projects) <> 1))
	from credential c`

const sessionEvents = `
	with named as (
		select distinct writer.session, writer.project
		from public.events e
		cross join lateral (values
			(case when e.actor ->> 'kind' = 'session' then e.actor ->> 'id' end, e.actor ->> 'project'),
			(e.actor -> 'act' ->> 'session', null)
		) writer (session, project)
		where e.ctid >= $1::tid and e.ctid < $2::tid
			and e.created_at < (select migration.applied_at from public.schema_migrations migration where migration.name like '%\_agent\_sessions.up.sql')
			and writer.session <> '' and octet_length(writer.session) <= 1024
	)`

const newSessionsOfEvents = sessionEvents + `
	select coalesce(array_agg(distinct named.session order by named.session), '{}') from named
	where not exists (select from public.agent_sessions held where held.id = named.session)`

const sessionsOfEvents = sessionEvents + `, stored as (
		select session, coalesce(array_agg(project order by project) filter (where project <> ''), '{}') as projects from named group by session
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
