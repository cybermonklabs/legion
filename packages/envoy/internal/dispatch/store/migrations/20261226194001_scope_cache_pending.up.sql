-- 20261226194001_scope_cache_pending.up.sql: the dependency projection that lets a kept comment
-- list, an event feed and a source question map reuse scope that depends on session access
-- (refs' scope cache), and the functions its triggers (20261226194002 to 20261226194015, one
-- migration per relation) and its worker (refs.ScopeCache) run.
--
-- A writer's ALWAYS row trigger appends transaction-owned facts to scope_cache_pending: the
-- changed source, issue-spec, session, person, group or project-mode identity, before and after
-- a move, with the comment-list owner it names. It reads no other row, enumerates no dependent
-- and updates no shared row, so writers of one issue never wait on each other, and a writer that
-- inherits session_replication_role = replica needs no setting it may not change.
--
-- Only the worker turns facts into projection. It keeps one active fact across bounded
-- transactions under its advisory lock. A source's closure is staged under that fact's ID;
-- publication switches its pointer together with marks/revisions. Reverse expansion keeps
-- the root pending until every indexed keyset page has durable dependent facts.
--
-- A read trusts kept scope only where its own snapshot holds a complete fill under the current
-- storage identity and no fact that names the source, its list or any node of its published
-- closure; otherwise it answers what the database holds and keeps nothing (the precedent is
-- 20261221015400_backlink_counts). A write that changes which nodes a source reaches is a write
-- of the source or of a node its published closure already names, so its fact reaches the
-- source through that closure however stale the rest of it is.
--
-- The projection changes only through the worker (the guards below). A projection whose
-- triggers, functions, tables or indexes differ from the ones a fill completed under has another
-- storage identity, and a TRUNCATE of a followed relation leaves an 'everything' fact; for either
-- the worker starts a new generation and fills it again in bounded batches, with no restart.
--
-- What it locks. Every statement makes a new table, an index of one, a row of one, or a function,
-- so it takes no lock a writer of the server waits on. The release before this one neither reads
-- nor writes these tables. Rolled back past this release, the triggers stay and keep appending
-- facts that no worker takes, one for each followed write.
set local lock_timeout = '500ms';

-- origin: 0 a writer's fact, 1 a dependent the worker reached from one, 2 the worker's fill.
create table public.scope_cache_pending (
  id bigint generated always as identity primary key,
  kind text not null,
  key text not null,
  owner_kind text not null default '',
  owner_key text not null default '',
  origin smallint not null default 0,
  after_kind text,
  after_key text,
  after_publication bigint,
  stage integer not null default 0,
  generation bigint not null default -1,
  work_owner_kind text not null default '',
  work_owner_key text not null default '',
  present boolean not null default false
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);
create index scope_cache_pending_node on public.scope_cache_pending (kind, key);
create index scope_cache_pending_fill on public.scope_cache_pending (id) where origin=2;

create table public.scope_cache_state (
  id boolean primary key default true check (id),
  generation bigint not null default 0,
  storage text not null default '',
  definition text not null default '',
  phase integer not null default 0,
  after_key text not null default '',
  complete boolean not null default false,
  active bigint not null default 0
);
insert into public.scope_cache_state default values;

create table public.scope_cache_sources (
  source_kind text not null,
  source_key text not null,
  generation bigint not null,
  revision bigint not null,
  publication bigint not null,
  present boolean not null,
  owner_kind text not null,
  owner_key text not null,
  primary key (source_kind, source_key)
);

