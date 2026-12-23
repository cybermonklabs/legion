create function public.dispatch_search_term_queue_owner(source_kind text, source_issue text, source_artifact uuid, source_item uuid,
  out project_key text, out owner text, out parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if source_issue is not null then
    select i.project_key into project_key from public.issues i where i.key = source_issue;
  elsif source_artifact is not null then
    select k.project_key, k.owner, k.parties into project_key, owner, parties
    from public.artifacts a cross join lateral public.dispatch_document_owner(a.project_key, a.session_id, a.parties) k
    where a.id = source_artifact;
  elsif source_kind = 'message' then
    select k.project_key, k.owner, k.parties into project_key, owner, parties
    from public.messages m cross join lateral public.dispatch_subject_of_message(m.issue_key, m.author, m.target, m.in_reply_to) k
    where m.id = source_item;
  end if;
end $$;
revoke execute on function public.dispatch_search_term_queue_owner(text, text, uuid, uuid) from public;
grant execute on function public.dispatch_search_term_queue_owner(text, text, uuid, uuid) to dispatch_app;

create function public.dispatch_keys_of_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  -- An enqueue triggered by a post or document edit already holds the source row. Taking
  -- its session lock here would deadlock with placement, which re-keys the source, then
  -- the queue. A direct write of a queue row has no source lock and must take its own.
  if pg_trigger_depth() = 1 then
    if new.issue_key is not null then
      perform 1 from public.issues i where i.key = new.issue_key for key share;
    elsif new.artifact_id is not null then
      perform public.dispatch_share_session_key(a.project_key, a.session_id)
      from public.artifacts a where a.id = new.artifact_id;
      perform 1 from public.artifacts a where a.id = new.artifact_id for key share;
    end if;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_search_term_queue_owner(new.kind, new.issue_key, new.artifact_id, new.item_id) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_search_term_queue() from public;
grant execute on function public.dispatch_keys_of_search_term_queue() to dispatch_app;
