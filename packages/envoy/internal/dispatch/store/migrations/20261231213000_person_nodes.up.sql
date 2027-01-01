-- 20261231213000_person_nodes.up.sql: one narrow row for each node that a person wrote or received,
-- with the comments of each hour counted, so that GET /api/v1/people/{login}/nodes and
-- GET /api/v2/nodes?person= read a page of the person's list and its total without reading the whole
-- list. They read these rows for a reader from whom nothing is hidden alone (access.SeesEveryRow): a
-- row says that the person received a node and not through which session, and any other reader is
-- shown a delivery only where they see that session.
--
-- person_nodes holds a row for each person and node that a standing tie of graph_tuples joins: the
-- person wrote it (authored_by), or it reached a session whose newest tie to the person stands
-- (delivered_to, alias_of), or both. listed says whether the list shows a node of the row's kind, by
-- person_nodes_lists. A row that it does not show is there for the reader who may see none of the
-- others: whether that reader gets an empty page or a 404 rests on it.
-- project_key and at are set for a comment of an issue or of a project's document alone, and
-- person_node_hours counts those rows by their UTC hour. Every other row leaves both null and is
-- counted nowhere: whether the list shows a lens, a risk, a constraint, a finding or an interaction
-- can change with no write of a tie, so the read judges each of them, and the list leaves out a
-- comment that no row of comments holds. A row holds no text.
--
-- The rows and the counts are no source of anything: each value is computed from graph_tuples,
-- comments, issues and artifacts, and the release pass person-nodes-fill can make it again. The
-- nearest table, person_answers, is a kept list of one person too, and each of its rows needs a
-- question, where most comments of this list stand on none. graph_tuples cannot page the list,
-- because the time and the project of an entry stand in other tables. The hours have a table of
-- their own, because counting the rows themselves for each page would read the whole list again.
--
-- The counts and the rows are written by person_nodes_bring and person_nodes_recount alone. Each
-- takes the person's lock first and then reads the graph again, so whatever order the writes of one
-- person commit in, the last to commit leaves what the graph says. A node can have reached a hundred
-- sessions, so the caller names the session that brought it to the person, where one did: that
-- session is asked first, and the others only where it does not stand.
--
-- A write notes what it changed in person_node_notes, and person_nodes_settle works the notes off
-- at the commit. The triggers that write a note (20261231213001 to 20261231213003) are themselves
-- deferred, so PostgreSQL runs person_nodes_settle after every trigger that waited when the commit
-- began, and the locks it takes are the last of the transaction: nothing the save already holds is
-- waited for by a transaction that holds one of them. A trigger here that ran sooner could wait for
-- a person while it holds a lock, such as priority_members_lock's, that the person's holder needs.
-- No commit keeps a note, so the table is unlogged, and no queue of owed work can take its place:
-- those are worked off after the commit.
--
-- person_nodes_lock takes the locks of a list of values in the order of their slots, 256 of each
-- name, so that a write of many sessions cannot fill the server's lock table.
create function public.person_nodes_lists(p_kind text, p_id text) returns boolean
  language sql immutable parallel safe as $$
  select p_kind in ('comment', 'interaction', 'lens', 'risk', 'constraint') or (p_kind = 'block' and p_id like 'lens/%')
$$;

create table public.person_nodes (
  kind text not null,
  id text not null,
  login text not null,
  wrote boolean not null,
  received boolean not null,
  project_key text,
  at timestamptz,
  listed boolean not null generated always as (public.person_nodes_lists(kind, id)) stored,
  primary key (kind, id, login),
  constraint person_nodes_counted check ((project_key is null) = (at is null)),
  constraint person_nodes_tied check (wrote or received)
) with (autovacuum_vacuum_insert_scale_factor = 0, autovacuum_vacuum_insert_threshold = 1000);

create index person_nodes_page on public.person_nodes (login, project_key, at desc, id desc)
  include (wrote, received) where project_key is not null;

create index person_nodes_uncounted on public.person_nodes (login, listed) where project_key is null;

create table public.person_node_hours (
  login text not null,
  project_key text not null,
  hour timestamptz not null,
  entries bigint not null,
  primary key (login, project_key, hour)
);

create unlogged table public.person_node_notes (
  seq bigint generated always as identity primary key,
  login text,
  session_id text,
  kind text,
  id text,
  tie bigint,
  asserted boolean
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000);

