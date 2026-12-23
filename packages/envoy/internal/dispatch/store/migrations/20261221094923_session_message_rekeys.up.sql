create function public.dispatch_reread_message_citations(message uuid) returns bigint
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  citation record;
  total bigint := 0;
  changed bigint;
begin
  for citation in select * from (values ('block_refs', 'artifact_id'), ('ask_block_refs', 'ask_id'),
    ('comment_block_refs', 'comment_id'), ('message_block_refs', 'message_id')) as refs(table_name, source_id)
  loop
    execute format('with wanted as materialized (
      select %1$I as source_id, block_id, to_kind, to_id, kind, target_project_key as stored,
        public.dispatch_project_of_item(to_kind, to_id) as expected
      from public.%2$I where to_kind in (''message'', ''message_block'') and lower(split_part(to_id, ''#'', 1)) = $1::text)
      update public.%2$I b set target_project_key = w.expected from wanted w
      where (b.%1$I, b.block_id, b.to_kind, b.to_id, b.kind) = (w.source_id, w.block_id, w.to_kind, w.to_id, w.kind)
        and b.target_project_key is not distinct from w.stored and w.stored is distinct from w.expected',
      citation.source_id, citation.table_name) using message;
    get diagnostics changed = row_count;
    total := total + changed;
  end loop;
  with wanted as materialized (
    select id, target_project_key as stored, public.dispatch_project_of_item(suggested_kind, suggested_id) as expected
    from public.write_suggestions where suggested_kind in ('message', 'message_block')
      and lower(split_part(suggested_id, '#', 1)) = message::text)
  update public.write_suggestions w set target_project_key = d.expected from wanted d where w.id = d.id
    and w.target_project_key is not distinct from d.stored and d.stored is distinct from d.expected;
  get diagnostics changed = row_count;
  return total + changed;
end $$;
revoke execute on function public.dispatch_reread_message_citations(uuid) from public;
grant execute on function public.dispatch_reread_message_citations(uuid) to dispatch_app;

create function public.dispatch_rekey_message_copies(message uuid) returns bigint
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare total bigint; changed bigint;
begin
  with wanted as materialized (
    select e.id, e.subject_project as p, e.subject_owner as o, e.subject_parties as a,
      k.subject_project, k.subject_owner, k.subject_parties
    from public.events e cross join lateral public.dispatch_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) k
    where public.dispatch_message_event_id(e.type, e.payload) = message)
  update public.events e set subject_project = w.subject_project, subject_owner = w.subject_owner, subject_parties = w.subject_parties
  from wanted w where e.id = w.id and (e.subject_project, e.subject_owner, e.subject_parties) is not distinct from (w.p, w.o, w.a)
    and (w.p, w.o, w.a) is distinct from (w.subject_project, w.subject_owner, w.subject_parties);
  get diagnostics total = row_count;

  with wanted as materialized (
    select x.event_id, x.role, x.keep_attempt, x.project_key as p, x.owner as o, x.parties as a,
      k.subject_project, k.subject_owner, k.subject_parties
    from public.events e join public.outbox_role_copy_expiries x on x.event_id = e.id
    cross join lateral public.dispatch_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) k
    where public.dispatch_message_event_id(e.type, e.payload) = message)
  update public.outbox_role_copy_expiries x set project_key = w.subject_project, owner = w.subject_owner, parties = w.subject_parties
  from wanted w where (x.event_id, x.role, x.keep_attempt) = (w.event_id, w.role, w.keep_attempt)
    and (x.project_key, x.owner, x.parties) is not distinct from (w.p, w.o, w.a)
    and (w.p, w.o, w.a) is distinct from (w.subject_project, w.subject_owner, w.subject_parties);
  get diagnostics changed = row_count;
  total := total + changed;

  with wanted as materialized (
    select q.id, q.project_key as p, q.owner as o, q.parties as a, k.*
    from public.search_term_queue q
    cross join lateral public.dispatch_search_term_queue_owner(q.kind, q.issue_key, q.artifact_id, q.item_id) k
    where q.kind = 'message' and q.item_id = message)
  update public.search_term_queue q set project_key = w.project_key, owner = w.owner, parties = w.parties
  from wanted w where q.id = w.id and (q.project_key, q.owner, q.parties) is not distinct from (w.p, w.o, w.a)
    and (w.p, w.o, w.a) is distinct from (w.project_key, w.owner, w.parties);
  get diagnostics changed = row_count;
  return total + changed;
end $$;
revoke execute on function public.dispatch_rekey_message_copies(uuid) from public;
grant execute on function public.dispatch_rekey_message_copies(uuid) to dispatch_app;