create table public.scope_cache_reach (
  source_kind text not null,
  source_key text not null,
  dependency_kind text not null,
  dependency_key text not null,
  owner_kind text not null,
  owner_key text not null,
  generation bigint not null,
  publication bigint not null,
  expanded boolean not null default false,
  after_kind text,
  after_key text,
  primary key (source_kind, source_key, publication, dependency_kind, dependency_key)
);
create index scope_cache_reach_dependency on public.scope_cache_reach (dependency_kind, dependency_key, source_kind, source_key, publication);
create index scope_cache_reach_owner on public.scope_cache_reach (dependency_kind, dependency_key, owner_kind, owner_key);
create index scope_cache_reach_generation on public.scope_cache_reach (generation);
create index scope_cache_reach_work on public.scope_cache_reach (publication, dependency_kind, dependency_key) where not expanded;

create table public.scope_cache_sessions (
  source_kind text not null,
  source_key text not null,
  session_id text not null,
  owner_kind text not null,
  owner_key text not null,
  listed boolean not null,
  generation bigint not null,
  publication bigint not null,
  primary key (source_kind, source_key, publication, session_id)
);
create index scope_cache_sessions_owner on public.scope_cache_sessions (owner_kind, owner_key, source_kind, source_key) where listed;
create index scope_cache_sessions_generation on public.scope_cache_sessions (generation);

create index scope_cache_reach_publication on public.scope_cache_reach(publication);
create index scope_cache_sessions_publication on public.scope_cache_sessions(publication);
create table public.scope_cache_retired (
  publication bigint primary key
);

-- Logical apply fires row triggers but not ordinary statement triggers. A row guard therefore
-- resets trust when projection rows arrive outside the worker; TRUNCATE has a statement guard.
create function public.scope_cache_guard() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on'
      and not exists (select from public.scope_cache_pending p where p.kind='everything') then
    insert into public.scope_cache_pending (kind, key) values ('everything', '');
    perform pg_catalog.pg_notify('dispatch_scope_cache', '');
  end if;
  return null;
