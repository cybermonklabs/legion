-- 20270102060000_search_word_changes.up.sql: a statement that writes search_items adds its changes of
-- the word counts as new rows, and one pass adds those rows to the totals.
--
-- Why it exists. search_word_counts_add (20261227223138) updated the total of each word in the
-- statement's own transaction. A frequent word's total so got a new version with every batch of the
-- worker. While any transaction holds an old snapshot, PostgreSQL can remove none of these versions, and
-- each later update reads through all of them. New text is then found later and later for as long as
-- the snapshot stays: a join of an index's segments, a build of an index, a dump and a long report
-- each hold one.
--
-- What it changes:
--
--   - search_word_changes: one row for each statement and project, with what the statement changed.
--     items is the change of the project's item count, and changes[n] the change of the count of
--     words[n]. removed is how many counted rows the statement took out or wrote anew, so no word's
--     count falls by more than that. An open row is a change that the totals do not hold yet.
--   - search_word_counts_add adds such rows and touches no total. The three triggers on search_items
--     and their functions stay as they are, and so does the walk, which calls it too.
--   - search_word_changes_apply adds open rows to the totals and deletes them.
--
-- What the counts hold now. A project's totals and its open rows together are what the totals alone
-- were: exact at every commit for a project off the list. The totals alone lag the rows of search_items
-- until the next pass. They can be too high by at most the sum of removed over the project's open rows,
-- and too low by what its open rows count in. The walk adds the open rows before it takes a project off
-- the list, so what a walk counted is in the totals of a project off the list.
--
-- The pass. search_word_changes_apply(p_most) takes at most p_most open rows, the oldest first, and no
-- further row once those it took name 200,000 words: a batch of the walk leaves one row with the words of
-- up to 1,000 items, and the statement must end within the server's limit. It adds them to the totals and
-- deletes them, all in the caller's transaction, and answers how many it took: 0 only where no open row
-- was left to see. One call runs at a time, under an advisory lock of its own,
-- and a second call waits. The rows it takes are named by their ids, so a row that commits meanwhile,
-- with a lower id too, stays for the next call. Call it in a transaction of its own at read committed.
-- The order of the ids makes no count fall below zero between two passes: a statement counts a row out
-- only after the statement that counted it in has committed, so its change has the higher id, and a
-- pass that sees it takes the other one first or with it.
--
-- A count wrong. The check for a count below zero, and the new listing of its project
-- (20261219040000, "A count wrong"), moved from the writing statement into the pass. The pass then takes
-- the search items lock, as the walk and every writer do, deletes the project's totals and its open
-- rows, and lists it. Whoever takes both locks takes the pass's first.
--
-- During a roll and after one. The function is the database's, so the worker of the release before
-- adds open rows too, and only a process of this release runs the pass. Until one runs, and after a
-- rollback past this release, the totals stand still. The .down.sql adds every open row, puts the old
-- function back and drops the table, so a rollback that lasts needs it.
--
-- What it locks: the function's row of pg_proc. The table and the pass are new. It reads and writes no
-- row, so a database of any size takes it in the same few milliseconds.
set local lock_timeout = '500ms';

create table public.search_word_changes (
  id bigint generated always as identity primary key,
  project_key text not null,
  -- Changes of one statement, far fewer than 2^31.
  -- squawk-ignore prefer-bigint-over-int
  items integer not null,
  -- squawk-ignore prefer-bigint-over-int
  removed integer not null check (removed >= 0),
  words text[] not null,
  -- squawk-ignore prefer-bigint-over-int
  changes integer[] not null,
  added_at timestamptz not null default now(),
  check (cardinality(words) = cardinality(changes))
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, project_key, items, removed, words, changes, added_at) on public.search_word_changes to dispatch_reader;
  end if;
end
$$;