create function public.dispatch_message_key_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare relation text;
begin
  foreach relation in array array['message_blocks', 'message_block_state', 'message_block_refs', 'message_deliveries',
      'message_send_request_keys', 'user_agent_thread_dismissed'] loop
    execute format('update public.%I set project_key = $2, owner = $3, parties = $4
      where message_id = $1 and (project_key, owner, parties) is distinct from ($2, $3, $4)', relation)
      using new.id, new.project_key, new.owner, new.parties;
  end loop;
  update public.kept_delivery_expiries k set project_key = new.project_key, owner = new.owner, parties = new.parties
  where k.post_kind = 'message' and k.post_id = new.id
    and (k.project_key, k.owner, k.parties) is distinct from (new.project_key, new.owner, new.parties);
  update public.post_body_history h set project_key = new.project_key, owner = new.owner, parties = new.parties
  where h.message_id = new.id and (h.project_key, h.owner, h.parties) is distinct from (new.project_key, new.owner, new.parties);
  perform public.dispatch_rekey_message_copies(new.id);
  perform public.dispatch_reread_message_citations(new.id);
  return null;
end $$;
revoke execute on function public.dispatch_message_key_changed() from public;
grant execute on function public.dispatch_message_key_changed() to dispatch_app;

create function public.dispatch_rekey_session_messages() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  relation text;
  message uuid;
  broadcast uuid;
  wanted record;
  targets text[];
begin
  foreach relation in array array['session_owners', 'session_titles', 'user_agent_pin', 'user_agent_read',
      'user_agent_reply_read', 'user_agent_state', 'delivery_session_group_members'] loop
    execute format('update public.%I t set project_key = k.project_key, owner = k.owner, parties = k.parties
      from public.dispatch_session_owner($1) k where t.session_id = $1
        and (t.project_key, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)', relation) using new.id;
  end loop;

  -- A placement already holds the exclusive session lock. Do not take the other party's
  -- session lock here: two placements can share a message. Serialize on the message row,
  -- then read the current projects in a fresh statement, in id order on both placements.
  for message in
    with recursive thread(id) as (
      select m.id from public.messages m where m.issue_key is null and m.in_reply_to is null
        and (m.target = 'session:' || new.id or (m.author->>'kind' = 'session' and m.author->>'id' = new.id))
      union select m.id from public.messages m join thread t on m.in_reply_to = t.id where m.issue_key is null)
    select id from thread order by id
  loop
    perform 1 from public.messages m where m.id = message for no key update;
    select * into wanted from public.dispatch_message_owner(message);
    update public.messages m set project_key = wanted.project_key, owner = wanted.owner, parties = wanted.parties
    where m.id = message and (m.project_key, m.owner, m.parties) is distinct from (wanted.project_key, wanted.owner, wanted.parties);
  end loop;

  for broadcast in select b.id from public.broadcasts b where
      (b.author->>'kind' = 'session' and b.author->>'id' = new.id)
        or exists (select from public.messages m where m.broadcast_id = b.id and m.target = 'session:' || new.id)
      order by b.id loop
    perform 1 from public.broadcasts b where b.id = broadcast for no key update;
    select k.* into wanted from public.broadcasts b
    cross join lateral public.dispatch_broadcast_owner(b.author, case when b.writer_generation is not null then b.writer_person end) k
    where b.id = broadcast;
    targets := public.dispatch_broadcast_targets(broadcast);
    update public.broadcasts b set project_key = wanted.project_key, owner = wanted.owner, parties = wanted.parties, target_project_keys = targets
    where b.id = broadcast and (b.project_key, b.owner, b.parties, b.target_project_keys)
      is distinct from (wanted.project_key, wanted.owner, wanted.parties, targets);
  end loop;
  return null;
end $$;
revoke execute on function public.dispatch_rekey_session_messages() from public;
grant execute on function public.dispatch_rekey_session_messages() to dispatch_app;

-- Predecessor releases already send group notifications from the database. Key-only updates
-- must not add a source change to that log.
create or replace function public.delivery_session_groups_changed() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and (to_jsonb(old) - array['updated_at','project_key','owner','parties'])
    is not distinct from (to_jsonb(new) - array['updated_at','project_key','owner','parties']) then
    return null;
  end if;
  perform delivery_change_log('session_group', null, null, null, null, null);
  return null;
end $$;

create function public.dispatch_fill_message_dependents(after_id uuid, batch_limit integer,
    out written bigint, out last_id uuid)
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare ids uuid[]; message uuid;
begin
  select array_agg(id order by id) into ids from (
    select m.id from public.messages m where (after_id is null or m.id > after_id) order by m.id limit batch_limit) b;
  written := 0;
  last_id := ids[cardinality(ids)];
  if last_id is null then return; end if;
  perform public.dispatch_share_item_session_keys(array(select 'message' from unnest(ids)), array(select id::text from unnest(ids) id));
  foreach message in array ids loop
    written := written + public.dispatch_rekey_message_copies(message) + public.dispatch_reread_message_citations(message);
  end loop;
end $$;
revoke execute on function public.dispatch_fill_message_dependents(uuid, integer) from public;
grant execute on function public.dispatch_fill_message_dependents(uuid, integer) to dispatch_app;
