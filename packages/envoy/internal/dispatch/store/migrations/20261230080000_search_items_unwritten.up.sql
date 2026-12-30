-- Rows whose text a bm25 index of search_items may still hold in its memory. pg_textsearch 1.5.1
-- scores such a row by its exact length and a written one by its rounded length, so the one keyword
-- list scores these rows by their text. A save notes its rows in its own transaction. The notes come
-- from triggers, so a server of an earlier release writes them too. The job "search index compaction"
-- writes the indexes out and then clears the notes.
create table public.search_items_unwritten (
  kind text not null,
  id text not null,
  written xid8 not null,
  primary key (kind, id)
);

create function public.note_search_items_unwritten() returns trigger language plpgsql
set search_path = pg_catalog, public as $$
begin
  -- Without the extension no worker writes an index out, and nobody would empty the table.
  if not exists (select from pg_extension where extname = 'pg_textsearch') then
    return null;
  end if;
  insert into public.search_items_unwritten (kind, id, written)
  select s.kind, s.id, pg_current_xact_id() from saved s
  on conflict (kind, id) do update set written = excluded.written;
  return null;
end
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, id, written) on public.search_items_unwritten to dispatch_reader;
  end if;
end
$$;

create trigger search_items_unwritten_insert after insert on public.search_items
  referencing new table as saved for each statement execute function public.note_search_items_unwritten();
create trigger search_items_unwritten_update after update on public.search_items
  referencing new table as saved for each statement execute function public.note_search_items_unwritten();

-- The triggers hold back every other save until this commits, so no row stays in a memory without a
-- note. Only the search items worker saves here, so no write of a person or an agent waits.
do $$
declare
  one record;
begin
  for one in
    select format('%I.%I', n.nspname, c.relname) as name
      from pg_index i
      join pg_class c on c.oid = i.indexrelid
      join pg_namespace n on n.oid = c.relnamespace
      join pg_am a on a.oid = c.relam
     where i.indrelid = 'public.search_items'::regclass and a.amname = 'bm25' and i.indisready and i.indislive
  loop
    execute 'select bm25_spill_index($1)' using one.name;
  end loop;
end
$$;
