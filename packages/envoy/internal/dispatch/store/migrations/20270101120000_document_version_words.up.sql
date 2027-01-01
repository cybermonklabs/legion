-- A document version can stand without its search words until a background step has made them.
--
-- document_version_words alone says how the text of a version becomes its search words. The trigger of a save, the
-- background step (Store.FillVersionWords) and the search at a past time call it, so a version has the same words
-- whoever makes them.
--
-- A save still makes the words of its version, and this file changes no stored row and no answer. A later release
-- stores a version without them. For that release:
--
-- - The step writes the words of a version into artifact_versions.search, and those of a document's newest version also
--   into document_search.search. artifact_versions_document_search leaves the second write to the step: the trigger
--   would hold the document's row of document_search, which the document's next save needs, while the step still works.
-- - document_search_items_queue does not queue a document again when its missing words come in. The save that stored the
--   version queued it, and the item of the present search is made from the text. A save without words still queues its
--   document, also right after another one.
-- - document_search_term_queue queues the document for both writes, because the word counts are made from the words.
--
-- document_version_words_may_wait is whether one more save may leave its words to the step: less than 3 MB of text waits,
-- and no text waits longer than 5 seconds. A search at a past time makes the words of every version that waits, so this
-- bounds what such a search costs, also where the step has stopped. It runs as its owner, because a row policy hides
-- versions from the writer, and it tells nothing but the yes or no. Besides the owner only the role of a request may run
-- it, because the trigger of a save runs with the rights of the writer. No save asks it yet.
--
-- The file only makes and replaces functions and sets who may run one, so it locks no table. A server of the release
-- before finds each version with its words, as it stores them itself.
create function public.document_version_words(p_text text) returns tsvector
language sql immutable strict as $$
  select public.search_vector('', public.search_document_text(p_text))
$$;

create function public.document_version_words_may_wait() returns boolean
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select coalesce(sum(octet_length(v.markdown)), 0) < 3 * 1024 * 1024
         and coalesce(min(v.created_at) > statement_timestamp() - interval '5 seconds', true)
    from public.artifact_versions v
   where v.search is null and v.mime is null
$$;
revoke execute on function public.document_version_words_may_wait() from public;
grant execute on function public.document_version_words_may_wait() to dispatch_app;

create or replace function public.artifact_versions_search() returns trigger
language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := public.document_version_words(new.markdown);
  return new;
end $$;

create or replace function public.artifact_versions_document_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and old.search is null and new.search is not null
     and new.markdown is not distinct from old.markdown then
    return null;
  end if;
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
    return null;
  end if;
  if tg_op = 'UPDATE' and old.search is null and new.search is not null
     and (new.artifact_id, new.number, new.created_at) = (old.artifact_id, old.number, old.created_at) then
    return null;
  end if;
  insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  return null;
end $$;
