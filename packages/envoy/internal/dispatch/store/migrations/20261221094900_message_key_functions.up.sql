-- Dispatch supplies these settings on the authenticated writer's transaction only. The row must
-- name that same session as its author. The token's acting person is not an input to this trigger.
create function public.dispatch_stamp_writer() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  author jsonb := to_jsonb(new) -> tg_argv[0];
  binding text := current_setting('dispatch.mint_binding', true);
  session text := case when author->>'kind' = 'session' then author->>'id'
    when author->>'kind' = 'user' and author->'act'->'session_proven' = 'true'::jsonb
    then author->'act'->>'session' end;
begin
  new.writer_session := null;
  new.writer_generation := null;
  new.writer_person := null;
  if session = current_setting('dispatch.mint_session', true)
      and binding ~ '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then
    new.writer_session := session;
    new.writer_generation := binding;
    new.writer_person := nullif(current_setting('dispatch.mint_person', true), '');
  end if;
  return new;
end $$;

create function public.dispatch_actor_party(actor jsonb) returns text
language sql immutable parallel safe as $$
  select case $1->>'kind' when 'session' then 'session:' when 'user' then 'person:' end
    || nullif($1->>'id', '')
$$;

create function public.dispatch_author_parties(parties text[], personal text) returns text[]
language sql immutable parallel safe as $$
  select case when $1 is not null then array(select distinct p
    from unnest($1 || array['person:' || $2]) p where p is not null order by p) end
$$;

