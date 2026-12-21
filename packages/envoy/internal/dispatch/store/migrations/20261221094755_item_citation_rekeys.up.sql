create function public.dispatch_item_citation_matches(kind text, item text, asks text[], comments text[]) returns boolean
language sql immutable parallel safe
as $$
  select case
    when $1 in ('ask', 'ask_block', 'ask_part') then split_part($2, '#', 1) = any($3)
    when $1 in ('comment', 'comment_block') then split_part($2, '#', 1) = any($4)
    else false end
$$;

create or replace function public.dispatch_reread_document_citations(address text, document uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  ask_ids text[];
  comment_ids text[];
begin
  update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.to_kind in ('artifact', 'document') and b.to_id in (address, document::text)
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
  update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.to_kind in ('block', 'document_block') and split_part(b.to_id, '#', 1) = address
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
  update public.write_suggestions w set target_project_key = public.dispatch_project_of_item(w.suggested_kind, w.suggested_id)
  where w.suggested_kind in ('artifact', 'document') and w.suggested_id in (address, document::text)
    and w.target_project_key is distinct from public.dispatch_project_of_item(w.suggested_kind, w.suggested_id);

  select array_agg(id::text) into ask_ids from public.asks where artifact_id = document and issue_key is null;
  select array_agg(id::text) into comment_ids from public.comments where artifact_id = document and issue_key is null;
  if ask_ids is not null or comment_ids is not null then
    update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
    where b.to_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and public.dispatch_item_citation_matches(b.to_kind, b.to_id, ask_ids, comment_ids)
      and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
    update public.write_suggestions w
    set target_project_key = public.dispatch_project_of_item(w.suggested_kind, w.suggested_id)
    where w.suggested_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and public.dispatch_item_citation_matches(w.suggested_kind, w.suggested_id, ask_ids, comment_ids)
      and w.target_project_key is distinct from public.dispatch_project_of_item(w.suggested_kind, w.suggested_id);
    update public.write_suggestions w
    set project_key = public.dispatch_project_of_suggestion_source(w.source_issue_key, w.source_artifact_id, w.source_ask_id)
    where w.source_ask_id in (select id from public.asks where artifact_id = document and issue_key is null)
      and w.project_key is distinct from public.dispatch_project_of_suggestion_source(w.source_issue_key, w.source_artifact_id, w.source_ask_id);
  end if;

  update public.comment_block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where (((b.to_kind in ('artifact', 'document') and b.to_id in (address, document::text))
    or (b.to_kind in ('block', 'document_block') and split_part(b.to_id, '#', 1) = address))
    or b.to_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and public.dispatch_item_citation_matches(b.to_kind, b.to_id, ask_ids, comment_ids))
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
  update public.ask_block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where (((b.to_kind in ('artifact', 'document') and b.to_id in (address, document::text))
    or (b.to_kind in ('block', 'document_block') and split_part(b.to_id, '#', 1) = address))
    or b.to_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and public.dispatch_item_citation_matches(b.to_kind, b.to_id, ask_ids, comment_ids))
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
end $$;

create or replace function public.dispatch_reread_issue_citations() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_lock_item_names(array['issue'], array[new.key]);
  update public.block_refs b set target_project_key = new.project_key
  where b.to_kind = 'issue' and b.to_id = new.key and b.target_project_key is distinct from new.project_key;
  update public.write_suggestions w set target_project_key = new.project_key
  where w.suggested_kind = 'issue' and w.suggested_id = new.key and w.target_project_key is distinct from new.project_key;
  update public.comment_block_refs b set target_project_key = new.project_key
  where b.to_kind = 'issue' and b.to_id = new.key and b.target_project_key is distinct from new.project_key;
  update public.ask_block_refs b set target_project_key = new.project_key
  where b.to_kind = 'issue' and b.to_id = new.key and b.target_project_key is distinct from new.project_key;
  return null;
end $$;

create or replace function public.dispatch_rekey_issue_block_ref_targets() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.target_project_key = old.project_key and public.dispatch_project_of_item(b.to_kind, b.to_id) is distinct from old.project_key;
  update public.comment_block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.target_project_key = old.project_key and public.dispatch_project_of_item(b.to_kind, b.to_id) is distinct from old.project_key;
  update public.ask_block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.target_project_key = old.project_key and public.dispatch_project_of_item(b.to_kind, b.to_id) is distinct from old.project_key;
  return null;
end $$;

create or replace function public.dispatch_reread_project_citations() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_lock_item_names(array['project'], array[new.key]);
  update public.block_refs b set target_project_key = new.key
  where b.to_kind = 'component' and split_part(b.to_id, '/', 1) = new.key and b.target_project_key is distinct from new.key;
  update public.comment_block_refs b set target_project_key = new.key
  where b.to_kind = 'component' and split_part(b.to_id, '/', 1) = new.key and b.target_project_key is distinct from new.key;
  update public.ask_block_refs b set target_project_key = new.key
  where b.to_kind = 'component' and split_part(b.to_id, '/', 1) = new.key and b.target_project_key is distinct from new.key;
  return null;
end $$;
