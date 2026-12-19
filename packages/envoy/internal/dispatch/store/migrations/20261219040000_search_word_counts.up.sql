-- 20261219040000_search_word_counts.up.sql — for each project, each word's count of its rows of
-- search_items and the number of its rows that hold a word, kept by statement triggers on
-- search_items, and the list of the projects whose counts the walk has not filled yet.
--
-- Why it exists. The term picker (api's pickRelatedTerms), which the related-item check and the
-- near-copy gate call, weighs each word of a text by how many of the project's items hold it. A
-- count over a project's rows costs a pass over them for every pick, which a large project's gate
-- cannot afford inside its bound, and Postgres keeps no count of rows that hold a word. So each
-- statement that writes search_items keeps the counts in its own transaction, and a pick reads them
-- with the changes the worker has not taken yet.
--
-- The tables:
--
--   - search_word_counts: (project, word) and how many of the project's rows of search_items hold
--     the word in their stored vector (search), every word, noise words too. A word whose count
--     falls to 0 is deleted; a reader reads a missing row as 0.
--   - search_word_projects: per project, how many of its rows hold at least one word (items), and
--     whether it is on the list the walk has not filled yet (listed), with the last key of
--     search_items the walk has counted for it (cursor_kind, cursor_id: the primary key (kind, id),
--     null for the start of the table). A project with no row is off the list with no item.
--
-- What the counts hold. A row of no project, and a row whose vector holds no word (a soft-deleted
-- comment's empty text), counts nowhere. Each row counts once in its project's item count and once
-- for each distinct word of its vector, as tsvector_to_array gives them. For a project off the
-- list, the counts hold every row; for a listed project, only the rows at or before its cursor in
-- (kind, id) order (search_word_counts_hold, the one copy of that rule, which the walk reads too).
-- So a row is counted once, by a trigger or by the walk: the walk (store.FillSearchWordCounts)
-- counts a listed project's rows past its cursor and moves the cursor over them, and the triggers
-- count the rest.
--
-- The list. This migration lists every project of projects with its cursor at the start, and
-- reads no row of search_items, so it holds its locks for its catalog writes alone; the walk then
-- fills every listed project in one pass over search_items. A project created later has no row,
-- so it is off the list and its counts are kept from its first row. A recount
-- (store.RecountSearchWordCounts) lists a project again, under the lock below, with no counts and
-- its cursor at the start, and the same walk fills it.
--
-- The triggers. A trigger with transition tables takes one event and no column list, so there are
-- three, after insert, after update and after delete, each for each statement. An upsert's
-- inserted rows reach the insert trigger and its updated rows the update trigger, and a row the
-- upsert leaves as it was reaches neither. The update trigger joins its old and new rows by key
-- and counts only the rows whose search or project_key changed; a row whose key changed is an old
-- row gone and a new row come. Each statement's rows go to one function
-- (search_word_counts_add), which sums their changes per project and per (project, word) and
-- applies them with one MERGE into each table, the projects first, each in key order, so two
-- statements that change the same counts take their row locks in one order. A MERGE and not an
-- insert … on conflict, because Postgres checks the proposed row's check constraint before it
-- finds the conflict, so an insert of a negative change of an existing count is refused. A
-- negative change with no row to apply it to, or one past a count, is a count that a write made
-- without its triggers left wrong: the check refuses the statement rather than store a count
-- below zero, and a recount of the project (store.RecountSearchWordCounts), after which no
-- trigger counts its rows until the walk has, rebuilds its counts.
--
-- Why they are exact. Every writer of search_items takes the one advisory lock
-- (store.lockSearchItemsQuery, `pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`, the
-- two-key form; the one-key form is another lock): the worker's batch, a search's own drain and
-- the search_items fill, and the walk's batch takes it too. So each writer's statements, with
-- their triggers, and each batch of the walk run one at a time. This migration takes the same lock
-- before it creates the triggers and makes the list, in its one transaction, so no batch commits
-- between the two: a batch before it writes rows the walk counts, and a batch after it fires the
-- triggers against the list.
--
-- Every name is written with its schema and every function the bodies call with pg_catalog, as
-- 20261124011834 writes its own: these functions run under the caller's search_path. No name
-- starts with repack or search_items_bm25_counts, which the repack Job's checks read as a
-- leftover; the repack writes its copy and its replay into a table of its own, so neither fires
-- these triggers, and it swaps storage and keeps the table's triggers.
--
-- What it locks. The runner first takes SHARE UPDATE EXCLUSIVE on search_items, which no read or
-- write waits on (pgmigrate.FirstLockTables). The tables and functions are new and lock no table.
-- Then the advisory lock, which waits for the batch that holds it; then each create trigger takes
-- SHARE ROW EXCLUSIVE on search_items to the commit, which a read does not wait on, and which no
-- writer holds once the advisory lock is ours; and the list reads projects. Every worker batch
-- waits behind this transaction from the moment it holds the lock, so each wait is bounded at half
-- a second, shorter than deadlock_timeout, and the runner applies the migration again after a
-- timeout within its retry budget (pgmigrate.LockTimeoutRetryBudget), then at the next boot. A
-- running repack holds search_items past that bound, so the migration applies outside a repack
-- window.
--
-- During a roll and after one. The triggers are the database's, so the release before's worker
-- and fill keep the counts as this release's do. Rolled back past this release, the triggers stay
-- and keep every project off the list exact, and a listed project stays listed until a release
-- with the walk runs again.
set local lock_timeout = '500ms';

create table public.search_word_counts (
  project_key text not null,
  word text not null,
  -- A count of one project's rows of search_items, which the whole table holds far fewer than
  -- 2^31 of.
  -- squawk-ignore prefer-bigint-over-int
  items integer not null check (items >= 0),
  primary key (project_key, word)
);

create table public.search_word_projects (
  project_key text primary key,
  -- A count of one project's rows of search_items, as search_word_counts.items is.
  -- squawk-ignore prefer-bigint-over-int
  items integer not null default 0 check (items >= 0),
  listed boolean not null default false,
  cursor_kind text,
  cursor_id text
);

-- Whether the counts hold a row of search_items keyed (p_kind, p_id) of a project in this state:
-- off the list (p_listed false, or null for a project with no row), or listed with its cursor at
-- or past the key. The triggers count only such rows, and the walk only the others of a listed
-- project.
create function public.search_word_counts_hold(p_listed boolean, p_cursor_kind text, p_cursor_id text, p_kind text, p_id text)
returns boolean
language sql immutable parallel safe as $$
  select p_listed is not true or (p_cursor_kind is not null and (p_kind, p_id) <= (p_cursor_kind, p_cursor_id))
$$;

-- Adds rows to the counts: each row's project, stored vector and sign (1 for a row counted in, -1
-- for one counted out), in three arrays of one length. Rows of no project are the caller's to
-- leave out. The changes are summed per project and per (project, word), and a change that sums
-- to 0 writes nothing.
create function public.search_word_counts_add(p_project_keys text[], p_searches tsvector[], p_signs integer[])
returns void
language plpgsql as $$
begin
  if p_project_keys is null then
    return;
  end if;
  merge into public.search_word_projects as t
  using (
    select c.project_key, pg_catalog.sum(c.sign)::integer as items
      from rows from (pg_catalog.unnest(p_project_keys), pg_catalog.unnest(p_searches), pg_catalog.unnest(p_signs))
           as c (project_key, search, sign)
     where pg_catalog.length(c.search) > 0
     group by c.project_key
    having pg_catalog.sum(c.sign) <> 0
     order by c.project_key
  ) as d
  on t.project_key = d.project_key
  when matched then update set items = t.items + d.items
  when not matched then insert (project_key, items) values (d.project_key, d.items);
  merge into public.search_word_counts as t
  using (
    select c.project_key, w.word, pg_catalog.sum(c.sign)::integer as items
      from rows from (pg_catalog.unnest(p_project_keys), pg_catalog.unnest(p_searches), pg_catalog.unnest(p_signs))
           as c (project_key, search, sign)
     cross join lateral pg_catalog.unnest(pg_catalog.tsvector_to_array(c.search)) as w (word)
     group by c.project_key, w.word
    having pg_catalog.sum(c.sign) <> 0
     order by c.project_key, w.word
  ) as d
  on t.project_key = d.project_key and t.word = d.word
  when matched and t.items + d.items = 0 then delete
  when matched then update set items = t.items + d.items
  when not matched then insert (project_key, word, items) values (d.project_key, d.word, d.items);
end $$;

-- A statement's inserted rows that the counts hold, counted in.
create function public.search_items_word_counts_after_insert() returns trigger
language plpgsql as $$
begin
  perform public.search_word_counts_add(pg_catalog.array_agg(n.project_key), pg_catalog.array_agg(n.search),
                                        pg_catalog.array_agg(1))
     from new_rows n
     left join public.search_word_projects p on p.project_key = n.project_key
    where n.project_key is not null
      and public.search_word_counts_hold(p.listed, p.cursor_kind, p.cursor_id, n.kind, n.id);
  return null;
end $$;

-- A statement's updated rows whose search or project_key changed, paired by key: each old row the
-- counts hold counted out and each new row they hold counted in.
create function public.search_items_word_counts_after_update() returns trigger
language plpgsql as $$
begin
  perform public.search_word_counts_add(pg_catalog.array_agg(r.project_key), pg_catalog.array_agg(r.search),
                                        pg_catalog.array_agg(r.sign))
     from old_rows o
     full join new_rows n on n.kind = o.kind and n.id = o.id
    cross join lateral (values (o.project_key, o.kind, o.id, o.search, -1),
                               (n.project_key, n.kind, n.id, n.search, 1)) as r (project_key, kind, id, search, sign)
     left join public.search_word_projects p on p.project_key = r.project_key
    where (o.search, o.project_key) is distinct from (n.search, n.project_key)
      and r.project_key is not null
      and public.search_word_counts_hold(p.listed, p.cursor_kind, p.cursor_id, r.kind, r.id);
  return null;
end $$;

-- A statement's deleted rows that the counts hold, counted out.
create function public.search_items_word_counts_after_delete() returns trigger
language plpgsql as $$
begin
  perform public.search_word_counts_add(pg_catalog.array_agg(o.project_key), pg_catalog.array_agg(o.search),
                                        pg_catalog.array_agg(-1))
     from old_rows o
     left join public.search_word_projects p on p.project_key = o.project_key
    where o.project_key is not null
      and public.search_word_counts_hold(p.listed, p.cursor_kind, p.cursor_id, o.kind, o.id);
  return null;
end $$;

select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);

create trigger search_items_word_counts_insert after insert on public.search_items
  referencing new table as new_rows
  for each statement execute function public.search_items_word_counts_after_insert();
create trigger search_items_word_counts_update after update on public.search_items
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.search_items_word_counts_after_update();
create trigger search_items_word_counts_delete after delete on public.search_items
  referencing old table as old_rows
  for each statement execute function public.search_items_word_counts_after_delete();

insert into public.search_word_projects (project_key, listed)
select p.key, true from public.projects p;