-- Unlocking a name or tying it to another person does not change this calculation.
create function public.dispatch_message_root(author jsonb, target text, parent uuid,
    out root_author jsonb, out root_target text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare p uuid := parent; prior record;
begin
  root_author := author;
  root_target := target;
  while p is not null loop
    select m.author, m.target, m.in_reply_to into prior from public.messages m where m.id = p;
    exit when not found;
    root_author := prior.author;
    root_target := prior.target;
    p := prior.in_reply_to;
  end loop;
end $$;
revoke execute on function public.dispatch_message_root(jsonb, text, uuid) from public;
grant execute on function public.dispatch_message_root(jsonb, text, uuid) to dispatch_app;

create function public.dispatch_message_sessions(author jsonb, target text, parent uuid) returns setof text
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select distinct substring(party from 9)
  from public.dispatch_message_root($1, $2, $3) r,
       lateral unnest(array[public.dispatch_actor_party(r.root_author), r.root_target]) party
  where party like 'session:_%'
$$;
revoke execute on function public.dispatch_message_sessions(jsonb, text, uuid) from public;
grant execute on function public.dispatch_message_sessions(jsonb, text, uuid) to dispatch_app;

create function public.dispatch_lock_message_sessions(author jsonb, target text, parent uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare session text;
begin
  for session in select x from public.dispatch_message_sessions(author, target, parent) x order by x loop
    perform public.dispatch_share_session_key(null, session);
  end loop;
end $$;
revoke execute on function public.dispatch_lock_message_sessions(jsonb, text, uuid) from public;
grant execute on function public.dispatch_lock_message_sessions(jsonb, text, uuid) to dispatch_app;

create function public.dispatch_subject_of_message(message_issue_key text, message_author jsonb, message_target text,
    message_in_reply_to uuid, personal text, out project_key text, out owner text, out parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  author_party text;
  target_party text;
begin
  if message_issue_key is not null then
    select i.project_key into project_key from public.issues i where i.key = message_issue_key;
    return;
  end if;
  select public.dispatch_actor_party(r.root_author),
    case when r.root_target like 'session:_%' or r.root_target like 'person:_%' then r.root_target end
  into author_party, target_party
  from public.dispatch_message_root(message_author, message_target, message_in_reply_to) r;
  project_key := coalesce(
    (select s.project_key from public.agent_sessions s where 'session:' || s.id = author_party and author_party like 'session:_%'
       and s.id = substring(author_party from 9)),
    (select s.project_key from public.agent_sessions s where target_party like 'session:_%' and s.id = substring(target_party from 9)));
  if project_key is null then
    owner := coalesce(author_party, target_party, 'deployment');
    parties := public.dispatch_author_parties(array[author_party, target_party], personal);
  end if;
end $$;
revoke execute on function public.dispatch_subject_of_message(text, jsonb, text, uuid, text) from public;
grant execute on function public.dispatch_subject_of_message(text, jsonb, text, uuid, text) to dispatch_app;

create or replace function public.dispatch_subject_of_message(message_issue_key text, message_author jsonb, message_target text,
    message_in_reply_to uuid, out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select k.* from public.dispatch_subject_of_message($1, $2, $3, $4, null) k
$$;

create function public.dispatch_message_owner(message uuid, out project_key text, out owner text, out parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  select k.project_key, k.owner, k.parties into project_key, owner, parties
  from public.messages m cross join lateral public.dispatch_subject_of_message(m.issue_key, m.author, m.target, m.in_reply_to,
    case when m.writer_generation is not null then m.writer_person end) k where m.id = message;
end $$;
revoke execute on function public.dispatch_message_owner(uuid) from public;
grant execute on function public.dispatch_message_owner(uuid) to dispatch_app;

create function public.dispatch_keys_from_session() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare session text := to_jsonb(new)->>tg_argv[0];
begin
  perform public.dispatch_share_session_key(null, session);
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
    from public.dispatch_session_owner(session) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_session() from public;
grant execute on function public.dispatch_keys_from_session() to dispatch_app;

-- The stamp trigger sorts before messages_keys. A broadcast copy always takes its exact source's
-- stamp, including its absence, rather than the credential of whatever transaction inserts it.
create function public.dispatch_keys_of_message() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.issue_key is not null then
    perform 1 from public.issues where key = new.issue_key for key share;
  else
    perform public.dispatch_lock_message_sessions(new.author, new.target, new.in_reply_to);
  end if;
  if tg_op = 'INSERT' and new.broadcast_id is not null then
    select b.writer_session, b.writer_generation, b.writer_person
    into new.writer_session, new.writer_generation, new.writer_person
    from public.broadcasts b where b.id = new.broadcast_id;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_subject_of_message(new.issue_key, new.author, new.target, new.in_reply_to,
    case when new.writer_generation is not null then new.writer_person end) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_message() from public;
grant execute on function public.dispatch_keys_of_message() to dispatch_app;

create function public.dispatch_lock_message(message uuid) returns void
language sql security definer set search_path = pg_catalog, public, pg_temp as $$
  select public.dispatch_lock_message_sessions(m.author, m.target, m.in_reply_to)
  from public.messages m where m.id = $1 and m.issue_key is null
$$;
revoke execute on function public.dispatch_lock_message(uuid) from public;
grant execute on function public.dispatch_lock_message(uuid) to dispatch_app;

create function public.dispatch_keys_from_message() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_table_name = 'message_block_refs' then
    perform public.dispatch_share_item_targets(array['message', new.to_kind], array[new.message_id::text, new.to_id]);
    new.target_project_key := public.dispatch_project_of_item(new.to_kind, new.to_id);
  elsif pg_trigger_depth() = 1 then
    perform public.dispatch_lock_message(new.message_id);
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_message_owner(new.message_id) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_message() from public;
grant execute on function public.dispatch_keys_from_message() to dispatch_app;

create function public.dispatch_post_owner(kind text, post uuid, out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select k.* from public.dispatch_message_owner($2) k where $1 = 'message'
  union all select k.* from public.dispatch_comment_owner($2) k where $1 = 'comment'
$$;
revoke execute on function public.dispatch_post_owner(text, uuid) from public;
grant execute on function public.dispatch_post_owner(text, uuid) to dispatch_app;

create function public.dispatch_keys_from_post() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare kind text; post uuid;
begin
  if tg_table_name = 'post_body_history' then
    kind := case when new.message_id is not null then 'message' else 'comment' end;
    post := coalesce(new.message_id, new.comment_id);
  else
    kind := new.post_kind;
    post := new.post_id;
  end if;
  if pg_trigger_depth() = 1 then
    if kind = 'message' then
      perform public.dispatch_lock_message(post);
    else
      perform public.dispatch_share_item_owner(c.issue_key, c.artifact_id) from public.comments c where c.id = post;
    end if;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_post_owner(kind, post) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_post() from public;
grant execute on function public.dispatch_keys_from_post() to dispatch_app;

create function public.dispatch_broadcast_owner(author jsonb, personal text, out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select s.project_key, case when s.project_key is null then coalesce(p.party, 'deployment') end,
    case when s.project_key is null then public.dispatch_author_parties(array[p.party], $2) end
  from (select public.dispatch_actor_party($1) as party) p
  left join public.agent_sessions s on p.party like 'session:_%' and s.id = substring(p.party from 9)
$$;
revoke execute on function public.dispatch_broadcast_owner(jsonb, text) from public;
grant execute on function public.dispatch_broadcast_owner(jsonb, text) to dispatch_app;

create function public.dispatch_keys_of_broadcast() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.author->>'kind' = 'session' then
    perform public.dispatch_share_session_key(null, new.author->>'id');
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_broadcast_owner(new.author, case when new.writer_generation is not null then new.writer_person end) k;
  if tg_op = 'INSERT' then new.target_project_keys := '{}'; end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_broadcast() from public;
grant execute on function public.dispatch_keys_of_broadcast() to dispatch_app;

create function public.dispatch_broadcast_targets(broadcast uuid) returns text[]
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select array(select distinct a.project_key from public.messages m join public.agent_sessions a
    on m.target = 'session:' || a.id where m.broadcast_id = $1 and a.project_key is not null order by a.project_key)
$$;
revoke execute on function public.dispatch_broadcast_targets(uuid) from public;
grant execute on function public.dispatch_broadcast_targets(uuid) to dispatch_app;

create function public.dispatch_broadcast_copy_targets() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare project text;
begin
  select a.project_key into project from public.agent_sessions a
  where new.target like 'session:_%' and a.id = substring(new.target from 9);
  if project is not null then
    update public.broadcasts b set target_project_keys = array(
      select distinct k from unnest(b.target_project_keys || array[project]) k order by k)
    where b.id = new.broadcast_id and not (project = any(b.target_project_keys));
  end if;
  return null;
end $$;
revoke execute on function public.dispatch_broadcast_copy_targets() from public;
grant execute on function public.dispatch_broadcast_copy_targets() to dispatch_app;
