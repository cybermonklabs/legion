-- replaces: 20261230080000_search_items_unwritten.up.sql sha256:1af389aec8c233972fba23dc157218eba0856b0cb5f36d4164937b49ddf2d45a
-- That first text wrote the indexes out itself. A database that ran it has them written out already,
-- and its search_items_moved stands where it started, so nothing there needs clearing.
--
-- Rows whose text a bm25 index of search_items may still hold in its memory. pg_textsearch 1.5.1
-- scores such a row by its exact length and a written one by its rounded length, so the one keyword
-- list scores these rows by their text. A save notes its rows in its own transaction. The notes come
-- from triggers, so a server of an earlier release writes them too. An update that leaves every row on
-- its page and every indexed column as it is puts nothing into an index, and is not noted. A key fill
-- that moves rows leaves no note and moves a sequence on. A job of the worker writes the indexes out,
-- at once where the sequence moved, and then clears the notes.
--
-- create trigger waits for the open writes of search_items, and each later write waits behind it. They
-- are those of the search worker, and a person's change of the project of an ask or a comment, of the
-- project, the owner or the parties of a document, or of those and the addressees of a message. So
-- after half a second this gives up, and the runner tries it again.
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

-- A row saved before this has no note, and an index can still hold it in its memory. So this moves the
-- sequence on, and the first pass of each later worker process writes the indexes out. A write-out here
-- would wait, index after index, for the searches that read it, with each write of
-- search_items waiting behind it, and lock_timeout ends no such wait.
select nextval('public.search_items_moved');
