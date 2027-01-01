-- 20270101183002_agreements_decisions.up.sql: each agreement with a decision becomes a row of agreements, and the three old
-- places go on for the builds that read and write them.
--
-- A build of the release before keeps one agreement for each decision: a row of decision_keeps, a link kept_by to the
-- person, and a value kept_text_sum with the text that the person agreed with. Two triggers hold both forms together, each
-- at the commit, so the order of a build's own statements does not matter:
--
--   decision_keeps_make_agreement       what such a build writes becomes a row of agreements. Who agreed, the person or an
--                                       agent, is in the link of that moment, or in the event of a link that leaves it out.
--                                       A heading has no link, so there it is in the event of that moment.
--   agreements_state_old_decision       the old places follow agreements. They show the newest agreement with the words that
--                                       were agreed with last, or the newest of all where none has them.
--
-- decision_keeps_make_agreement writes agreements on each write of an old row, also where it changes no agreement, so the old
-- places are set again after it. The writes of agreements_state_old_decision itself start no trigger on decision_keeps.
--
-- decision_keeps_make_agreement has the old places set before it ends. Left to the commit, that work would stand in the same
-- round as person_nodes_settle, whose locks have to be the last of the commit: a save could then hold a person and wait here
-- for a save that waits for the person.
--
-- The stored agreements move the same way: the last update writes each old row again. Before that, an insert takes the
-- people whose links stand beside the one that the old row names, because the first trigger takes such links back.
--
-- At the end it warns how many agreements a build lost before, since each agreement replaced the one that stood. Nothing
-- brings those back.
--
-- The removal of a document locks its row first and decision_keeps after it. So the rows of the documents are locked here in
-- advance and without a wait.
lock table agreements, decision_keeps in share row exclusive mode nowait;
do $$ begin perform from artifacts where id in (select artifact_id from decision_keeps) order by id for key share nowait; end $$;

create function agreement_actor(a agreements) returns jsonb language sql immutable set search_path = pg_catalog, public, pg_temp as $$
  select jsonb_build_object('kind', 'user', 'id', a.login) || case when a.token_id is null and a.session is null then '{}'::jsonb
    else jsonb_build_object('act', jsonb_strip_nulls(jsonb_build_object('token_id', a.token_id, 'session', a.session))) end $$;

create function agreements_state_old_decision() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed agreements := case when tg_op = 'DELETE' then old else new end;
  newest agreements;
  address text;
  words text;
  on_node boolean;
  before text := coalesce(current_setting('dispatch.agreements_states', true), '');
