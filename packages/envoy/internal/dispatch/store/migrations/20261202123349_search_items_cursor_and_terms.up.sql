-- owner: search
-- 20261202123349_search_items_cursor_and_terms.up.sql — the cursor of the worker that keeps
-- 20261201082431's search_items from the event log, and the per-project term statistics it keeps
-- beside the table.
--
-- search_items_cursor holds the worker's one row, in search_text_versions_fill's shape
-- (20261120021308), whose fill also reads the event log above a cursor:
--
--   id          1, which the check below holds it to.
--   event_id    the cursor: every event whose id is at or below it has been taken into
--               search_items.
--   event_at    the created_at of the event at the cursor, which tells a log that was reset from
--               the log the cursor was read from.
--   reach       the latest time at or before which every event has been taken, the reach as
--               store.ComputeTextVersionsReach computes it for the keyword fill; null until the
--               worker stores one.
--   holder      the holder of the worker's hold that wrote the last batch.
--   updated_at  when the row was last written.
--
-- The migration writes the row, with the event log's safe horizon as the events package persists
-- it (events.Horizon; event_horizon.safe, 0149), where that is a value of the log as it stands -
-- the event at safe carries safe_at, as persistedHorizonSQL reads it - and 0 with no event_at
-- where it is not. Every event at or below the safe horizon is final, so no event that a write
-- still open will commit is at or below the first cursor, and the items the events at or below
-- it wrote are taken by 20261201082432's queue and by the fill (store.FillSearchItems), which
-- this release keeps running.
--
-- The term statistics count, per project, the items of search_items that a reader of the project
-- may read whoever they are: an item of a project whose node (graph_nodes) is not reserved for
-- its author. Only that worker and the rebuild of a project's statistics write the three tables,
-- in one transaction with the rows they change, and the release before writes none of them: it
-- keeps its own statistics, search_term_stats and search_term_totals, by its own refresh.
--
--   search_items_counted      one row for each item the statistics count, keyed as search_items
--                             keys it: its project and the lexemes it added, each once. A change
--                             of the item is counted from this row, never from search_items,
--                             whose rows the release before's queue drain writes and deletes
--                             without touching the statistics.
--   search_items_terms        for each project and lexeme, ndoc, how many counted items of the
--                             project hold the lexeme.
--   search_items_term_totals  for each project, items, how many items it counts, and lexemes,
--                             the sum of the lexemes each counted item added, which is the sum of
--                             its rows' ndoc.
--
-- No foreign key, for 20261201082431's reason: a `references` makes the pre-deploy census size the
-- table it points at (internal/pgmigrate/touched.go), and a row here is derived from the live
-- tables, so an item's delete must not wait for, or be refused by, the row the worker deletes
-- after it.
--
-- What it locks. It creates four tables and inserts one row into the first: it locks no existing
-- table above ACCESS SHARE. It reads event_horizon's one row, and the event at safe by events'
-- primary key, under ACCESS SHARE, which waits behind nothing but an ACCESS EXCLUSIVE, and it
-- commits in milliseconds.
create table search_items_cursor (
  id bigint primary key check (id = 1),
  event_id bigint not null,
  event_at timestamptz,
  reach timestamptz,
  holder uuid,
  updated_at timestamptz not null default now()
);

insert into search_items_cursor (id, event_id, event_at)
select 1, coalesce(h.safe, 0), h.safe_at
  from (values (1)) as one (id)
  left join event_horizon h
    on h.id = one.id
   and exists (select 1 from public.events e where e.id = h.safe and e.created_at = h.safe_at);

create table search_items_counted (
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  id text not null,
  project_key text not null,
  lexemes text[] not null,
  primary key (kind, id)
);

create table search_items_terms (
  project_key text not null,
  lexeme text not null,
  ndoc bigint not null,
  primary key (project_key, lexeme)
);

create table search_items_term_totals (
  project_key text primary key,
  items bigint not null,
  lexemes bigint not null
);