end $$;
create trigger scope_cache_pending_guard after update or delete on public.scope_cache_pending
  for each row when (pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on')
  execute function public.scope_cache_guard();
create trigger scope_cache_pending_guard_truncate after truncate on public.scope_cache_pending
  for each statement execute function public.scope_cache_guard();
create trigger scope_cache_state_guard after insert or update or delete on public.scope_cache_state
  for each row when (pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on')
  execute function public.scope_cache_guard();
create trigger scope_cache_state_guard_truncate after truncate on public.scope_cache_state
  for each statement execute function public.scope_cache_guard();
create trigger scope_cache_sources_guard after insert or update or delete on public.scope_cache_sources
  for each row when (pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on')
  execute function public.scope_cache_guard();
create trigger scope_cache_sources_guard_truncate after truncate on public.scope_cache_sources
  for each statement execute function public.scope_cache_guard();
create trigger scope_cache_reach_guard after insert or update or delete on public.scope_cache_reach
  for each row when (pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on')
  execute function public.scope_cache_guard();
create trigger scope_cache_reach_guard_truncate after truncate on public.scope_cache_reach
  for each statement execute function public.scope_cache_guard();
create trigger scope_cache_sessions_guard after insert or update or delete on public.scope_cache_sessions
  for each row when (pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on')
  execute function public.scope_cache_guard();
create trigger scope_cache_sessions_guard_truncate after truncate on public.scope_cache_sessions
  for each statement execute function public.scope_cache_guard();
create trigger scope_cache_retired_guard after insert or update or delete on public.scope_cache_retired
  for each row when (pg_catalog.current_setting('dispatch.scope_cache_worker', true) is distinct from 'on')
  execute function public.scope_cache_guard();
create trigger scope_cache_retired_guard_truncate after truncate on public.scope_cache_retired
  for each statement execute function public.scope_cache_guard();
alter table public.scope_cache_pending enable always trigger scope_cache_pending_guard;
alter table public.scope_cache_pending enable always trigger scope_cache_pending_guard_truncate;
alter table public.scope_cache_state enable always trigger scope_cache_state_guard;
alter table public.scope_cache_state enable always trigger scope_cache_state_guard_truncate;
alter table public.scope_cache_sources enable always trigger scope_cache_sources_guard;
alter table public.scope_cache_sources enable always trigger scope_cache_sources_guard_truncate;
alter table public.scope_cache_reach enable always trigger scope_cache_reach_guard;
alter table public.scope_cache_reach enable always trigger scope_cache_reach_guard_truncate;
alter table public.scope_cache_sessions enable always trigger scope_cache_sessions_guard;
alter table public.scope_cache_sessions enable always trigger scope_cache_sessions_guard_truncate;
alter table public.scope_cache_retired enable always trigger scope_cache_retired_guard;
alter table public.scope_cache_retired enable always trigger scope_cache_retired_guard_truncate;

-- Every name below is written with its schema and every function with pg_catalog, since a
-- trigger runs under its writer's search_path, which a data-only restore sets empty; unnest and
-- jsonb_array_elements in FROM take none.
create function public.scope_cache_uuid(value text) returns uuid language plpgsql immutable strict as $$
begin
  return value::uuid;
exception when invalid_text_representation then
  return null;
end $$;

-- Appends each distinct [kind, key, owner kind, owner key] of notes whose key is not null.
create function public.scope_cache_note(notes jsonb) returns void language plpgsql as $$
declare
  noted bigint;
begin
  insert into public.scope_cache_pending (kind, key, owner_kind, owner_key)
  select distinct n->>0, n->>1, coalesce(n->>2, ''), coalesce(n->>3, '')
  from jsonb_array_elements(notes) n
  where n->>1 is not null;
  get diagnostics noted = row_count;
  if noted > 0 then
    perform pg_catalog.pg_notify('dispatch_scope_cache', '');
  end if;
end $$;

-- A source row's old and new identities, each with the comment-list owner it names.
create function public.scope_cache_source_written() returns trigger language plpgsql as $$
declare
  before_row jsonb := case when tg_op <> 'INSERT' then pg_catalog.to_jsonb(old) end;
  after_row jsonb := case when tg_op <> 'DELETE' then pg_catalog.to_jsonb(new) end;
  node_kind text := tg_argv[0];
  notes jsonb := '[]'::jsonb;
  side jsonb;
begin
  foreach side in array array[before_row, after_row] loop
    if side is null then
      continue;
    end if;
    if node_kind = 'issue' then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('issue', side->>'key', 'issue', side->>'key'));
    elsif node_kind = 'artifact' then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('artifact', side->>'id', 'artifact', side->>'id'));
      if coalesce((side->>'is_primary')::boolean, false) then
        notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('spec', side->>'issue_key', 'issue', side->>'issue_key'));
      end if;
    else
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array(node_kind, side->>'id',
        case when side->>'issue_key' is not null then 'issue' when side->>'artifact_id' is not null then 'artifact' end,
        coalesce(side->>'issue_key', side->>'artifact_id')));
    end if;
  end loop;
  perform public.scope_cache_note(notes);
  return null;
end $$;

-- An access input's old and new session, person, group or project-mode identity.
create function public.scope_cache_access_written() returns trigger language plpgsql as $$
declare
  before_row jsonb := case when tg_op <> 'INSERT' then pg_catalog.to_jsonb(old) end;
  after_row jsonb := case when tg_op <> 'DELETE' then pg_catalog.to_jsonb(new) end;
  notes jsonb := '[]'::jsonb;
  side jsonb;
begin
  if tg_op = 'UPDATE' and before_row = after_row then
    return null;
  end if;
  if tg_table_name = 'route_roster_session_projects' then
    select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array('session', listed.key)), '[]'::jsonb) into notes
    from (
      select pg_catalog.jsonb_object_keys(case when pg_catalog.jsonb_typeof(before_row->'projects') = 'object' then before_row->'projects' else '{}'::jsonb end) as key
      union
      select pg_catalog.jsonb_object_keys(case when pg_catalog.jsonb_typeof(after_row->'projects') = 'object' then after_row->'projects' else '{}'::jsonb end) as key
    ) listed
    where before_row->'projects'->listed.key is distinct from after_row->'projects'->listed.key;
    perform public.scope_cache_note(notes);
    return null;
  end if;
  if tg_table_name = 'session_projects_filled' or (tg_table_name = 'projects' and (tg_op <> 'UPDATE'
      or (before_row->'key', before_row->'visibility') is distinct from (after_row->'key', after_row->'visibility'))) then
    notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('session_mode', 'projects'));
  end if;
  foreach side in array array[before_row, after_row] loop
    if side is null then
      continue;
    end if;
    if tg_table_name in ('session_projects', 'session_reached_projects', 'session_owners') then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('session', side->>'session_id'));
    elsif tg_table_name = 'people' then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('person', side->>'email'));
    elsif tg_table_name = 'access_group_members' then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('person', side->>'person'));
    elsif tg_table_name = 'project_access' then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array(
        case when side->>'principal_kind' = 'group' then 'group' else 'person' end, side->>'principal'));
    elsif tg_table_name = 'projects' and (tg_op <> 'UPDATE' or before_row->'owner' is distinct from after_row->'owner') then
      notes := notes || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('person', side->>'owner'));
    end if;
  end loop;
  perform public.scope_cache_note(notes);
  return null;
