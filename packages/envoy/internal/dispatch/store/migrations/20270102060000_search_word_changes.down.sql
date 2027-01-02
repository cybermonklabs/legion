-- 20270102060000_search_word_changes.down.sql: adds every open row to the totals, puts the function of
-- 20261227223138 back and drops the table. The locks keep the pass and the writers out from the last
-- pass to the commit. It takes the pass's lock first, as the pass does. Run it once no process of a
-- release with the pass runs, because the pass fails without the function.
begin;
set local lock_timeout = '500ms';
set local statement_timeout = 0;
select pg_advisory_xact_lock(hashtext('dispatch-search-word-changes'), 0);
select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);
do $$
begin
  while public.search_word_changes_apply(500) > 0 loop
  end loop;
end $$;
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

drop function public.search_word_changes_apply(integer);
drop table public.search_word_changes;
delete from public.schema_migrations where version = 20270102060000;
commit;
