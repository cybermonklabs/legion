-- 20261219040000_search_word_counts.up.sql — for each project, each word's count of its rows of
-- search_items and the number of its rows that hold a word, kept by statement triggers on
-- search_items, and the list of the projects whose counts the walk has not filled yet.
--
-- Why it exists. The term picker (api's pickRelatedTerms), which the related-item check and the
-- near-copy gate call, weighs each word of a text by how many of the project's items hold it. A
-- count over a project's rows costs a pass over them for every pick, which a large project's gate
-- cannot afford inside its bound, and Postgres keeps no count of rows that hold a word. So each
-- statement that writes search_items keeps the counts in its own transaction, for a pick to read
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
--     both '' for the start of the table, since no row has an empty kind). A project with no row is
--     off the list with no item.
--     relists is how many times a statement found the project's counts wrong and listed it again
--     ("A count wrong", below), and relisted_word the count it found wrong the last time: a word,
--     or '' for the item count. A recount by hand changes neither, so the two say how often, and
--     where, a write made without the triggers left the counts wrong, which the walk's finished
--     line reports for each project it fills.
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
-- finds the conflict, so an insert of a negative change of an existing count is refused.
--
-- A count wrong. A change that would take a project's item count or one of its word counts below
-- zero is a count that a write made without its triggers left wrong (a move by hand, a restore of
-- data alone). The statement must not fail for it: the worker would fail every batch that touches
-- the project, and stop the index of every project. So search_word_counts_add recounts that project
-- instead, in the statement's transaction, which holds the search items lock already: it deletes
-- the project's word counts and lists the project with no item and its cursor at the start, as
-- store.RecountSearchWordCounts does, applies none of the statement's changes to it, records the
-- relist on the project's row (relists one more, relisted_word the count) and logs a warning naming
-- the project and the count; the statement's other projects take their changes. A warning in the
-- server's log is no count a reader can rely on, so the row keeps one.
-- From then no trigger counts a row of the project until the walk has, which fills it exactly. The
-- check stays, so a change no recount catches still fails rather than store a count below zero.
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
  cursor_kind text not null default '',
  cursor_id text not null default '',
  -- A count of the times a statement listed the project again, far fewer than 2^31.
  -- squawk-ignore prefer-bigint-over-int
  relists integer not null default 0,
  relisted_word text
);

-- Whether the counts hold a row of search_items keyed (p_kind, p_id) of a project in this state:
-- off the list (p_listed false, or null for a project with no row), or listed with its cursor at
-- or past the key. The triggers count only such rows, and the walk only the others of a listed
-- project.
create function public.search_word_counts_hold(p_listed boolean, p_cursor_kind text, p_cursor_id text, p_kind text, p_id text)
returns boolean
language sql immutable parallel safe as $$
  select p_listed is not true or (p_kind, p_id) <= (p_cursor_kind, p_cursor_id)
$$;

-- Adds rows to the counts: each row's project, stored vector and sign (1 for a row counted in, -1
-- for one counted out), in three arrays of one length. Rows of no project are the caller's to
-- leave out. The changes are summed per project and per (project, word), and a change that sums
-- to 0 writes nothing. A project whose counts the changes would take below zero is listed for the
-- walk to recount instead ("A count wrong", above).
create function public.search_word_counts_add(p_project_keys text[], p_searches tsvector[], p_signs integer[])
returns void
language plpgsql as $$
declare
  v_projects text[];
  v_project_items integer[];
  v_word_projects text[];
  v_words text[];
  v_word_items integer[];
  v_wrong text[] := '{}';
  v_wrong_words text[] := '{}';
  v_below record;
