-- The older issue, component and document triggers keep their own citation families. The same
-- canonical names and placement locks order those writes against this new referencing table.
create function public.dispatch_reread_message_block_targets() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  old_address text;
  new_address text;
  document uuid;
  placed record;
begin
  if tg_table_name = 'issues' then
    perform public.dispatch_lock_item_names(array['issue'], array[new.key]);
    update public.message_block_refs b set target_project_key = new.project_key
    where b.to_kind = 'issue' and b.to_id = new.key and b.target_project_key is distinct from new.project_key;
  elsif tg_table_name = 'projects' then
    perform public.dispatch_lock_item_names(array['project'], array[new.key]);
    update public.message_block_refs b set target_project_key = new.key
    where b.to_kind = 'component' and split_part(b.to_id, '/', 1) = new.key and b.target_project_key is distinct from new.key;
  elsif tg_table_name = 'agent_sessions' then
    -- The placement already holds the exclusive session lock that readers of each target take.
    for placed in select a.id, a.ref_key from public.artifacts a where a.session_id = new.id loop
      perform public.dispatch_reread_message_document_targets(placed.ref_key, placed.ref_key, placed.id);
    end loop;
  else
    if tg_op <> 'INSERT' then old_address := old.ref_key; document := old.id; end if;
    if tg_op <> 'DELETE' then new_address := new.ref_key; document := new.id; end if;
    perform public.dispatch_lock_item_names(array['document', 'document', 'document'], array[old_address, new_address, document::text]);
    perform public.dispatch_reread_message_document_targets(old_address, new_address, document);
  end if;
  return null;
end $$;
revoke execute on function public.dispatch_reread_message_block_targets() from public;
grant execute on function public.dispatch_reread_message_block_targets() to dispatch_app;

create function public.dispatch_reread_message_document_targets(old_address text, new_address text, document uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  ask_ids text[];
  comment_ids text[];
begin
  select array_agg(id::text) into ask_ids from public.asks where artifact_id = document and issue_key is null;
  select array_agg(id::text) into comment_ids from public.comments where artifact_id = document and issue_key is null;
  update public.message_block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where ((b.to_kind in ('artifact', 'document') and b.to_id in (old_address, new_address, document::text))
    or (b.to_kind in ('block', 'document_block') and split_part(b.to_id, '#', 1) in (old_address, new_address))
    or (b.to_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and public.dispatch_item_citation_matches(b.to_kind, b.to_id, ask_ids, comment_ids)))
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
end $$;
revoke execute on function public.dispatch_reread_message_document_targets(text, text, uuid) from public;
grant execute on function public.dispatch_reread_message_document_targets(text, text, uuid) to dispatch_app;

create trigger issues_reread_message_block_targets after insert or update of project_key on public.issues
  for each row execute function public.dispatch_reread_message_block_targets();
create trigger projects_reread_message_block_targets after insert on public.projects
  for each row execute function public.dispatch_reread_message_block_targets();
create trigger artifacts_reread_message_block_targets after insert or update of issue_key, project_key, slug, session_id or delete on public.artifacts
  for each row execute function public.dispatch_reread_message_block_targets();
-- Keep this placement arm dark alongside the session-message re-key triggers.
-- The document changes above do not fire on a conversation file's subject-key update.

create function public.dispatch_lock_issue_message_tables() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  lock table public.messages, public.kept_delivery_expiries, public.post_body_history in row exclusive mode;
  return null;
end $$;
revoke execute on function public.dispatch_lock_issue_message_tables() from public;
grant execute on function public.dispatch_lock_issue_message_tables() to dispatch_app;
create trigger issues_move_lock_order_messages before update of project_key on public.issues
  for each statement execute function public.dispatch_lock_issue_message_tables();
