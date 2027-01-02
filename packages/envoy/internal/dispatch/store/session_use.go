package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// MaxSessionIDBytes is the longest session id that agent_sessions records, the longest address of a
// graph node. A longer one has no row, so it belongs to no project and no person is its only user.
const MaxSessionIDBytes = 1024

// SessionLockNamespace is the class of a session's first-use lock, apart from OwnerLockNamespace, so that no session
// shares a lock with a room.
const SessionLockNamespace = advisorystore.SessionFirstUseNamespace

// ErrSessionClosed refuses a use of a session that its credential only names (dispatch_session_closed_to): the session's newest
// sign-in is another person's, or somebody else has used the session and one of the two is a limited member.
var ErrSessionClosed = errors.New("somebody else has used the session")

const LimitLockWaitSQL = `select set_config('lock_timeout', ceil(extract(epoch from current_setting('transaction_timeout')::interval) * 800)::text, true)
	where current_setting('lock_timeout')::interval not between interval '1 ms' and current_setting('transaction_timeout')::interval * 0.8`

const limitSessionUse = `
	select set_config('transaction_timeout', '0', true) where current_setting('transaction_timeout')::interval > interval '5 s';
	select set_config('transaction_timeout', '5s', true) where current_setting('transaction_timeout') = '0';
	` + LimitLockWaitSQL

func lockFirstUse(ctx context.Context, tx pgx.Tx, session string) error {
	_, err := advisorystore.LockSessionFirstUse(session).Exec(ctx, tx)
	return err
}

func tryLockFirstUses(ctx context.Context, tx pgx.Tx, sessions []string) (bool, error) {
	lock := advisorystore.TrySessionFirstUses()
	try, _ := lock.Fragment()
	rows, err := lock.Embed(`select named.session from (select distinct unnest($1::text[]) as session offset 0) named where `+try, sessions).Query(ctx, tx)
	var granted []string
	if err == nil {
		granted, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return false, fmt.Errorf("try the first-use locks of %d sessions: %w", len(sessions), err)
	}
	return len(granted) == len(slices.Compact(slices.Sorted(slices.Values(sessions)))), nil
}

// SessionUse is one use of an agent session: a credential proved the session, or named it as the writer of a request.
// Person is the canonical login of the person whom the credential acts for, and empty for a credential of no person.
// Project is the one project that the credential itself is held to, whoever it acts for. Projects are the projects that
// its list names and it still reaches, and Lost those that its list names and it may not reach any more. It has no list
// where both are empty. Broker says that the secrets broker issued it, and not Dispatch.
type SessionUse struct {
	Session  string
	Person   string
	Project  string
	Projects []string
	Lost     []string
	Broker   bool
}

// RecordSessionUse records use in the session's row of agent_sessions, and makes the row at the
// session's first use. The first credential that is held to one project gives the session that
// project for good: a broker token of one project, or a token of a limited member whose list names
// one. A limited member's personal token gives it only while that member is the session's only user,
// and after the first use only where dispatch_session_reader_person says so: a session that was used
// before its row was made can have had another one.
// The row lists each project that a credential's list named (target_project_keys), a lost one too: whoever may not see
// one of them does not find the agent. A lost project never becomes the session's own: of a limited member's list, only
// the projects that it still reaches count.
// The row also keeps each person whose credential without a list used the session, and an empty text for a credential of
// no person (used_without_list_by). Such a use sees the public projects, and a limited member's only those that the member
// sees. A row that the key fill or an older build made keeps null, for no recorded use, until such a use. A credential
// that lost its whole list is a use by its person and never one without a list.
// Each use leaves a person, a project or a list in the row. That is how dispatch_session_recorded tells it from the row that
// a migration made for a session of the listener's list. Such a row takes the person of the first use after it, as a row that the use makes does.
// The row names the only person whose credentials used the session, and nobody once another person's
// credential, or one of no person, has, or where Dispatch held writes or an owner of the session
// before the row.
//
// It answers false while a later identical use can still place the session: its project may not
// exist yet, its only project is not held until the person becomes a limited member. So does a
// limited member's personal token that cannot place a session from before its row.
//
// A credential that Dispatch issued only names the session. Where another person's sign-in or use closes the session to its
// person (dispatch_session_closed_to), the use is refused with ErrSessionClosed, and the caller rolls back what the
// transaction holds of it. That is asked after the session's row or its first-use lock is held, so of two uses at one time
// the second one sees the first.
//
// Every write that names a session with no row waits for that session's first use, and a process that hangs ends
// nothing itself. So Postgres ends the transaction of a use after at most 5 seconds and closes its connection, and
// ends a wait for a lock sooner, which keeps the connection. A longer limit goes to 0 first, since Postgres arms the
// limit of a running transaction anew only from 0, and a stricter one stays. A caller does no other work in a
// transaction that it passes. The first use takes its lock in a statement of its own, because a statement does not see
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