end $$;

-- A TRUNCATE of a followed relation removes rows no row trigger saw.
create function public.scope_cache_truncated() returns trigger language plpgsql as $$
begin
  perform public.scope_cache_note(pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_array('everything', '')));
  return null;
end $$;

-- A node's direct dependencies in the caller's snapshot: the identities its stored selection,
-- its owner's access or its tied people consult. A missing target keeps its identity. A comment
-- whose own anchor or owner selects a document never consults its ask or reply chain, and one
-- whose ask selects a document never consults its reply chain. Quoted holders parse as
-- refs.ReplyBlockScopeColumn does. These are a superset across readers; access decides each one.
create function public.scope_cache_dependencies(node_kind text, node_key text)
returns table (kind text, key text) language plpgsql stable as $$
declare
  held record;
  document uuid;
  asked uuid;
  holder text;
begin
  if node_kind = 'artifact' then
    return query select v.kind, v.key from public.artifacts a
      cross join lateral (values ('session'::text, a.session_id), ('session_mode'::text, 'projects'::text)) v (kind, key)
      where a.id = public.scope_cache_uuid(node_key) and a.project_key is null and a.session_id is not null;
  elsif node_kind = 'spec' then
    return query select 'artifact'::text, a.id::text from public.artifacts a where a.issue_key = node_key and a.is_primary limit 1;
  elsif node_kind = 'ask' then
    for held in select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor from public.asks k
        where k.id = public.scope_cache_uuid(node_key) loop
      if held.issue_key is not null then
        return query select 'issue'::text, held.issue_key::text;
      end if;
      if held.artifact_id is not null then
        return query select 'artifact'::text, held.artifact_id::text;
      end if;
      document := coalesce(held.block_artifact_id, public.scope_cache_uuid(held.anchor->>'artifact_id'), held.artifact_id);
      if document is not null then
        return query select 'artifact'::text, document::text;
      elsif held.issue_key is not null then
        return query select 'spec'::text, held.issue_key::text;
      end if;
    end loop;
  elsif node_kind = 'comment' then
    for held in select c.issue_key, c.artifact_id, c.ask_id, c.reply_to, c.replies_to_block, c.anchor
        from public.comments c where c.id = public.scope_cache_uuid(node_key) loop
      if held.issue_key is not null then
        return query select 'issue'::text, held.issue_key::text;
      end if;
      if held.artifact_id is not null then
        return query select 'artifact'::text, held.artifact_id::text;
      end if;
      document := coalesce(public.scope_cache_uuid(held.anchor->>'artifact_id'), held.artifact_id);
      if document is not null then
        return query select 'artifact'::text, document::text;
      else
        asked := null;
        if held.ask_id is not null then
          return query select 'ask'::text, held.ask_id::text;
          select coalesce(k.block_artifact_id, public.scope_cache_uuid(k.anchor->>'artifact_id'), k.artifact_id,
              (select a.id from public.artifacts a where a.issue_key = k.issue_key and a.is_primary limit 1))
            into asked from public.asks k where k.id = held.ask_id;
        end if;
        if asked is null then
          if held.reply_to is not null then
            return query select 'comment'::text, held.reply_to::text;
          elsif held.issue_key is not null then
            return query select 'spec'::text, held.issue_key::text;
          end if;
        end if;
      end if;
      holder := pg_catalog.split_part(held.replies_to_block, '/', 1);
      document := public.scope_cache_uuid(pg_catalog.split_part(pg_catalog.split_part(held.replies_to_block, '/', 2), '#', 1));
      if holder in ('artifact', 'ask', 'comment', 'message') and document is not null then
        return query select holder, document::text;
      end if;
    end loop;
  elsif node_kind = 'message' then
    for held in select m.issue_key from public.messages m
        where m.id = public.scope_cache_uuid(node_key) and m.issue_key is not null loop
      return query select 'issue'::text, held.issue_key::text;
      return query select 'spec'::text, held.issue_key::text;
    end loop;
  end if;