begin
  select ref_key || '#' || changed.block_id into address from artifacts where id = changed.artifact_id;
  if address is null then return null; end if;
  if tg_op <> 'DELETE' then words := nullif(changed.text_sha256, ''); end if;
  if words is null then
    select nullif(text_sha256, '') into words from decision_keeps where artifact_id = changed.artifact_id and block_id = changed.block_id;
  end if;
  select * into newest from agreements where artifact_id = changed.artifact_id and block_id = changed.block_id
    order by (text_sha256 is not distinct from words) desc, agreed_at desc, id desc limit 1;
  on_node := exists (select from graph_nodes where kind = 'block' and id = address and supertag = 'decision');
  perform set_config('dispatch.agreements_states', 'on', true);
  if newest.id is null then
    delete from decision_keeps where artifact_id = changed.artifact_id and block_id = changed.block_id;
  else
    insert into decision_keeps as k (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
    values (newest.artifact_id, newest.block_id, newest.text_sha256, newest.changed_version, newest.login, newest.agreed_at)
    on conflict (artifact_id, block_id) do update set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version, kept_by = excluded.kept_by, kept_at = excluded.kept_at
      where (k.text_sha256, k.changed_version, k.kept_by, k.kept_at) is distinct from (excluded.text_sha256, excluded.changed_version, excluded.kept_by, excluded.kept_at);
  end if;
  perform set_config('dispatch.agreements_states', before, true);
  if not on_node then return null; end if;
  insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  select 'block', address, 'kept_by', 'person', link.to_id, now(), agreement_actor(changed), 0, false
  from (select distinct on (to_id) to_id, asserted from graph_tuples where from_kind = 'block' and from_id = address and kind = 'kept_by' and to_kind = 'person' order by to_id, seq desc) link
  where link.asserted and link.to_id is distinct from newest.login;
  if newest.id is not null and not exists (select from graph_nodes where kind = 'person' and id = newest.login) then
    insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
    values ('person', newest.login, 'person', 'project', 'live', newest.agreed_at, agreement_actor(newest), 0) on conflict (kind, id) do nothing;
  end if;
  if newest.id is not null and not exists (
    select from (select asserted, at, coalesce(who, public.dispatch_event_actor(source_event)) as who from graph_tuples where from_kind = 'block' and from_id = address and kind = 'kept_by' and to_kind = 'person' and to_id = newest.login order by seq desc limit 1) link
    where link.asserted and link.at = newest.agreed_at
      and (link.who -> 'act' ->> 'token_id', link.who -> 'act' ->> 'session') is not distinct from (newest.token_id, newest.session)) then
    insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
    values ('block', address, 'kept_by', 'person', newest.login, newest.agreed_at, agreement_actor(newest), 0, true);
  end if;
  insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  select 'block', address, 'kept_text_sum', 'value', case when wanted.sum is null then held.to_id else wanted.sum end,
    coalesce(newest.agreed_at, now()), agreement_actor(case when newest.id is null then changed else newest end), 0, wanted.sum is not null
  from (select nullif(newest.text_sha256, '') as sum) wanted
  left join lateral (select to_id, asserted from graph_tuples where from_kind = 'block' and from_id = address and kind = 'kept_text_sum' order by seq desc limit 1) held on true
  where wanted.sum is distinct from case when held.asserted then held.to_id end;
  return null;
end $$;
create function decision_keeps_make_agreement() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  keeper jsonb;
begin
  select coalesce(t.who, public.dispatch_event_actor(t.source_event)) into keeper from artifacts a join graph_tuples t on t.from_kind = 'block' and t.from_id = a.ref_key || '#' || new.block_id
    and t.kind = 'kept_by' and t.to_kind = 'person' and t.to_id = new.kept_by and t.at = new.kept_at and t.asserted
  where a.id = new.artifact_id order by t.seq desc limit 1;
  if keeper is null then
    select e.actor into keeper from artifacts a join events e on e.issue_key = a.issue_key and e.created_at = new.kept_at and e.type = 'decision.kept'
      and e.payload ->> 'artifact_id' = new.artifact_id::text and e.payload ->> 'block_id' = new.block_id
    where a.id = new.artifact_id order by e.id desc limit 1;
  end if;
  if keeper is null then
    if exists (select from artifacts where id = new.artifact_id) then raise warning 'decision_keeps %/%: no link and no event says who agreed', new.artifact_id, new.block_id; end if;
    return null;
  end if;
  set constraints agreements_state_old_decision_written immediate;
  insert into agreements as g (login, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session)
  values (new.kept_by, new.artifact_id, new.block_id, new.text_sha256, new.changed_version, new.kept_at, keeper -> 'act' ->> 'token_id', keeper -> 'act' ->> 'session')
  on conflict (login, artifact_id, block_id, text_sha256) do update
    set (token_id, session, agreed_at) = (select case when g.token_id is null and g.session is null then null else excluded.token_id end,
          case when g.token_id is null and g.session is null then null else excluded.session end,
          case when (g.token_id is not null or g.session is not null) and excluded.token_id is null and excluded.session is null then excluded.agreed_at else g.agreed_at end);
  set constraints agreements_state_old_decision_written deferred;
  return null;
end $$;
revoke all on function agreement_actor(agreements), agreements_state_old_decision(), decision_keeps_make_agreement() from public;

insert into agreements (login, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session)
select link.to_id, k.artifact_id, k.block_id, coalesce(words.sum, ''), coalesce((e.payload ->> 'changed_version')::integer, k.changed_version), link.at, link.who -> 'act' ->> 'token_id', link.who -> 'act' ->> 'session'
from decision_keeps k join artifacts a on a.id = k.artifact_id
cross join lateral (select distinct on (to_id) to_id, at, coalesce(who, public.dispatch_event_actor(source_event)) as who, source_event, asserted from graph_tuples
  where from_kind = 'block' and from_id = a.ref_key || '#' || k.block_id and kind = 'kept_by' and to_kind = 'person' order by to_id, seq desc) link
left join lateral (select to_id as sum from graph_tuples
  where from_kind = 'block' and from_id = a.ref_key || '#' || k.block_id and kind = 'kept_text_sum' and to_kind = 'value' and asserted and at <= link.at order by seq desc limit 1) words on true
left join events e on e.id = link.source_event and e.type = 'decision.kept'
where link.asserted and link.to_id <> k.kept_by;
create constraint trigger agreements_state_old_decision_written after insert or update of login, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session
  on agreements deferrable initially deferred for each row when (new.artifact_id is not null) execute function agreements_state_old_decision();
create constraint trigger agreements_state_old_decision_removed after delete
  on agreements deferrable initially deferred for each row when (old.artifact_id is not null) execute function agreements_state_old_decision();
create constraint trigger decision_keeps_make_agreement after insert or update of text_sha256, changed_version, kept_by, kept_at
  on decision_keeps deferrable initially deferred for each row when (current_setting('dispatch.agreements_states', true) is distinct from 'on') execute function decision_keeps_make_agreement();
update decision_keeps set kept_at = kept_at;
set constraints all immediate;
do $$
declare
  lost bigint;
begin
  select count(*) into lost
  from decision_keeps k join artifacts a on a.id = k.artifact_id
  join events e on e.issue_key = a.issue_key and e.type = 'decision.kept' and e.payload ->> 'artifact_id' = k.artifact_id::text and e.payload ->> 'block_id' = k.block_id
  left join lateral (select to_id as sum from graph_tuples where from_kind = 'block' and from_id = a.ref_key || '#' || k.block_id and kind = 'kept_text_sum' and to_kind = 'value' and asserted and source_event = e.id limit 1) words on true
  where not exists (select from agreements g where g.artifact_id = k.artifact_id and g.block_id = k.block_id and g.login = lower(e.actor ->> 'id')
    and (g.changed_version = (e.payload ->> 'changed_version')::integer or g.text_sha256 = words.sum)
    and (coalesce(e.actor -> 'act' ->> 'token_id', e.actor -> 'act' ->> 'session') is not null or (g.token_id is null and g.session is null)));
  raise warning 'agreements with a decision that an older build lost before: %', lost;
end $$;
