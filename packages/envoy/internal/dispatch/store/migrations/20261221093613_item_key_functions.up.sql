create function public.dispatch_item_owner(item_issue text, item_artifact uuid,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select i.project_key, null::text, null::text[]
  from public.issues i where i.key = $1
  union all
  select k.project_key, k.owner, k.parties
  from (select $2 as id) d left join public.artifacts a using (id)
  cross join lateral public.dispatch_document_owner(a.project_key, a.session_id) k
  where $1 is null and $2 is not null
$$;
revoke execute on function public.dispatch_item_owner(text, uuid) from public;
grant execute on function public.dispatch_item_owner(text, uuid) to dispatch_app;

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
begin
  perform public.dispatch_share_item_owner(new.issue_key, new.artifact_id);
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_item_owner(new.issue_key, new.artifact_id) k;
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
  cross join lateral public.dispatch_item_owner(c.issue_key, c.artifact_id) k where c.id = $1
$$;
revoke execute on function public.dispatch_comment_owner(uuid) from public;
grant execute on function public.dispatch_comment_owner(uuid) to dispatch_app;

create function public.dispatch_ask_owner(ask uuid,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select k.project_key, k.owner, k.parties from public.asks a
  cross join lateral public.dispatch_item_owner(a.issue_key, a.artifact_id) k where a.id = $1
$$;
revoke execute on function public.dispatch_ask_owner(uuid) from public;
grant execute on function public.dispatch_ask_owner(uuid) to dispatch_app;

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
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_ask_owner(new.ask_id) k;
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
  else
    perform public.dispatch_share_item_owner(null, new.artifact_id);
  end if;
  select k.project_key, k.owner, k.parties into new.project, new.owner, new.parties
  from public.dispatch_definition_owner(new.ask_id, new.artifact_id) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_definition() from public;
grant execute on function public.dispatch_keys_of_definition() to dispatch_app;
