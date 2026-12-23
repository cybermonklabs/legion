create function public.dispatch_item_owner(item_issue text, item_artifact uuid,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select i.project_key, null::text, null::text[]
  from public.issues i where i.key = $1
  union all
  select k.project_key, k.owner, k.parties
  from (select $2 as id) d left join public.artifacts a using (id)
  cross join lateral public.dispatch_document_owner(a.project_key, a.session_id, a.parties) k
  where $1 is null and $2 is not null
$$;
revoke execute on function public.dispatch_item_owner(text, uuid) from public;
grant execute on function public.dispatch_item_owner(text, uuid) to dispatch_app;

-- Keep the documented document parties and the row's named parties separate. In particular an
-- actor of kind session names a session, not any person who tied to it before or after the write.
create function public.dispatch_item_parties(base text[], author jsonb, people text[]) returns text[]
language sql immutable parallel safe
as $$
  select case when cardinality(extra) = 0 then $1 else coalesce($1, '{}'::text[]) || extra end
  from (
    select array(
      select party from (
        select case $2->>'kind'
          when 'session' then 'session:' || nullif($2->>'id', '')
          when 'user' then 'person:' || nullif(public.user_threads_login($2->>'id'), '')
        end as party
        union
        select 'person:' || nullif(public.user_threads_login(person), '') from unnest($3) person
      ) named
      where party is not null and not (party = any(coalesce($1, '{}'::text[])))
      order by party collate "C") as extra
  ) added
$$;

create function public.dispatch_post_owner(item_issue text, item_artifact uuid, author jsonb, people text[],
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select k.project_key, k.owner, public.dispatch_item_parties(k.parties, $3, $4)
  from public.dispatch_item_owner($1, $2) k
$$;
revoke execute on function public.dispatch_post_owner(text, uuid, jsonb, text[]) from public;
grant execute on function public.dispatch_post_owner(text, uuid, jsonb, text[]) to dispatch_app;

create function public.dispatch_share_item_owner(item_issue text, item_artifact uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if item_issue is not null then
    perform 1 from public.issues i where i.key = item_issue for key share;
  elsif item_artifact is not null then
    perform public.dispatch_share_session_key(a.project_key, a.session_id)
    from public.artifacts a where a.id = item_artifact;
    perform 1 from public.artifacts a where a.id = item_artifact for key share;
  end if;
end $$;
revoke execute on function public.dispatch_share_item_owner(text, uuid) from public;
grant execute on function public.dispatch_share_item_owner(text, uuid) to dispatch_app;

create function public.dispatch_keys_from_issue_or_artifact() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  people text[];
begin
  -- An old writer changing an answer already holds its post row. Do not wait behind a
  -- placement holding the session lock and waiting to update that same row.
  if tg_op = 'INSERT' or (old.issue_key, old.artifact_id) is distinct from (new.issue_key, new.artifact_id) then
    perform public.dispatch_share_item_owner(new.issue_key, new.artifact_id);
  end if;
  if tg_table_name = 'asks' then
    people := array[new.asked_of, new.answer->>'user'];
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_post_owner(new.issue_key, new.artifact_id, new.author, people) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_issue_or_artifact() from public;
grant execute on function public.dispatch_keys_from_issue_or_artifact() to dispatch_app;

create function public.dispatch_keys_from_item_bookkeeping() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  -- A trigger nested under a post write already holds that post. Its placement re-keys the
  -- post before this bookkeeping row, so the nested trigger must not wait on placement.
  if pg_trigger_depth() = 1 then
    perform public.dispatch_share_session_key(a.project_key, a.session_id)
    from public.artifacts a where new.issue_key is null and a.id = new.artifact_id;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_item_owner(new.issue_key, new.artifact_id) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_item_bookkeeping() from public;
grant execute on function public.dispatch_keys_from_item_bookkeeping() to dispatch_app;

create function public.dispatch_comment_owner(comment uuid,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select k.project_key, k.owner, k.parties from public.comments c
  cross join lateral public.dispatch_post_owner(c.issue_key, c.artifact_id, c.author, null) k
  where c.id = $1
$$;
revoke execute on function public.dispatch_comment_owner(uuid) from public;
grant execute on function public.dispatch_comment_owner(uuid) to dispatch_app;

create function public.dispatch_ask_owner(ask uuid,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select k.project_key, k.owner, k.parties from public.asks a
  cross join lateral public.dispatch_post_owner(a.issue_key, a.artifact_id, a.author, array[a.asked_of, a.answer->>'user']) k
  where a.id = $1
$$;
revoke execute on function public.dispatch_ask_owner(uuid) from public;
grant execute on function public.dispatch_ask_owner(uuid) to dispatch_app;

-- A mark names one answer event, not the latest answer on the ask. A missing event or a
-- settlement by a different actor is not proof of its historical writer.
create function public.dispatch_agreement_owner(ask uuid, answer_event bigint, login text,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select k.* from public.asks a
  left join public.events e on e.id = $2 and e.type = 'ask.answered' and e.payload->>'id' = a.id::text
    and e.actor->>'kind' = 'user' and e.actor->>'id' = e.payload->'answer'->>'user'
  cross join lateral public.dispatch_post_owner(a.issue_key, a.artifact_id, a.author,
    array[a.asked_of, e.actor->>'id', $3]) k
  where a.id = $1
$$;
revoke execute on function public.dispatch_agreement_owner(uuid, bigint, text) from public;
grant execute on function public.dispatch_agreement_owner(uuid, bigint, text) to dispatch_app;

create function public.dispatch_definition_owner(ask uuid, artifact uuid,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select k.* from public.dispatch_ask_owner($1) k where $1 is not null
  union all
  select k.* from public.dispatch_item_owner(null, $2) k where $1 is null
$$;
revoke execute on function public.dispatch_definition_owner(uuid, uuid) from public;
grant execute on function public.dispatch_definition_owner(uuid, uuid) to dispatch_app;

create function public.dispatch_keys_from_comment() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if tg_table_name = 'comment_block_refs' then
    perform public.dispatch_share_item_targets(array['comment', new.to_kind], array[new.comment_id::text, new.to_id]);
  end if;
  -- The block-state enqueue in an old writer's edit holds the comment row before this
  -- trigger fires. Placement waits on that row before re-keying the block state.
  if tg_table_name <> 'comment_block_state' or pg_trigger_depth() = 1 then
    perform public.dispatch_share_item_owner(c.issue_key, c.artifact_id)
    from public.comments c where c.id = new.comment_id;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_comment_owner(new.comment_id) k;
  if tg_table_name = 'comment_block_refs' then
    new.target_project_key := public.dispatch_project_of_item(new.to_kind, new.to_id);
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_comment() from public;
grant execute on function public.dispatch_keys_from_comment() to dispatch_app;

create function public.dispatch_keys_from_ask() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if tg_table_name = 'ask_block_refs' then
    perform public.dispatch_share_item_targets(array['ask', new.to_kind], array[new.ask_id::text, new.to_id]);
  end if;
  if tg_table_name <> 'ask_block_state' or pg_trigger_depth() = 1 then
    perform public.dispatch_share_item_owner(a.issue_key, a.artifact_id)
    from public.asks a where a.id = new.ask_id;
  end if;
  -- Take the ask after its owner locks, in the same order as placement. Do not copy
  -- the old addressee or answer beside an uncommitted update that is refreshing children.
  perform 1 from public.asks a where a.id = new.ask_id for share;
  if tg_table_name = 'answer_agreements' then
    select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
    from public.dispatch_agreement_owner(new.ask_id, new.answer_event_id, new.login) k;
  else
    select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
    from public.dispatch_ask_owner(new.ask_id) k;
  end if;
  if tg_table_name = 'ask_block_refs' then
    new.target_project_key := public.dispatch_project_of_item(new.to_kind, new.to_id);
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_ask() from public;
grant execute on function public.dispatch_keys_from_ask() to dispatch_app;

create function public.dispatch_keys_of_definition() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if new.ask_id is not null then
    perform public.dispatch_share_item_owner(a.issue_key, a.artifact_id)
    from public.asks a where a.id = new.ask_id;
    -- Match the other ask children: lock the ask after its owner. The foreign key's
    -- KEY SHARE does not conflict with a handoff. If we wait, the separate key read
    -- below sees the committed handoff; if the handoff waits, its rekey sees this row.
    perform 1 from public.asks a where a.id = new.ask_id for share;
  else
    perform public.dispatch_share_item_owner(null, new.artifact_id);
  end if;
  select k.project_key, k.owner, k.parties into new.project, new.owner, new.parties
  from public.dispatch_definition_owner(new.ask_id, new.artifact_id) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_definition() from public;
grant execute on function public.dispatch_keys_of_definition() to dispatch_app;