end $$;

-- Structural nodes read one primary-key row (a spec at most one partial-unique-index row)
-- and emit at most four identities. Only session/person adjacency can grow; those arms page
-- their indexed child keys before returning to the resumable worker.
create function public.scope_cache_children(p_kind text, p_key text, p_after_kind text, p_after_key text, p_limit integer)
returns table (kind text, key text) language plpgsql stable as $$
declare
  after_login text := p_after_key;
  next_login text;
  taken integer := 0;
begin
  if p_kind = 'session' then
    while taken<p_limit loop
      select o.login into next_login from public.session_owners o
        where o.session_id=p_key and (after_login is null or o.login>after_login) order by o.login limit 1;
      if not found then exit; end if;
      return query select 'person'::text,next_login;
      after_login:=next_login;
      taken:=taken+1;
    end loop;
  elsif p_kind = 'person' then
    return query select 'group'::text, m.group_name from public.access_group_members m
      where m.person=p_key and (p_after_key is null or m.group_name>p_after_key) order by m.group_name limit p_limit;
  else
    return query select distinct d.kind,d.key from public.scope_cache_dependencies(p_kind,p_key) d
      where d.key is not null and (p_after_kind is null or (d.kind,d.key)>(p_after_kind,p_after_key))
      order by d.kind,d.key limit p_limit;
  end if;
end $$;

-- Only one fact is active across commits. No access root can retire while a source's closure
-- is being assembled from several snapshots. A concurrent base write stays pending until
-- after publication; a topology fact reaches every source that visited its node.
create function public.scope_cache_process(p_id bigint, p_generation bigint, p_budget integer,
  out visited integer, out marked text) returns record language plpgsql as $$
declare
  fact public.scope_cache_pending;
  frontier public.scope_cache_reach;
  child record;
  published public.scope_cache_sources;
  dependent record;
  list_issue text;
  list_artifact uuid;
  held boolean := false;
  added integer := 0;
  last_kind text;
  last_key text;
  last_publication bigint;