create or replace function public.search_word_counts_add(p_project_keys text[], p_searches tsvector[], p_signs integer[])
returns void
language plpgsql as $$
begin
  if p_project_keys is null then
    return;
  end if;
  insert into public.search_word_changes (project_key, items, removed, words, changes)
  select r.project_key, r.items, r.removed, coalesce(w.words, '{}'), coalesce(w.changes, '{}')
    from (select c.project_key,
                 coalesce(pg_catalog.sum(c.sign) filter (where pg_catalog.length(c.search) > 0), 0)::integer as items,
                 (pg_catalog.count(*) filter (where c.sign < 0))::integer as removed
            from rows from (pg_catalog.unnest(p_project_keys), pg_catalog.unnest(p_searches), pg_catalog.unnest(p_signs))
                 as c (project_key, search, sign)
           group by c.project_key) as r
    left join (select d.project_key, pg_catalog.array_agg(d.word order by d.word) as words,
                      pg_catalog.array_agg(d.items order by d.word) as changes
                 from (select c.project_key, l.word, pg_catalog.sum(c.sign)::integer as items
                         from rows from (pg_catalog.unnest(p_project_keys), pg_catalog.unnest(p_searches), pg_catalog.unnest(p_signs))
                              as c (project_key, search, sign)
                        cross join lateral pg_catalog.unnest(pg_catalog.tsvector_to_array(c.search)) as l (word)
                        group by c.project_key, l.word
                       having pg_catalog.sum(c.sign) <> 0) as d
                group by d.project_key) as w on w.project_key = r.project_key
   where r.items <> 0 or w.words is not null
   order by r.project_key;
end $$;

create function public.search_word_changes_apply(p_most integer)
returns integer
language plpgsql set enable_seqscan = off as $$
declare
  v_open record;
  v_ids bigint[] := '{}';
  v_held bigint := 0;
  v_projects text[];
  v_project_items integer[];
  v_word_projects text[];
  v_words text[];
  v_word_items integer[];
  v_wrong text[] := '{}';
  v_wrong_words text[] := '{}';
  v_below record;
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-search-word-changes'), 0);
  for v_open in select c.id, pg_catalog.cardinality(c.words) as words from public.search_word_changes c order by c.id limit p_most loop
    v_ids := v_ids || v_open.id;
    v_held := v_held + v_open.words;
    exit when v_held >= 200000;
  end loop;
  if pg_catalog.cardinality(v_ids) = 0 then
    return 0;
  end if;
  select coalesce(pg_catalog.array_agg(d.project_key order by d.project_key), '{}'),
         coalesce(pg_catalog.array_agg(d.items order by d.project_key), '{}')
    into v_projects, v_project_items
    from (select c.project_key, pg_catalog.sum(c.items)::integer as items
            from public.search_word_changes c
           where c.id = any (v_ids)
           group by c.project_key
          having pg_catalog.sum(c.items) <> 0) as d;
  select coalesce(pg_catalog.array_agg(d.project_key order by d.project_key, d.word), '{}'),
         coalesce(pg_catalog.array_agg(d.word order by d.project_key, d.word), '{}'),
         coalesce(pg_catalog.array_agg(d.items order by d.project_key, d.word), '{}')
    into v_word_projects, v_words, v_word_items
    from (select c.project_key, u.word, pg_catalog.sum(u.change)::integer as items
            from public.search_word_changes c
           cross join lateral rows from (pg_catalog.unnest(c.words), pg_catalog.unnest(c.changes)) as u (word, change)
           where c.id = any (v_ids)
           group by c.project_key, u.word
          having pg_catalog.sum(u.change) <> 0) as d;
  -- Each project that the changes would take below zero, with the first of its words that they would
  -- (null for its item count alone). Only a change that counts a row out can.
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
                left join public.search_word_counts t
                  on t.project_key = any (array[d.project_key]) and t.word = any (array[d.word])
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
    -- From here on no writer's trigger adds a change of these projects until this commits.
    perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-search-items'), 0);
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
  on t.project_key = any (array[d.project_key]) and t.word = any (array[d.word])
  when matched and t.items + d.items = 0 then delete
  when matched then update set items = t.items + d.items
  when not matched then insert (project_key, word, items) values (d.project_key, d.word, d.items);
  delete from public.search_word_changes where id = any (v_ids);
  delete from public.search_word_changes where pg_catalog.cardinality(v_wrong) > 0 and project_key = any (v_wrong);
  return pg_catalog.cardinality(v_ids);
end $$;
