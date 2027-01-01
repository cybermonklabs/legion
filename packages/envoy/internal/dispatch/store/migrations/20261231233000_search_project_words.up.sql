-- search_project_words answers the kind and ctid of the rows of search_items that hold `words`, of the
-- projects that it is given: the lookup by which the read of the one keyword list finds and counts the
-- matches of a reader who may not see every project (searchkit.searchKeywordListLookUp).
--
-- Nothing that it answers, and no limit of it, depends on a row of another project:
--
-- - It reads one project after the other, so each scan has the project in its index condition and fetches
--   no row of another project. In one scan of all projects the planner may test the project on the
--   fetched rows instead.
-- - `most` bounds the rows of the given projects alone.
-- - `budget` bounds the time in which those rows are fetched, looked at every 256 rows. The clock starts
--   at a project's first row, when its bitmap is complete, because the time to read the index also goes to
--   words that rows of other projects hold. Once the budget is spent it answers one more row, with no
--   kind and no ctid, so that the reader of the answer knows that it is not whole.
--
-- With `projectless` it also answers every row that belongs to no project, such as a comment on a
-- session's own file, with `of_project` false. Who may read such a row, no project tells, so the caller
-- tests each, and none counts towards `most` or `budget`.
--
-- It is a function for its settings and its clock. The read that calls it turns bitmap scans off, and only
-- a bitmap scan reads the words' index search_items_search. A plain index scan by the project would unpack
-- the words of each row of the project. So would a bitmap of the project alone, which the planner takes at
-- its own price of an operator: a test of a row's words costs far more than that, so cpu_operator_cost says
-- so, and the scan has the words in its index condition too. A work_mem of 16 MB keeps the bitmap exact,
-- and a plan for each project is made for that project's own size. PostgreSQL restores the settings when
-- the function returns.
create function public.search_project_words(words tsquery, projects text[], projectless boolean, most integer, budget interval)
returns table (kind text, item tid, of_project boolean)
language plpgsql stable
set enable_seqscan = off
set enable_indexscan = off
set enable_bitmapscan = on
set cpu_operator_cost = 1
set work_mem = '16MB'
set plan_cache_mode = force_custom_plan
set search_path = pg_catalog
as $$
declare
  project text;
  seen integer := 0;
  spent interval := '0';
  since timestamptz;
begin
  of_project := true;
  foreach project in array projects loop
    since := null;
    for kind, item in
      select s.kind, s.ctid from public.search_items s
       where s.project_key = project and s.search @@ words
       limit most - seen
    loop
      since := coalesce(since, clock_timestamp());
      return next;
      seen := seen + 1;
      if seen % 256 = 0 and spent + (clock_timestamp() - since) > budget then
        kind := null;
        item := null;
        return next;
        return;
      end if;
    end loop;
    spent := spent + coalesce(clock_timestamp() - since, '0');
    exit when seen >= most;
  end loop;
  if projectless then
    of_project := false;
    for kind, item in
      select s.kind, s.ctid from public.search_items s
       where s.project_key is null and s.search @@ words
    loop
      return next;
    end loop;
  end if;
end $$;