begin
  visited := 0;
  marked := null;
  select p.* into fact from public.scope_cache_pending p where p.id=p_id;
  if not found then return; end if;
  if fact.generation=-1 then
    update public.scope_cache_pending set generation=p_generation where id=p_id;
    fact.generation:=p_generation;
  elsif fact.generation<>p_generation then
    insert into public.scope_cache_pending(kind,key,owner_kind,owner_key,origin,generation)
      values(fact.kind,fact.key,fact.owner_kind,fact.owner_key,fact.origin,p_generation);
    delete from public.scope_cache_pending where id=p_id;
    return;
  end if;
  if fact.stage=0 then
    if fact.kind='comment' then
      select c.issue_key,c.artifact_id,true into list_issue,list_artifact,held from public.comments c where c.id=public.scope_cache_uuid(fact.key);
    elsif fact.kind='ask' then
      select k.issue_key,k.artifact_id,true into list_issue,list_artifact,held from public.asks k where k.id=public.scope_cache_uuid(fact.key);
    elsif fact.kind='message' then
      select m.issue_key,true into list_issue,held from public.messages m where m.id=public.scope_cache_uuid(fact.key);
    elsif fact.kind='artifact' then
      select a.id,true into list_artifact,held from public.artifacts a where a.id=public.scope_cache_uuid(fact.key);
    end if;
    fact.present := coalesce(held,false);
    fact.work_owner_kind := case when list_issue is not null then 'issue' when list_artifact is not null then 'artifact' else '' end;
    fact.work_owner_key := coalesce(list_issue,list_artifact::text,'');
    fact.stage := case when fact.kind in ('comment','ask','message','artifact') then 1 else 3 end;
    update public.scope_cache_pending set present=fact.present,work_owner_kind=fact.work_owner_kind,
      work_owner_key=fact.work_owner_key,stage=fact.stage where id=p_id;
    if fact.stage=1 then
      insert into public.scope_cache_reach(source_kind,source_key,dependency_kind,dependency_key,owner_kind,owner_key,generation,publication)
      values(fact.kind,fact.key,fact.kind,fact.key,fact.work_owner_kind,fact.work_owner_key,p_generation,p_id);
    end if;
  end if;
  if fact.stage=1 then
    select r.* into frontier from public.scope_cache_reach r where r.publication=p_id and not r.expanded
      order by r.dependency_kind,r.dependency_key limit 1;
    if found then
      for child in select * from public.scope_cache_children(frontier.dependency_kind,frontier.dependency_key,
          frontier.after_kind,frontier.after_key,p_budget)
      loop
        insert into public.scope_cache_reach(source_kind,source_key,dependency_kind,dependency_key,owner_kind,owner_key,generation,publication)
        values(fact.kind,fact.key,child.kind,child.key,fact.work_owner_kind,fact.work_owner_key,p_generation,p_id)
        on conflict do nothing;
        added := added+1;
        last_kind := child.kind;
        last_key := child.key;
      end loop;
      if frontier.dependency_kind='session' then
        insert into public.scope_cache_sessions(source_kind,source_key,session_id,owner_kind,owner_key,listed,generation,publication)
        values(fact.kind,fact.key,frontier.dependency_key,fact.work_owner_kind,fact.work_owner_key,
          coalesce((select l.projects ? frontier.dependency_key from public.route_roster_session_projects l where l.id=true),false),p_generation,p_id)
        on conflict do nothing;
      end if;
      update public.scope_cache_reach set expanded=(added<p_budget),after_kind=last_kind,after_key=last_key
        where source_kind=fact.kind and source_key=fact.key and publication=p_id
          and dependency_kind=frontier.dependency_kind and dependency_key=frontier.dependency_key;
      visited := greatest(added,1);
      return;
    end if;
    insert into public.scope_cache_retired(publication)
      select s.publication from public.scope_cache_sources s where s.source_kind=fact.kind and s.source_key=fact.key
      on conflict do nothing;
    insert into public.scope_cache_sources as s(source_kind,source_key,generation,revision,publication,present,owner_kind,owner_key)
    values(fact.kind,fact.key,p_generation,1,p_id,fact.present,fact.work_owner_kind,fact.work_owner_key)
    on conflict(source_kind,source_key) do update set generation=excluded.generation,revision=s.revision+1,
      publication=excluded.publication,present=excluded.present,owner_kind=excluded.owner_kind,owner_key=excluded.owner_key;
    if fact.present and fact.origin=1 then marked:=fact.kind||' '||fact.key; end if;
    fact.stage:=3;
    update public.scope_cache_pending set stage=3 where id=p_id;
  end if;
  if fact.origin<>0 then
    delete from public.scope_cache_pending where id=p_id;
    return;
  end if;
  last_kind:=fact.after_kind;
  last_key:=fact.after_key;
  last_publication:=fact.after_publication;
  for dependent in
    select r.source_kind,r.source_key,r.publication from public.scope_cache_reach r
    where r.dependency_kind=fact.kind and r.dependency_key=fact.key
      and (fact.after_kind is null or (r.source_kind,r.source_key,r.publication)>(fact.after_kind,fact.after_key,fact.after_publication))
    order by r.source_kind,r.source_key,r.publication limit p_budget
  loop
    select s.* into published from public.scope_cache_sources s
      where s.source_kind=dependent.source_kind and s.source_key=dependent.source_key
        and s.publication=dependent.publication and s.generation=p_generation;
    if found and (dependent.source_kind,dependent.source_key)<>(fact.kind,fact.key)
        and not exists(select from public.scope_cache_pending q where q.kind=dependent.source_kind and q.key=dependent.source_key and q.origin=1 and q.stage=0) then
      insert into public.scope_cache_pending(kind,key,owner_kind,owner_key,origin)
      values(dependent.source_kind,dependent.source_key,published.owner_kind,published.owner_key,1);
    end if;
    visited:=visited+1;
    last_kind:=dependent.source_kind;
    last_key:=dependent.source_key;
    last_publication:=dependent.publication;
  end loop;
  if visited<p_budget then
    delete from public.scope_cache_pending where id=p_id;
  else
    update public.scope_cache_pending set after_kind=last_kind,after_key=last_key,after_publication=last_publication where id=p_id;
  end if;