create function public.person_nodes_lock(p_name text, p_values text[]) returns void
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform pg_advisory_xact_lock(hashtext(p_name), slots.slot)
  from (select distinct hashtext(value) & 255 as slot from unnest(p_values) value where value is not null order by 1) slots;
end;
$$;

create function public.person_nodes_bring(p_logins text[], p_kinds text[], p_ids text[], p_sessions text[]) returns bigint
  language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  changed bigint;
begin
  perform public.person_nodes_lock('person-nodes-person', p_logins);
  with asked as materialized (
    select pair.login, pair.kind, pair.id, max(pair.session_id) as session_id
    from unnest(p_logins, p_kinds, p_ids, p_sessions) pair(login, kind, id, session_id)
    group by 1, 2, 3
  ), stands as materialized (
    select asked.login, asked.kind, asked.id, tied.wrote, tied.received, place.project_key, place.at
    from asked
    cross join lateral (
      select coalesce((select t.asserted from public.graph_tuples t
               where t.from_kind = asked.kind and t.from_id = asked.id and t.kind = 'authored_by'
                 and t.to_kind = 'person' and t.to_id = asked.login
               order by t.seq desc limit 1), false) as wrote,
             exists (select from (
               select asked.session_id as to_id
               union all
               select distinct t.to_id from public.graph_tuples t
               where t.from_kind = asked.kind and t.from_id = asked.id and t.kind = 'delivered_to' and t.to_kind = 'session'
             ) reached
             where case when (
               select t.asserted from public.graph_tuples t
               where t.from_kind = 'session' and t.from_id = reached.to_id and t.kind = 'alias_of'
                 and t.to_kind = 'person' and t.to_id = asked.login
               order by t.seq desc limit 1
             ) then (
               select t.asserted from public.graph_tuples t
               where t.from_kind = asked.kind and t.from_id = asked.id and t.kind = 'delivered_to'
                 and t.to_kind = 'session' and t.to_id = reached.to_id
               order by t.seq desc limit 1
             ) end) as received
      offset 0
    ) tied
    left join lateral (
      select coalesce(i.project_key, a.project_key) as project_key, c.created_at as at
      from public.comments c
      left join public.issues i on i.key = c.issue_key
      left join public.artifacts a on a.id = c.artifact_id
      where asked.kind = 'comment' and c.id = case when pg_input_is_valid(asked.id, 'uuid') then asked.id::uuid end
        and c.id::text = asked.id and coalesce(i.project_key, a.project_key) is not null
    ) place on true
    where tied.wrote or tied.received
  ), was as materialized (
    select kept.* from asked join public.person_nodes kept on kept.kind = asked.kind and kept.id = asked.id and kept.login = asked.login
  ), gone as (
    delete from public.person_nodes kept using was
    where kept.kind = was.kind and kept.id = was.id and kept.login = was.login
      and not exists (select from stands where stands.kind = was.kind and stands.id = was.id and stands.login = was.login)
    returning 1
  ), put as (
    insert into public.person_nodes as kept (kind, id, login, wrote, received, project_key, at)
    select kind, id, login, wrote, received, project_key, at from stands order by kind, id, login
    on conflict (kind, id, login) do update
      set wrote = excluded.wrote, received = excluded.received, project_key = excluded.project_key, at = excluded.at
      where (kept.wrote, kept.received, kept.project_key, kept.at)
        is distinct from (excluded.wrote, excluded.received, excluded.project_key, excluded.at)
    returning 1
  ), moved as materialized (
    select login, project_key, date_bin('1 hour', at, timestamptz '2000-01-01 00:00:00+00') as hour, sum(entries) as entries
    from (
      select login, project_key, at, 1 as entries from stands
      union all
      select login, project_key, at, -1 from was
    ) changes
    where project_key is not null
    group by 1, 2, 3
    having sum(entries) <> 0
  ), hours as (
    insert into public.person_node_hours as kept (login, project_key, hour, entries)
    select login, project_key, hour, entries from moved
    on conflict (login, project_key, hour) do update set entries = kept.entries + excluded.entries
  )
  select (select count(*) from gone) + (select count(*) from put) into changed;
  return changed;
end;
$$;