begin
  if p_project_keys is null then
    return;
  end if;
  select coalesce(pg_catalog.array_agg(d.project_key order by d.project_key), '{}'),
         coalesce(pg_catalog.array_agg(d.items order by d.project_key), '{}')
    into v_projects, v_project_items
    from (select c.project_key, pg_catalog.sum(c.sign)::integer as items
            from rows from (pg_catalog.unnest(p_project_keys), pg_catalog.unnest(p_searches), pg_catalog.unnest(p_signs))
                 as c (project_key, search, sign)
           where pg_catalog.length(c.search) > 0
           group by c.project_key
          having pg_catalog.sum(c.sign) <> 0) as d;
  select coalesce(pg_catalog.array_agg(d.project_key order by d.project_key, d.word), '{}'),
         coalesce(pg_catalog.array_agg(d.word order by d.project_key, d.word), '{}'),
         coalesce(pg_catalog.array_agg(d.items order by d.project_key, d.word), '{}')
    into v_word_projects, v_words, v_word_items
    from (select c.project_key, w.word, pg_catalog.sum(c.sign)::integer as items
            from rows from (pg_catalog.unnest(p_project_keys), pg_catalog.unnest(p_searches), pg_catalog.unnest(p_signs))
                 as c (project_key, search, sign)
           cross join lateral pg_catalog.unnest(pg_catalog.tsvector_to_array(c.search)) as w (word)
           group by c.project_key, w.word
          having pg_catalog.sum(c.sign) <> 0) as d;
  -- Each project a change would take below zero, with the first of its words it would (null for its
  -- item count alone). Only a change that counts a row out can, so a statement that only counts
  -- rows in, as every insert does, reads no count here.
  if 0 > any (v_project_items) or 0 > any (v_word_items) then
    for v_below in
      select b.project_key, pg_catalog.min(b.word) as word
        from (select d.project_key, null::text as word
                from rows from (pg_catalog.unnest(v_projects), pg_catalog.unnest(v_project_items)) as d (project_key, items)
                left join public.search_word_projects t on t.project_key = d.project_key
               where coalesce(t.items, 0) + d.items < 0
              union all
              select d.project_key, d.word
                from rows from (pg_catalog.unnest(v_word_projects), pg_catalog.unnest(v_words), pg_catalog.unnest(v_word_items))
                     as d (project_key, word, items)
                left join public.search_word_counts t on t.project_key = d.project_key and t.word = d.word
               where coalesce(t.items, 0) + d.items < 0) as b
       group by b.project_key
       order by b.project_key
    loop
      raise warning 'the search word counts of project % would fall below zero at %: a write made without their triggers left them wrong, so the project is listed for the walk to recount',
        v_below.project_key, coalesce('the word ' || v_below.word, 'its item count');
      v_wrong := v_wrong || v_below.project_key;
      v_wrong_words := v_wrong_words || coalesce(v_below.word, '');
    end loop;
  end if;
  if pg_catalog.cardinality(v_wrong) > 0 then
    insert into public.search_word_projects (project_key, items, listed, relists, relisted_word)
    select k.project_key, 0, true, 1, k.word
      from rows from (pg_catalog.unnest(v_wrong), pg_catalog.unnest(v_wrong_words)) as k (project_key, word)
     order by k.project_key
    on conflict (project_key) do update
       set items = 0, listed = true, cursor_kind = '', cursor_id = '',
           relists = search_word_projects.relists + 1, relisted_word = excluded.relisted_word;
    delete from public.search_word_counts where project_key = any (v_wrong);
  end if;
  merge into public.search_word_projects as t
  using (
    select d.project_key, d.items
      from rows from (pg_catalog.unnest(v_projects), pg_catalog.unnest(v_project_items)) as d (project_key, items)
     where d.project_key <> all (v_wrong)
     order by d.project_key
  ) as d
  on t.project_key = d.project_key
  when matched then update set items = t.items + d.items
  when not matched then insert (project_key, items) values (d.project_key, d.items);
  merge into public.search_word_counts as t
  using (
    select d.project_key, d.word, d.items
      from rows from (pg_catalog.unnest(v_word_projects), pg_catalog.unnest(v_words), pg_catalog.unnest(v_word_items))
           as d (project_key, word, items)
     where d.project_key <> all (v_wrong)
     order by d.project_key, d.word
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
