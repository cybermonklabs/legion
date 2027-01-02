-- 20270102110000_search_text_versions_without_body.up.sql — search_text_versions keeps no words.
--
-- A search at a past time takes the words of a row from its event, its comment, or the edition that kept them
-- (store.TextVersionWords), and no program reads the column. The table keeps the vector that finds the row, which none of
-- those places has.
--
-- The functions that write a row keep their names and arguments, so a server that still passes the words to them goes on
-- writing. They leave p_words alone: the caller needs the words for the vector, and has them at hand.
--
-- Each batch that writes rows through them first holds the row of search_text_versions_fill. This file takes that row
-- before it asks for the table, so no batch is between its first and its last call of a function when the column goes, and
-- a batch that comes later calls the new one. A save never asks for that row. It changes only the keys that say who may
-- read a row, and waits for the table while this file holds it or asks for it.
--
-- The drop writes no row, so it gives no disk back. A row loses its words when it is written anew. pg_repack writes all
-- of them anew beside the running server, and only after it does the table take less room.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the column.
set local lock_timeout = '500ms';
select from public.search_text_versions_fill where id = 1 for update;
lock table public.search_text_versions in access exclusive mode;

create or replace function public.search_text_version_add(
  p_kind text, p_id text, p_issue_key text, p_project_key text, p_event_id bigint, p_event_seq integer, p_started_at timestamptz,
  p_words text, p_body_from text, p_spec_artifact_id uuid, p_spec_version integer, p_search tsvector, again boolean) returns boolean
language plpgsql
set search_path = pg_catalog
as $$
begin
  if again and exists (select from public.search_text_versions v where v.kind = p_kind and v.id = p_id and v.event_seq = p_event_seq) then
    return false;
  end if;
  insert into public.search_text_versions
         (kind, id, issue_key, project_key, event_id, event_seq, started_at, body_from, spec_artifact_id, spec_version, search)
  values (p_kind, p_id, p_issue_key, p_project_key, p_event_id, p_event_seq, p_started_at, p_body_from, p_spec_artifact_id,
          p_spec_version, p_search);
  return true;
end
$$;

create or replace function public.search_text_version_rewrite(
  p_kind text, p_id text, p_event_seq integer, p_words text, p_body_from text, p_search tsvector) returns boolean
language plpgsql
set search_path = pg_catalog
as $$
begin
  update public.search_text_versions v set body_from = p_body_from, search = p_search
   where v.kind = p_kind and v.id = p_id and v.event_seq = p_event_seq;
  return found;
end
$$;

alter table public.search_text_versions
  -- The release with 20270102100000_search_text_version_writes stopped using search_text_versions.body.
  -- squawk-ignore ban-drop-column
  drop column body;
