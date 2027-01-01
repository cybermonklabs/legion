-- Run by hand after 20270101120001's down file, once no process serves a build that calls document_version_words.
create or replace function public.artifact_versions_search() returns trigger
language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := search_vector('', search_document_text(new.markdown));
  return new;
end $$;

create or replace function public.artifact_versions_document_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into document_search (artifact_id, number, created_at, search)
  values (new.artifact_id, new.number, new.created_at, new.search)
  on conflict (artifact_id) do update
     set number = excluded.number, created_at = excluded.created_at, search = excluded.search
   where excluded.number >= document_search.number;
  return null;
end;
$$;

create or replace function public.document_search_items_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
  else
    insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  end if;
  return null;
end $$;

drop function public.document_version_words_may_wait();
drop function public.document_version_words(text);
