-- 20261230191500_search_text_versions_ended_at.up.sql
--
-- ended_at is when a version of search_text_versions stopped holding: the earliest start among the versions of the same
-- item with a higher event_seq, and infinity while there is none. A version holds at a time where started_at <= time and
-- ended_at > time, so a search at a past time reads that from the row and looks up no other version. The earliest start
-- counts, not the next one, because an item's versions can start out of the order of their event_seq.
--
-- search_text_versions_end writes the ends of every version of the items it is given, and answers how many rows it changed.
-- It writes only a row whose end is wrong, so it can run again over the same items. Its settings keep it on the primary key:
-- a session's first calls can run on an empty table, and a plan made there would read the whole table later.
--
-- The trigger calls it for the items of each insert, so an insert of the release before, which does not name the column, has
-- its ends too. Two inserts for one item at the same time do not see each other's rows and would both leave their version
-- open. Only the keyword fill inserts, in a transaction that holds the row of search_text_versions_fill for update, and so
-- do the batches that write the ends of the versions stored before this migration (textversions.endsPass). The other
-- writers change a version's text and words, never its start or its event_seq, so they leave each end right.
--
-- The fill factor leaves room in a page for the row whose end is written. An update that finds no room in its page moves the
-- row, and then writes all the row's words into search_text_versions_search again.
--
-- ends_written is whether every row has its end. It is false for the row that this migration finds, until those batches have
-- passed over every item, and true for a row written later: the fill writes a new row only with an emptied table, whose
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

create function public.search_text_versions_end(item_kinds text[], item_ids text[]) returns bigint
language sql volatile
set enable_seqscan = off
set enable_hashjoin = off
set enable_mergejoin = off
set search_path = pg_catalog
as $$
  with ends as materialized (
    select v.kind, v.id, v.event_seq,
           coalesce(min(v.started_at) over (partition by v.kind, v.id order by v.event_seq
                                            rows between 1 following and unbounded following), 'infinity') as ended_at
      from (select distinct * from unnest(item_kinds, item_ids) as asked (kind, id)) item
      join public.search_text_versions v on v.kind = item.kind and v.id = item.id
  ), written as (
    update public.search_text_versions v set ended_at = ends.ended_at
      from ends
     where v.kind = ends.kind and v.id = ends.id and v.event_seq = ends.event_seq
       and v.ended_at <> ends.ended_at
    returning 1
  )
  select count(*) from written
$$;

create function public.search_text_versions_inserted() returns trigger
language plpgsql
set search_path = pg_catalog
as $$
begin
  perform public.search_text_versions_end(array_agg(n.kind), array_agg(n.id)) from inserted n;
  return null;
end
$$;

create trigger search_text_versions_inserted
  after insert on public.search_text_versions
  referencing new table as inserted
  for each statement execute function public.search_text_versions_inserted();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ended_at) on public.search_text_versions to dispatch_reader;
    grant select (ends_written) on public.search_text_versions_fill to dispatch_reader;
  end if;
end
$$;