end $$;

-- Marks the sources a unit published with the existing marks and bumps, in the owner order the
-- marking triggers take them, so the worker and a writer never hold two lists in opposite order.
create function public.scope_cache_mark(markers text[]) returns void language plpgsql as $$
declare
  item record;
begin
  for item in
    select m.kind, m.key, c.id as comment_id, c.issue_key as comment_issue, c.artifact_id as comment_artifact,
      k.issue_key as ask_issue, k.artifact_id as ask_artifact, ms.issue_key as message_issue
    from (
      select distinct pg_catalog.split_part(x, ' ', 1) as kind, pg_catalog.split_part(x, ' ', 2) as key from unnest(markers) x
    ) m
    left join public.comments c on m.kind = 'comment' and c.id = public.scope_cache_uuid(m.key)
    left join public.asks k on m.kind = 'ask' and k.id = public.scope_cache_uuid(m.key)
    left join public.messages ms on m.kind = 'message' and ms.id = public.scope_cache_uuid(m.key)
    order by c.issue_key, c.artifact_id, c.id, m.kind, m.key
  loop
    if item.kind = 'comment' and item.comment_id is not null then
      perform public.comment_list_mark(item.comment_issue, item.comment_artifact, item.comment_id);
      perform public.question_owner_bump(item.comment_issue, item.comment_artifact);
    elsif item.kind = 'ask' and (item.ask_issue is not null or item.ask_artifact is not null) then
      perform public.question_owner_bump(item.ask_issue, item.ask_artifact);
    elsif item.kind = 'message' and item.message_issue is not null then
      perform public.question_owner_bump(item.message_issue, null);
    elsif item.kind = 'artifact' and public.scope_cache_uuid(item.key) is not null then
      perform public.question_document_bump(public.scope_cache_uuid(item.key));
      perform public.question_owner_bump(null, public.scope_cache_uuid(item.key));
    end if;
  end loop;
end $$;
