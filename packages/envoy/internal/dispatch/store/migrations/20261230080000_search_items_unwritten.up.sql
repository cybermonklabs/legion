-- Rows whose text a bm25 index of search_items may still hold in its memory. pg_textsearch 1.5.1
-- scores such a row by its exact length and a written one by its rounded length, so the one keyword
-- list scores these rows by their text. A save notes its rows in its own transaction. The notes come
-- from triggers, so a server of an earlier release writes them too. An update that leaves every row on
-- its page and every indexed column as it is puts nothing into an index, and is not noted. A key fill
-- that moves rows leaves no note and moves a sequence on. The job "search index compaction" writes the
-- indexes out, at once where the sequence moved, and then clears the notes.
--
-- create trigger waits for the open saves of search_items, and each later save waits behind it. A
-- person's change of the owner or the project of a document, an ask, a comment or a message can save
-- its search row too. So after half a second this gives up, and the runner tries it again.
set local lock_timeout = '500ms';

create table public.search_items_unwritten (
  kind text not null,
  id text not null,
  written xid8 not null,
  primary key (kind, id)
);

create sequence public.search_items_moved;

-- It runs as its owner: a login that may save search_items need hold no right on the notes, as the login
-- of a server of an earlier release does not, whose saves would otherwise fail from here on.
create function public.note_search_items_unwritten() returns trigger language plpgsql
security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  updated bigint;
begin
  -- Without the extension no worker writes an index out, and nobody would empty the table.
  if not exists (select from pg_extension where extname = 'pg_textsearch') then
    return null;
  end if;
  -- PostgreSQL counts the updates of a session, and apart those that gave no index an entry. The counts
  -- can hold earlier transactions of the session, which only adds notes. With track_counts off an
  -- update is not counted, so the equal counts of earlier updates would hide it.
  if tg_op = 'UPDATE' then
    updated := pg_stat_get_xact_tuples_updated(tg_relid);
    if current_setting('track_counts')::boolean and updated >= (select count(*) from saved)
       and updated = pg_stat_get_xact_tuples_hot_updated(tg_relid) then
      return null;
    end if;
    -- Before each commit a key fill checks that it wrote no table but its own, and so does that of an
    -- earlier release, which a note would stop for good. That check does not count a sequence.
    if current_setting('dispatch.key_fill', true) <> '' then
      perform nextval('public.search_items_moved');
      return null;
    end if;
  end if;
  insert into public.search_items_unwritten (kind, id, written)
  select s.kind, s.id, pg_current_xact_id() from saved s
  on conflict (kind, id) do update set written = excluded.written;
  return null;
end
$$;
revoke execute on function public.note_search_items_unwritten() from public;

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
-- note. By its default a bm25 index ends a write-out with a join of its segments, which can take more
-- than a minute. So an index that joins gets the option 'manual' for its write-out, and then its own
-- option back. The change of an option stops no save and no search.
do $$
declare
  one record;
begin
  for one in
    select format('%I.%I', n.nspname, c.relname) as name, o.option_value as compaction,
           coalesce(lower(o.option_value), 'inline') = 'inline' as joins
      from pg_index i
      join pg_class c on c.oid = i.indexrelid
      join pg_namespace n on n.oid = c.relnamespace
      join pg_am a on a.oid = c.relam
      left join lateral pg_options_to_table(c.reloptions) o on o.option_name = 'compaction'
     where i.indrelid = 'public.search_items'::regclass and a.amname = 'bm25' and i.indisready and i.indislive
  loop
    if one.joins then
      execute format('alter index %s set (compaction = manual)', one.name);
    end if;
    execute 'select bm25_spill_index($1)' using one.name;
    if one.joins and one.compaction is null then
      execute format('alter index %s reset (compaction)', one.name);
    elsif one.joins then
      execute format('alter index %s set (compaction = %L)', one.name, one.compaction);
    end if;
  end loop;
end
$$;
