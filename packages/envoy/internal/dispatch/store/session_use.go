package store

import (
	"context"
	"fmt"
)

// MaxSessionIDBytes is the longest session id that agent_sessions records, the longest address of a
// graph node. A longer one has no row, so it belongs to no project and no person is its only user.
const MaxSessionIDBytes = 1024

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
func RecordSessionUse(ctx context.Context, q Queryer, use SessionUse) (bool, error) {
	if len(use.Session) > MaxSessionIDBytes {
		return true, nil
	}
	projects := use.Projects
	if projects == nil {
		projects = []string{}
	}
	var settled bool
	if err := q.QueryRow(ctx, recordSessionUse, use.Session, use.Person, use.Project, projects, use.Broker).Scan(&settled); err != nil {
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

const sessionsOfEvents = `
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
	), stored as (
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