// RecordSoleUse records use as RecordSessionUse does, and gives ErrSessionClosed where the session then isn't known as the
// person's alone: a sign-in that proved it last was somebody else's, or nobody proved it and somebody else has used it, a full
// member too. The caller rolls back then, so a refused use leaves nothing. The session's row or its first-use lock is held by
// that time, so of two uses at one time the second one sees the first.
func RecordSoleUse(ctx context.Context, tx pgx.Tx, use SessionUse) error {
	if _, err := RecordSessionUse(ctx, tx, use); err != nil {
		return err
	}
	var sole bool
	if err := tx.QueryRow(ctx, soleUse, use.Session, use.Person).Scan(&sole); err != nil {
		return fmt.Errorf("read whether the session %s is one person's alone: %w", use.Session, err)
	}
	if !sole {
		return fmt.Errorf("record a sole use of the session %s: %w", use.Session, ErrSessionClosed)
	}
	return nil
}

const soleUse = `
	select case when exists (select from public.session_owners tied where tied.session_id = $1::text)
		then not public.dispatch_session_of_another($1::text, $2::text)
		else exists (select from public.agent_sessions held where held.id = $1::text and held.person = $2::text) end`

func recordSessionUseIn(ctx context.Context, tx pgx.Tx, use SessionUse) (bool, error) {
	if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
		return false, fmt.Errorf("limit the transaction that records a use of the session %s: %w", use.Session, err)
	}
	var known bool
	if err := tx.QueryRow(ctx, sessionKnown, use.Session).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether the session %s was used before: %w", use.Session, err)
	}
	if !known {
		if err := lockFirstUse(ctx, tx, use.Session); err != nil {
			return false, fmt.Errorf("wait for what names the session %s: %w", use.Session, err)
		}
	}
	projects, lost := append([]string{}, use.Projects...), append([]string{}, use.Lost...)
	var settled, closed bool
	if err := tx.QueryRow(ctx, recordSessionUse, use.Session, use.Person, use.Project, projects, use.Broker, lost).Scan(&settled, &closed); err != nil {
		return false, fmt.Errorf("record a use of the session %s: %w", use.Session, err)
	}
	if closed {
		return false, fmt.Errorf("record a use of the session %s: %w", use.Session, ErrSessionClosed)
	}
	return settled, nil
}

const sessionKnown = `select exists (select from public.agent_sessions where id = $1 for no key update)`

const laterUsePlaces = `c.project is not null and (c.broker or held.person = c.person
	and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null)`

const listedAlone = `held.person is null and held.project_key is null and held.target_project_keys = '{}' and held.used_without_list_by is null
				and not public.dispatch_session_recorded(held.id)`

