package store

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

const undecidedMark = `^\*(session:.+|writer:(session|person):.+|writer:system)$`

const judgedProjectsSQL = `select project.key from public.projects project where project.visibility is distinct from 'public'
      or (select newest.state from public.project_privacy_preparations newest where newest.project_key = project.key
        order by newest.revision desc limit 1) is distinct from 'cancelled'
        and exists(select from public.project_privacy_preparations prepared where prepared.project_key = project.key)`

// SessionProjectHiddenState is the SQLSTATE of the refusal to store a message, a broadcast, a file or a going request on no
// issue and no document of a project for a session that used a project hidden from its credential. Its text names no project.
const SessionProjectHiddenState = "DS403"

var sessionUseRulesSQL = strings.NewReplacer(
	"{{mark}}", QuoteLiteral(undecidedMark),
	"{{marks}}", SessionUseViewerMarksSQL("public.dispatch_viewer_person()",
		"case when current_setting('dispatch.viewer_session_proven', true) = 'true' then public.dispatch_viewer_session() end"),
	"{{privacy}}", accessrule.PrivacyRequiredSQL,
	"{{longest}}", strconv.Itoa(MaxSessionIDBytes),
	"{{unrecorded}}", usedBeforeRecordsSQL("a"),
	"{{judged}}", judgedProjectsSQL,
	"{{viewed}}", "not ("+viewerAbsent+")",
	"{{request}}", RequestRole,
	"{{refused}}", SessionProjectHiddenState,
	"{{refusing}}", "array["+QuoteLiterals([]string{"artifact_versions", "artifacts", "broadcasts", "going_requests", "graph_nodes", "messages"})+"]",
).Replace(`create function public.session_use_undecided(target text) returns boolean
language sql immutable parallel safe
as $$ select coalesce(target ~ {{mark}}, false) $$;

create function public.session_use_unmarked(targets text[]) returns text[]
language sql immutable strict parallel safe
as $$
  select array(select held.target from unnest(targets) with ordinality held(target, place)
    where not public.session_use_undecided(held.target) order by held.place)
$$;

create function public.dispatch_viewer_marks() returns text[]
language sql stable parallel safe
as $$ select {{marks}} $$;

create function public.session_use_writer(actor jsonb) returns text
language sql immutable parallel safe
as $$
  select case
    when actor ->> 'kind' = 'session' and actor ->> 'proven' = 'true' and actor ->> 'id' <> '' then 'session:' || (actor ->> 'id')
    when actor ->> 'kind' = 'session' and actor ->> 'owner' <> '' then 'person:' || (actor ->> 'owner')
    when actor ->> 'kind' = 'user' and actor #>> '{act,session_proven}' = 'true' and actor #>> '{act,session}' <> '' then 'session:' || (actor #>> '{act,session}')
    when actor ->> 'kind' = 'user' and actor ->> 'id' <> '' then 'person:' || (actor ->> 'id')
    else 'system' end
$$;

create function public.session_use_account_projects(named_session text, out complete boolean, out projects text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  with old as materialized (
    select payload from public.session_use_broker_records where session_id = named_session and kind = 'before_records'
  ), principals as materialized (
    select distinct p.value as principal from old cross join lateral jsonb_array_elements_text(payload -> 'principals') p(value)
  )
  select exists(select from public.session_history_complete where old_projects_account_only)
    and exists(select from principals)
    and not exists(select from old where jsonb_array_length(payload -> 'principals') = 0)
    and not exists(select from principals p left join public.session_use_historical_accounts a
      on a.principal_sha256 = encode(sha256(convert_to(p.principal, 'UTF8')), 'hex') and a.principal = p.principal
      where not coalesce(a.known, false)),
    array(select project from principals p join public.session_use_historical_accounts a
      on a.principal_sha256 = encode(sha256(convert_to(p.principal, 'UTF8')), 'hex') and a.principal = p.principal
      cross join lateral unnest(a.project_keys) project where a.known
      union select project from public.agent_tokens token cross join lateral unnest(token.projects) project
        cross join public.session_history_complete history where token.created_at < history.complete_from
      order by project)
$$;
revoke all on function public.session_use_account_projects(text) from public;

create function public.session_use_own_facts(named_session text, out entered boolean, out sealed boolean,
  out projects_unknown boolean, out origin_known boolean, out closed_at timestamptz, out project_times jsonb, out used_projects text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  with held as materialized (
    select s.*, a.id is not null and {{unrecorded}} as unrecorded,
      coalesce(a.target_project_keys, '{}') || array[a.project_key] as stored_projects
    from (values (named_session)) named(id)
    left join public.session_use_sessions s on s.session_id = named.id
    left join public.agent_sessions a on a.id = named.id
  ), closure as materialized (
    select c.closed_at, c.project_keys from public.session_use_closures c
    where c.session_sha256 = encode(sha256(convert_to(named_session, 'UTF8')), 'hex')
  ), broker as materialized (
    select r.kind, r.payload -> 'projects' as projects,
      case when r.kind = 'use' and r.preissue_activation::timestamptz = (select turned_on_at from public.row_security_switch where singleton)
        and exists(select from public.session_use_broker_records a where a.use_number = r.number and a.kind = 'issued_with_yes')
        then r.ingested_at end as line
    from public.session_use_broker_records r
    where r.session_id = named_session and (r.kind in ('before_records', 'issued_without_yes')
      or r.kind = 'use' and not exists(select from public.session_use_broker_records a
        where a.use_number = r.number and a.kind = 'issued_with_coverage'))
  ), own as materialized (
    select use -> 'projects' as projects from public.session_use_own_records
    where session_id = named_session and use ->> 'kind' = 'use'
  ), history as materialized (
    select exists(select from broker where kind = 'before_records') as before_records,
      coalesce(held.historical_projects_unknown, false) or held.unrecorded
        or exists(select from broker where kind = 'before_records') as unknown
    from held
  ), accounts as materialized (
    select a.complete, a.projects from history cross join lateral public.session_use_account_projects(named_session) a
    where history.unknown
  ), uses as (
    select projects, line from broker
    union all
    select projects, null::timestamptz from own
  ), lines as (
    select named.project, uses.line, true as used from uses
      cross join lateral jsonb_array_elements_text(case when jsonb_typeof(uses.projects) = 'array' then uses.projects else '[]'::jsonb end) named(project)
    union all
    select unnest(held.historical_project_keys), null::timestamptz, true from held
    union all
    select named.project, null::timestamptz, true from held cross join lateral unnest(held.stored_projects) named(project)
      where held.unrecorded and named.project <> ''
    union all
    select unnest(accounts.projects), null::timestamptz, false from accounts
    union all
    select unnest(closure.project_keys), null::timestamptz, false from closure
  ), merged as (
    select lines.project, case when bool_or(lines.line is null) or bool_or(history.before_records) or exists(select from closure)
      then null::timestamptz else min(lines.line) end as line, bool_or(lines.used) as used
    from lines cross join history group by lines.project
  )
  select held.session_id is not null,
    coalesce(held.broker_sealed, false) or exists(select from public.session_use_state where singleton and broker_configured is false),
    exists(select from broker where kind <> 'before_records' and jsonb_typeof(projects) is distinct from 'array')
      or exists(select from own where jsonb_typeof(projects) is distinct from 'array')
      or exists(select from accounts where not complete),
    case when coalesce(held.ever_registered, false) then not held.origin_unknown
      else named_session !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        and (exists(select from broker) or exists(select from own)) end,
    (select closure.closed_at from closure),
    coalesce((select jsonb_object_agg(merged.project, merged.line) from merged), '{}'::jsonb),
    array(select merged.project from merged where merged.used)
  from held
$$;
revoke all on function public.session_use_own_facts(text) from public;

create function public.session_use_facts(named_session text, out entered boolean, out sealed boolean,
  out projects_unknown boolean, out origin_known boolean, out closed_at timestamptz, out project_times jsonb, out counted_times jsonb,
  out used_projects text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  reached text[] := array[named_session];
  found_now text[] := reached;
  circular text[];
  whole boolean;
begin
  loop
    found_now := array(select distinct source.session from public.session_use_sessions held
      cross join lateral unnest(held.source_sessions) source(session)
      where held.session_id = any(found_now) and source.session <> all(reached));
    exit when cardinality(found_now) = 0;
    reached := reached || found_now;
  end loop;
  circular := reached;
  loop
    found_now := array(select node.session from unnest(circular) node(session)
      where not exists(select from public.session_use_sessions held cross join lateral unnest(held.source_sessions) source(session)
        where held.session_id = node.session and source.session = any(circular)));
    exit when cardinality(found_now) = 0;
    circular := array(select node.session from unnest(circular) node(session) where node.session <> all(found_now));
  end loop;
  whole := cardinality(circular) = 0;
  with facts as materialized (
    select own.* from unnest(reached) node(session) cross join lateral public.session_use_own_facts(node.session) own
  ), origins as materialized (
    select whole and bool_and(facts.origin_known) as known from facts
  ), lines as (
    select line.key as project, case when bool_or(line.value = 'null'::jsonb) then null::timestamptz
      else min((line.value #>> '{}')::timestamptz) end as line
    from facts cross join lateral jsonb_each(facts.project_times) line group by line.key
  )
  select bool_and(facts.entered), bool_and(facts.sealed), bool_or(facts.projects_unknown), (select origins.known from origins),
    max(facts.closed_at), coalesce((select jsonb_object_agg(lines.project, case when origins.known then lines.line end) from lines cross join origins), '{}'::jsonb),
    coalesce((select jsonb_object_agg(lines.project, lines.line) from lines), '{}'::jsonb), array(select distinct unnest(facts.used_projects) from facts)
    into entered, sealed, projects_unknown, origin_known, closed_at, project_times, counted_times, used_projects from facts;
end
$$;
revoke all on function public.session_use_facts(text) from public;

create function public.session_use_judging() returns boolean
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select exists(select from public.row_security_switch where singleton and turned_on_at is not null) and ({{privacy}})
$$;
revoke all on function public.session_use_judging() from public;

create function public.session_use_complete() returns boolean
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select not exists(select from public.session_use_floor_losses where resolution is null)
    and coalesce((select state.broker_configured is false or state.broker >= state.observed_broker and state.takeover_end is not null
        and state.takeover_activation::timestamptz = switch.turned_on_at
        and census.completed_at is not null and census.completed_activation::timestamptz = switch.turned_on_at
      from public.session_use_state state cross join public.row_security_switch switch cross join public.session_use_census census
      where state.singleton and switch.singleton and census.singleton), false)
$$;
revoke all on function public.session_use_complete() from public;

create function public.session_use_waits(named_session text, cause text, since timestamptz) returns text
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select case
    when since <= facts.closed_at or not facts.entered or not facts.sealed then cause
    when cause = 'old' then null
    when facts.projects_unknown or not (select public.session_use_complete()) then cause
    when not facts.origin_known then 'origin' end
  from public.session_use_facts(named_session) facts
$$;
revoke all on function public.session_use_waits(text, text, timestamptz) from public;

create function public.session_use_judged(source text, identity jsonb, held text[], origins jsonb, written boolean, rewritten boolean,
    inserted boolean)
returns text[]
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  walked text := nullif(current_setting('dispatch.session_use_project', true), '');
  repairing boolean := coalesce(current_setting('dispatch.session_use_repair', true) = 'on', false);
  entry_name text := source || ':' || identity::text;
  held_marks text[] := array(select mark from unnest(held) mark where public.session_use_undecided(mark));
  waiting jsonb := coalesce((select jsonb_object_agg(line.session_id, jsonb_build_object('waits', line.waits, 'since', line.since))
    from public.session_use_waiting line where line.source_table = source and line.row_key = identity), '{}'::jsonb);
  undecided jsonb := '[]'::jsonb;
  wanted jsonb;
  marks text[] := '{}';
  added text[] := '{}';
  own text[] := '{}';
  known text[] := '{}';
  taken text[];
  used text[];
  seen text[] := case when {{viewed}} then coalesce(public.dispatch_viewer_projects(), '{}') end;
  hidden text[] := '{}';
  candidates text[];
  origin record;
  waited text;
  cause text;
  by_viewer boolean;
begin
  if walked is null and not repairing and not public.session_use_judging() then
    return coalesce(public.session_use_unmarked(held), '{}');
  end if;
  if not written and walked is null and cardinality(held_marks) = 0 then
    if repairing then
      delete from public.session_use_waiting line where line.source_table = source and line.row_key = identity;
    end if;
    return held;
  end if;
  if walked is null then
    candidates := array({{judged}});
  else
    candidates := array[walked];
  end if;
  if inserted and source in ('messages', 'definitions') then
    hidden := array(select key from unnest(candidates) key where key <> all(seen) order by key);
    if cardinality(hidden) <> 0 then
      insert into public.session_use_unseen (message_id, definition_id, session_id, project_keys)
        select case when source = 'messages' then (identity ->> 'id')::uuid end, case when source = 'definitions' then (identity ->> 'id')::uuid end,
          given.session, hidden
        from jsonb_to_recordset(origins) given(entry text, session text, kind text) where given.entry = entry_name and given.kind = 'recipient';
    end if;
  end if;

  for origin in
    select given.entry, given.session, given.kind, given.writer,
      case when given.kind <> 'recipient' then '{}'::text[]
        when inserted and given.entry = entry_name then hidden else coalesce(given.unseen, '{}'::text[]) end as unseen,
      case when rewritten and given.entry = entry_name then null::timestamptz else given.written_at end as written_at, false as lost
    from jsonb_to_recordset(origins) given(entry text, session text, written_at timestamptz, kind text, writer text, unseen text[])
    union all
    select entry_name, line.key, 'lost', null, '{}'::text[], null::timestamptz, true from jsonb_each(waiting) line
    where not rewritten and not exists(select from jsonb_array_elements(origins) given where given ->> 'session' = line.key)
  loop
    if origin.session is null or origin.session = '' or octet_length(origin.session) > {{longest}} then
      added := added || candidates;
      continue;
    end if;
    waited := waiting -> origin.session ->> 'waits';
    if not written and walked is null and waited is null and waiting <> '{}'::jsonb then
      continue;
    end if;
    if waited is not null and not written and walked is not null
      or waited = 'uses' and written and not rewritten and not repairing then
      cause := waited;
    else
      cause := public.session_use_waits(origin.session,
        case when not written and waited is not null then waited
          when not written and walked is not null then 'old'
          when origin.kind = 'recipient' then 'origin' else 'uses' end,
        coalesce((waiting -> origin.session ->> 'since')::timestamptz, clock_timestamp()));
    end if;
    by_viewer := written and seen is not null and origin.kind = 'writer' and origin.entry = entry_name
      and origin.session = public.dispatch_viewer_session();
    if cause is null or by_viewer then
      select coalesce(array_agg(line.key), '{}'), coalesce(array_agg(line.key) filter (where line.key = any(facts.used_projects) and line.key <> all(seen)), '{}')
        into taken, used from public.session_use_facts(origin.session) facts cross join lateral jsonb_each(facts.project_times) line
        where line.key = any(candidates) and line.key <> all(origin.unseen) and (line.value = 'null'::jsonb or origin.written_at is null
          or origin.written_at >= (line.value #>> '{}')::timestamptz);
    end if;
    if by_viewer then
      known := known || used;
    end if;
    if cause is null and by_viewer then
      own := own || taken;
    elsif cause is null then
      added := added || taken;
    elsif origin.lost then
      marks := marks || held_marks;
      undecided := undecided || jsonb_build_object('session', origin.session, 'waits', cause);
    else
      undecided := undecided || jsonb_build_object('session', origin.session, 'waits', cause, 'entry', origin.entry,
        'kind', origin.kind, 'writer', coalesce(origin.writer, 'system'));
    end if;
  end loop;

  if cardinality(known) <> 0 and (current_setting('role', true) = '{{request}}' or source in ('artifact_versions', 'artifacts')) then
    if source = any({{refusing}}) and current_setting('dispatch.viewer_session_proven', true) = 'true'
      and (coalesce(public.session_use_unmarked(held), '{}') || added) <@ (seen || own || known) then
      raise exception 'the writing session used a project that its credential does not reach' using errcode = '{{refused}}';
    end if;
    added := added || known;
  end if;
  added := added || own;

  marks := marks || array(
    select case
      when entries.writes or entries.files is null then
        case when entries.words_wait then '*' else '*writer:' end || entries.writer
      else entries.files end
    from (
      select bool_or(line.kind = 'writer') as writes,
        bool_or(line.kind = 'writer' and line.waits <> 'origin' and line.writer = 'session:' || line.session) as words_wait,
        coalesce(max(line.writer) filter (where line.kind = 'writer'), max(line.writer)) as writer,
        max(case when line.waits = 'origin' then '*writer:session:' else '*session:' end || line.session)
          filter (where line.kind = 'conversation') as files
      from jsonb_to_recordset(undecided) line(entry text, session text, waits text, kind text, writer text)
      where line.entry is not null group by line.entry
    ) entries);

  wanted := coalesce((select jsonb_object_agg(strongest.session, strongest.waits) from (
    select distinct on (line.session) line.session, line.waits
    from jsonb_to_recordset(undecided) line(session text, waits text)
    order by line.session, array_position(array['uses', 'old', 'origin'], line.waits)) strongest), '{}'::jsonb);
  if waiting <> '{}'::jsonb and (repairing or written) then
    delete from public.session_use_waiting line where line.source_table = source and line.row_key = identity
      and not wanted ? line.session_id;
    update public.session_use_waiting line set waits = wanted ->> line.session_id
      where line.source_table = source and line.row_key = identity and wanted ? line.session_id
        and line.waits <> wanted ->> line.session_id;
  end if;
  insert into public.session_use_waiting (session_id, source_table, row_key, waits)
    select line.key, source, identity, line.value #>> '{}' from jsonb_each(wanted) line
    where not waiting ? line.key on conflict do nothing;
  return array(select distinct key from unnest(coalesce(public.session_use_unmarked(held), '{}') || added || marks) key order by key);
end
$$;
revoke all on function public.session_use_judged(text, jsonb, text[], jsonb, boolean, boolean, boolean) from public;
`)

const sessionUseRulesDownSQL = `drop function public.session_use_judged(text, jsonb, text[], jsonb, boolean, boolean, boolean);
drop function public.session_use_waits(text, text, timestamptz);
drop function public.session_use_complete();
drop function public.session_use_judging();
drop function public.session_use_facts(text);
drop function public.session_use_own_facts(text);
drop function public.session_use_account_projects(text);
drop function public.session_use_writer(jsonb);
drop function public.dispatch_viewer_marks();
drop function public.session_use_unmarked(text[]);
drop function public.session_use_undecided(text);
` + countReferencesAgainSQL
