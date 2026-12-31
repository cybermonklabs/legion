-- 20261227223138_search_word_counts_by_key.up.sql — search_word_counts_add (20261219040000) fetches
-- the count of each word that a statement changes by the table's primary key, and no other count,
-- but where it lists a project again for a count it found wrong, whose counts it deletes.
--
-- Why it exists. The function runs under the search items lock, which every write of search_items
-- waits for, and two of its statements join the changed words to search_word_counts: the check for
-- a count below zero and the word MERGE. Joined by equality, the planner chose each join from the
-- table's statistics and from its guess of how many words change, and it could read every count:
--
--   - After the table lost almost all its words and was analyzed at that moment, as when a large
--     project is counted anew (store.RecountSearchWordCounts), a session's plan compared each
--     changed word with every count. The session kept that plan while the words came back, until
--     the next analyze, so a change of thousands of words could hold the lock past its statement's
--     time limit.
--   - A change of tens of thousands of words, as a new version of a 1 MiB log makes, joined them to
--     a hash of the whole table, which each of the two statements read in full. A session plans its
--     first five calls for their values, so each new connection could do it.
--
-- What it changes. Both joins compare each key column with a one-element array of the changed
-- word's value, = any (array[...]), which matches the rows the equality matched. The primary key
-- serves that comparison as a search condition, but no hash or merge join can use it, and the
-- index's order serves no join, so the planner has no use for a walk of the whole index. With
-- sequential scans off inside the function, what is left is one search of the primary key for each
-- changed word. The setting alone does not do it: with the equalities the planner could walk the
-- whole primary key, once for all the words or once for each.
--
-- What it locks: the function's row of pg_proc, and no table. A session takes the new body at its
-- next call. The function keeps its name, arguments and results, so the release before this one
-- runs it as this one does, and a rollback past this release needs no statement; the .down.sql puts
-- the old body back.
create or replace function public.search_word_counts_add(p_project_keys text[], p_searches tsvector[], p_signs integer[])
returns void
language plpgsql set enable_seqscan = off as $$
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
end $$;
