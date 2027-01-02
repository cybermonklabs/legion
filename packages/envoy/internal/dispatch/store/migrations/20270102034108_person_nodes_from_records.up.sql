-- 20270102034108_person_nodes_from_records.up.sql: person_nodes takes what reached a person from the records of a
-- delivery, event_recipients and comment_deliveries, and no longer from the link delivered_to.
--
-- person_nodes_bring gives a direct post no row and takes away one that stands.
--
-- Each of the two records of a copy, its row of event_recipients and its name in published_destinations, comes first in
-- some save, and neither save sees what the other has not committed. So each has a trigger that notes the pair, and
-- person_nodes_settle asks comment_reached_sessions at the commit, under the session's lock. A row of event_recipients that
-- is written with its event (at_commit) makes no note: the outbox sends the event only after that save has committed, so the
-- trigger of event_delivery_state comes later.
--
-- The triggers are deferred, as those of 20261231213001, for the reason that 20261231213000 gives. A program that writes
-- such records in bulk commits at most about 1,000 in one transaction, as 20261231213001 says.
--
-- A build that serves beside this schema writes both records and the link. The trigger of graph_tuples goes on noting the
-- link until the next file, which makes a second note of the same pair and nothing more.
--
-- Locks: SHARE ROW EXCLUSIVE on the three tables at once or not at all.
set local lock_timeout = '500ms';
lock table public.event_recipients, public.event_delivery_state, public.comment_deliveries in share row exclusive mode nowait;

create or replace function public.person_nodes_bring(p_logins text[], p_kinds text[], p_ids text[], p_sessions text[]) returns bigint
  language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  changed bigint;
begin
  perform public.person_nodes_lock('person-nodes-person', p_logins);
  with asked as materialized (
    select pair.login, pair.kind, pair.id, max(pair.session_id) as session_id,
           case when pair.kind = 'comment' and pg_input_is_valid(pair.id, 'uuid') then pair.id::uuid end as comment_id
    from unnest(p_logins, p_kinds, p_ids, p_sessions) pair(login, kind, id, session_id)
    group by 1, 2, 3
  ), stands as materialized (
    select asked.login, asked.kind, asked.id, tied.wrote, tied.received, post.project_key,
           case when post.project_key is not null then post.at end as at
    from asked
    cross join lateral (
      select coalesce((select t.asserted from public.graph_tuples t
               where t.from_kind = asked.kind and t.from_id = asked.id and t.kind = 'authored_by'
                 and t.to_kind = 'person' and t.to_id = asked.login
               order by t.seq desc limit 1), false) as wrote,
             exists (select from (
               select asked.session_id
               where exists (select from public.comment_reached_sessions named
                             where named.comment_id = asked.comment_id and named.session_id = asked.session_id)
               union all
               select distinct each.session_id from public.comment_reached_sessions each where each.comment_id = asked.comment_id
             ) reached
             where (
               select t.asserted from public.graph_tuples t
               where t.from_kind = 'session' and t.from_id = reached.session_id and t.kind = 'alias_of'
                 and t.to_kind = 'person' and t.to_id = asked.login
               order by t.seq desc limit 1
             )) as received
      offset 0
    ) tied
    left join lateral (
      select coalesce(i.project_key, a.project_key) as project_key, c.created_at as at,
             c.issue_key is null and c.artifact_id is null as direct
      from public.comments c
      left join public.issues i on i.key = c.issue_key
      left join public.artifacts a on a.id = c.artifact_id
      where c.id = asked.comment_id and c.id::text = asked.id
    ) post on true
    where (tied.wrote or tied.received) and post.direct is not true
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

create or replace function public.person_nodes_settle() returns trigger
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
    select note.login, 'comment', reached.comment_id::text, note.session_id
    from unnest(notes) note
    cross join lateral (
      select each.comment_id from public.comment_reached_sessions each where each.session_id = note.session_id offset 0
    ) reached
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

create constraint trigger person_nodes_note_recipient
  after insert on public.event_recipients
  deferrable initially deferred
  for each row
  when (new.addressee_kind = 'session' and new.comment_id is not null and not new.at_commit)
  execute function public.person_nodes_note_recipient();

create constraint trigger person_nodes_note_published_inserted
  after insert on public.event_delivery_state
  deferrable initially deferred
  for each row
  when (new.published_destinations <> '{}')
  execute function public.person_nodes_note_published();

create constraint trigger person_nodes_note_published_updated
  after update of published_destinations on public.event_delivery_state
  deferrable initially deferred
  for each row
  when (new.published_destinations is distinct from old.published_destinations)
  execute function public.person_nodes_note_published();

create constraint trigger person_nodes_note_attempt_inserted
  after insert on public.comment_deliveries
  deferrable initially deferred
  for each row
  when (new.session_id is not null and new.reached_at is not null)
  execute function public.person_nodes_note_attempt();

create constraint trigger person_nodes_note_attempt_updated
  after update of state, session_id, reached_at on public.comment_deliveries
  deferrable initially deferred
  for each row
  when (new.session_id is not null and new.reached_at is not null and (old.session_id is distinct from new.session_id
    or old.reached_at is null and old.state not in ('sent', 'queued')))
  execute function public.person_nodes_note_attempt();
