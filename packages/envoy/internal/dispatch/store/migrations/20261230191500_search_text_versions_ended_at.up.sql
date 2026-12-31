-- 20261230191500_search_text_versions_ended_at.up.sql
--
-- ended_at is when a version of search_text_versions stopped holding: the earliest start among the versions of the same
-- item with a higher event_seq, and infinity while there is none. A version holds at a time where started_at <= time and
-- ended_at > time, so a search at a past time reads that from the row and looks up no other version. The earliest start
-- counts, not the next one, because an item's versions can start out of the order of their event_seq.
--
-- The trigger keeps the ends of an item right as versions are inserted, those of the release before too, which does not name
-- the column. A new version's end follows from the version right above it. Below it, an end changes only where it is later
-- than the new start. Ends never fall as event_seq rises, so the walk down stops at the first version that ended by then: an
-- ordinary insert writes one row, however many versions the item has.
--
-- The versions stored before this migration all read infinity. The keyword fill computes their ends from the starts, from
-- the newest version of an item to the oldest (textversions.endsPass), so the ends written so far are always those of the
-- item's newest versions. The walk stops at an infinity that has a later version above it, because that one is still to be
-- written. Without that stop the first insert for an item would write every version of it.
-- An insert of a version that is stored already (on conflict do nothing) changes no end.
--
-- Two inserts for one item at the same time do not see each other's rows and could leave a wrong end. Only the keyword fill
-- inserts, in a transaction that holds the row of search_text_versions_fill for update, and so do the batches of the first
-- write. The other writers change a version's text and words, never its start or its event_seq, so they leave each end right.
--
-- The trigger's settings keep it on an index: a session's first inserts can run on an empty table, and a plan made there
-- would read the whole table later. Its update names the start too, which never changes, because a plan may take
-- search_text_versions_item_start for it. Without the start that index finds every version of the item.
--
-- The fill factor leaves room in a page for the row whose end is written. An update that finds no room in its page moves the
-- row, and then writes all the row's words into search_text_versions_search again.
--
-- ends_written is whether every row has its end. It is false for the row that this migration finds, until those batches have
-- passed over every version, and true for a row written later: the fill writes a new row only with an emptied table, whose
-- versions the trigger ends. While it is false a search looks up the later version (store.TextVersions).
--
-- Both added columns have a constant default, so no stored row is written. The release before reads and writes the tables as
-- they were, and an image rollback needs no statement.
set local lock_timeout = '500ms';
lock table public.search_text_versions_fill, public.search_text_versions in access exclusive mode nowait;

alter table public.search_text_versions add column ended_at timestamptz not null default 'infinity';
alter table public.search_text_versions set (fillfactor = 85);
alter table public.search_text_versions_fill add column ends_written boolean not null default false;
alter table public.search_text_versions_fill alter column ends_written set default true;

create function public.search_text_versions_inserted() returns trigger
language plpgsql
set enable_seqscan = off
set enable_bitmapscan = off
set enable_sort = off
set search_path = pg_catalog
as $$
declare
  later record;
  earlier record;
  newest boolean;
begin
  select v.event_seq, v.started_at, v.ended_at into later
    from public.search_text_versions v
   where v.kind = new.kind and v.id = new.id and v.event_seq >= new.event_seq
   order by v.event_seq
   limit 1;
  newest := not found;
  if later.event_seq = new.event_seq then
    return new;
  end if;
  new.ended_at := case when newest then 'infinity' else least(later.started_at, later.ended_at) end;
  for earlier in
    select v.event_seq, v.started_at, v.ended_at
      from public.search_text_versions v
     where v.kind = new.kind and v.id = new.id and v.event_seq < new.event_seq
     order by v.event_seq desc
  loop
    exit when earlier.ended_at <= new.started_at or (earlier.ended_at = 'infinity' and not newest);
    update public.search_text_versions v set ended_at = new.started_at
     where v.kind = new.kind and v.id = new.id and v.event_seq = earlier.event_seq and v.started_at = earlier.started_at;
    newest := false;
  end loop;
  return new;
end
$$;

create trigger search_text_versions_inserted
  before insert on public.search_text_versions
  for each row execute function public.search_text_versions_inserted();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ended_at) on public.search_text_versions to dispatch_reader;
    grant select (ends_written) on public.search_text_versions_fill to dispatch_reader;
  end if;
end
$$;