const recordSessionUse = `
	with credential as (
		select nullif($2::text, '') as person, $5::boolean as broker, $4::text[] as projects, $4::text[] || $6::text[] as listing,
			cardinality($4::text[] || $6::text[]) = 0 as without_list, held.project as named,
			(select p.key from public.projects p where p.key = held.project) as project
		from (select case when $3::text <> '' then $3::text
			when cardinality($4::text[]) = 1 and exists (
				select from public.people member where member.email = $2::text and member.member_kind is distinct from 'full')
				then ($4::text[])[1] end as project) held
	), first_use as (
		select case when exists (select from public.agent_sessions s where s.id = $1::text) then false
			else not exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = $1::text)
				and not exists (select from public.session_owners o where o.session_id = $1::text)
				and not exists (select from public.events e where e.actor -> 'act' ->> 'session' = $1::text)
			end as is_first
	), written as (
		insert into public.agent_sessions as held (id, person, project_key, placed_by_broker, target_project_keys, used_without_list_by)
		select $1::text, case when first_use.is_first then c.person end, placed.project, case when placed.project is not null then c.broker end,
			array(select distinct listed from unnest(c.listing) listed order by listed),
			case when c.without_list then array[coalesce(c.person, '')] else '{}' end
		from credential c left join first_use on true
		cross join lateral (select case when c.broker or (first_use.is_first and c.person is not null) then c.project end as project) placed
		on conflict (id) do update set
			person = case when held.person = $2::text then held.person
				when ` + listedAlone + ` then nullif($2::text, '') end,
			project_key = coalesce(held.project_key, (select c.project from credential c where ` + laterUsePlaces + `)),
			placed_by_broker = coalesce(held.placed_by_broker, (select c.broker from credential c where ` + laterUsePlaces + `)),
			target_project_keys = array(select distinct listed from unnest(held.target_project_keys || excluded.target_project_keys) listed order by listed),
			used_without_list_by = case when excluded.used_without_list_by <> '{}'
				then array(select distinct used from unnest(held.used_without_list_by || excluded.used_without_list_by) used order by used)
				else held.used_without_list_by end
		where held.person <> $2::text
			or $2::text <> '' and ` + listedAlone + `
			or not held.target_project_keys @> excluded.target_project_keys
			or excluded.used_without_list_by <> '{}' and not coalesce(held.used_without_list_by @> excluded.used_without_list_by, false)
			or held.project_key is null and exists (select from credential c where ` + laterUsePlaces + `)
		returning project_key, person
	)
	select coalesce(
		(select s.project_key is not null or (not c.broker and s.person is distinct from c.person) from written s),
		(select s.project_key is not null or (not c.broker and s.person is distinct from c.person)
			from public.agent_sessions s where s.id = $1::text), false)
		or (c.named is null and (c.person is null or cardinality(c.projects) <> 1)),
		not c.broker and public.dispatch_session_closed_to($1::text, $2::text)
	from credential c`

// sessionEvents reads who wrote the entries of a block. An entry that is not older than its session's row counts only for
// a project that the row lacks: a migration can name a session before a server that records no use stores its first entry.
const sessionEvents = `
	with named as (
		select distinct writer.session, writer.project, (known.first_at <= e.created_at) is not true as earlier
		from public.events e
		cross join lateral (values
			(case when e.actor ->> 'kind' = 'session' then e.actor ->> 'id' end, e.actor ->> 'project'),
			(e.actor -> 'act' ->> 'session', null)
		) writer (session, project)
		left join public.agent_sessions known on known.id = writer.session
		where e.ctid >= $1::tid and e.ctid < $2::tid
			and writer.session <> '' and octet_length(writer.session) <= 1024
			and ((known.first_at <= e.created_at) is not true or writer.project <> '' and not known.target_project_keys @> array[writer.project])
	)`

const newSessionsOfEvents = sessionEvents + `
	select coalesce(array_agg(distinct named.session order by named.session), '{}') from named
	where not exists (select from public.agent_sessions held where held.id = named.session)`

const sessionsOfEvents = sessionEvents + `, stored as (
		select session, coalesce(array_agg(distinct project order by project) filter (where project <> ''), '{}') as projects, bool_or(earlier) as earlier
		from named group by session
	), stale as materialized (
		select stored.* from stored left join public.agent_sessions held on held.id = stored.session
		where held.id is null or stored.earlier and held.person is not null or not held.target_project_keys @> stored.projects
	), written as (
		insert into public.agent_sessions as held (id, target_project_keys)
		select session, projects from stale
		on conflict (id) do update set
			person = case when not exists (select from stale where stale.session = held.id and stale.earlier) then held.person end,
			target_project_keys = array(select distinct listed from unnest(held.target_project_keys || excluded.target_project_keys) listed order by listed)
		returning 1
	)
	select (select count(*) from stale), (select count(*) from written), 0`