create function public.person_nodes_recount(p_login text) returns bigint
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed bigint;
begin
  perform public.person_nodes_lock('person-nodes-person', array[p_login]);
  with counted as materialized (
    select project_key, date_bin('1 hour', at, timestamptz '2000-01-01 00:00:00+00') as hour, count(*) as entries
    from public.person_nodes where login = p_login and project_key is not null
    group by 1, 2
  ), hours_gone as (
    delete from public.person_node_hours kept
    where kept.login = p_login
      and not exists (select from counted where counted.project_key = kept.project_key and counted.hour = kept.hour)
    returning 1
  ), hours_put as (
    insert into public.person_node_hours as kept (login, project_key, hour, entries)
    select p_login, project_key, hour, entries from counted
    on conflict (login, project_key, hour) do update set entries = excluded.entries where kept.entries <> excluded.entries
    returning 1
  )
  select (select count(*) from hours_gone) + (select count(*) from hours_put) into changed;
  return changed;
end;
$$;

create function public.person_nodes_settle() returns trigger
  language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  notes public.person_node_notes[];
  logins text[];
  kinds text[];
  ids text[];
  sessions text[];
begin
  with taken as (
    delete from public.person_node_notes where seq >= new.seq returning person_node_notes
  )
  select array_agg(taken.person_node_notes) into notes from taken;
  if notes is null then
    return null;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception
      'person_nodes_settle requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss what another writer of person_nodes committed while it waited for the person''s lock',
      current_setting('transaction_isolation')
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  perform public.person_nodes_lock('person-nodes-session', array(select note.session_id from unnest(notes) note));
  select array_agg(pair.login), array_agg(pair.kind), array_agg(pair.id), array_agg(pair.session_id) into logins, kinds, ids, sessions
  from (
    select note.login, note.kind, note.id, null as session_id from unnest(notes) note
    where note.login is not null and note.kind is not null
    union
    select owner.login, note.kind, note.id, note.session_id
    from unnest(notes) note
    cross join lateral (
      with recursive owners(login) as (
        (select t.to_id from public.graph_tuples t
         where t.from_kind = 'session' and t.from_id = note.session_id and t.kind = 'alias_of' and t.to_kind = 'person'
         order by t.to_id limit 1)
        union all
        select later.to_id from owners cross join lateral (
          select t.to_id from public.graph_tuples t
          where t.from_kind = 'session' and t.from_id = note.session_id and t.kind = 'alias_of' and t.to_kind = 'person'
            and t.to_id > owners.login
          order by t.to_id limit 1
        ) later
      )
      select owners.login from owners
    ) owner
    where note.session_id is not null and note.kind is not null
    union
    select note.login, delivered.from_kind, delivered.from_id, note.session_id
    from unnest(notes) note
    join public.graph_tuples delivered
      on delivered.to_kind = 'session' and delivered.to_id = note.session_id and delivered.kind = 'delivered_to'
    where note.kind is null
      and note.asserted is distinct from (
        select t.asserted from public.graph_tuples t
        where t.from_kind = 'session' and t.from_id = note.session_id and t.kind = 'alias_of'
          and t.to_kind = 'person' and t.to_id = note.login and t.seq < note.tie
        order by t.seq desc limit 1)
    union
    select kept.login, kept.kind, kept.id, null
    from unnest(notes) note
    join public.person_nodes kept on kept.kind = note.kind and kept.id = note.id
    where note.login is null and note.session_id is null
  ) pair;
  if logins is not null then
    perform public.person_nodes_bring(logins, kinds, ids, sessions);
  end if;
  return null;
end;
$$;

revoke execute on function public.person_nodes_lock(text, text[]) from public;
revoke execute on function public.person_nodes_bring(text[], text[], text[], text[]) from public;
revoke execute on function public.person_nodes_recount(text) from public;
revoke execute on function public.person_nodes_settle() from public;

create constraint trigger person_nodes_settle
  after insert on public.person_node_notes
  deferrable initially deferred
  for each row
  execute function public.person_nodes_settle();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, id, login, wrote, received, project_key, at, listed) on public.person_nodes to dispatch_reader;
    grant select (login, project_key, hour, entries) on public.person_node_hours to dispatch_reader;
    grant select (seq, login, session_id, kind, id, tie, asserted) on public.person_node_notes to dispatch_reader;
  end if;
end
$$;
