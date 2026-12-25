-- cb-meaning-recall (INFRA-7302), v2: one walk session. meaning-recall-check.sh starts -v sessions
-- of them after the guard block G1, each with -v snap (the check's exported snapshot), owners_file,
-- round (0 for the counted depths, raise for the raised-cap controls, n for control step n),
-- pending (round n's kind:case:form list) and worker. The sessions share the round's items, one
-- item being one (kind, case, form, step, query), or in the raise round one marked slice: each
-- takes the next item that no running session holds and no finished one did, costliest first
-- (mr_claim). Per item it walks or reads codes and merges as the head would, and writes the top 100,
-- the short walks, the owner-row probes, the counts against T, the plan checks and the raised-cap
-- controls into the scratch schema. It prints nothing.

\set ON_ERROR_STOP on
\set QUIET on
-- An error's context would print the statement, with the query rows' keys, ids and vectors.
\set VERBOSITY terse
\set SHOW_CONTEXT never
\pset format unaligned
\pset tuples_only on
\pset footer off

set statement_timeout = 0;
set idle_in_transaction_session_timeout = 0;
set extra_float_digits = 1;
-- Each walk is one index scan; no Gather here takes the instance's workers from the exact passes.
set max_parallel_workers_per_gather = 0;
-- Load pgvector, so the hnsw settings below are checked, not kept as placeholders.
select '[0]'::public.halfvec is not null as vector_loaded \gset

-- The check's one snapshot. A snapshot can be imported only on the server whose session exported
-- it, so the import also places this session on the copy that G1 guarded.
begin isolation level repeatable read;
set transaction snapshot :'snap';
set local hnsw.iterative_scan = relaxed_order;
select set_config('mr.round', :'round', true) is not null
       and set_config('mr.pending', :'pending', true) is not null
       and set_config('mr.worker', :'worker', true) is not null as settings_set \gset

create temp table w_walk (project_key text, id text, walk_distance float8, replaced boolean not null default false) on commit drop;
create temp table w_exact (project_key text, id text, d float8, why text) on commit drop;
create temp table w_keyed (project_key text, id text, d float8) on commit drop;
-- What the owners phase read under this snapshot (-v owners_file): the items that pass each filtered
-- document and comment case, each with its project and whether it is live, and per case and project
-- the live rows its pass reads (search_items rows, and for status issue rows). The snapshot hides
-- rows committed after it, so they come as COPY data, loaded inside this transaction. Every join of
-- the list to a slice's rows names the slice's project, as the pass's indexes lead with it.
create temp table w_own (kind text, fcase text, okey text, project_key text, live boolean) on commit drop;
create temp table w_passrows (kind text, fcase text, project_key text, n bigint) on commit drop;
\i :owners_file
create index on w_own (kind, fcase, project_key, okey);
analyze w_own;
-- Per case, slice and model, the pass's count of its passing rows, made once in this session.
create temp table w_count (kind text, fcase text, project_key text, model text, n bigint) on commit drop;
-- The slices whose walk plan this session has checked.
create temp table w_planned (kind text, fcase text, project_key text) on commit drop;
-- The raised-cap control's walk.
create temp table w_raise (project_key text, id text, walk_distance float8) on commit drop;

select current_setting('mr.round') = 'raise' as raise_round \gset
\if :raise_round
-- The raised-cap control (Verification v57; the architect, 05:30Z): for each kind, case and form with
-- a marked query in the counted run, only the marked query first in the pick's hashtext order, in
-- each slice where it was marked. One item is one such slice. The snapshot hides the counted walks'
-- rows, so the items come in -v pending, as kind:case:form:query:project from the raise phase,
-- largest slice first. The control raises the cap, and raises R until the query's pass ends, so the
-- pass gives the slice its count of live passing rows: at or below T the slice is read exactly by
-- codes, whose answer is never marked, so the mark is gone and the read is not repeated here; above
-- T it is walked with hnsw.max_scan_tuples at the largest value it takes and
-- hnsw.scan_mem_multiplier at its top, 1,000, so that only the graph can stop the walk. The count
-- decides the path at T + 1 rows; a short raised walk is then tested row by row against every live
-- passing row, and the mark stays where one is missing: the walk ended on the graph, not on the
-- budget. The round has a wall-clock guard, -v raise_guard seconds (900): a session's statement
-- timeout is that guard, and an item that the timeout or the spent guard stops is recorded as cut.
-- The timeout fires once per session, wherever the block then is. So each SQL statement outside
-- the item's own block runs again once if it is cancelled, and the item's fields come from its
-- list entry. Every handler of a cancel sets a flag, and once it is set every later item this
-- session claims is cut without a count or a walk; so does the spent guard, timed from the round
-- statement's start. Other sessions go on under their own guard. The wrapper's stop reaches this
-- psql as SIGINT (the wrapper starts it with exec), and psql cancels the running statement, which
-- is caught the same way: the session cuts the rest of its items and ends. A cancel at the block's
-- start or between two statements still stops the session with an error, which the run reports as
-- no result.
\if :{?raise_guard} \else \set raise_guard 900 \endif
select set_config('mr.raise_guard', :'raise_guard', false) is not null
       and set_config('statement_timeout', greatest(1, round((:'raise_guard')::numeric * 1000))::bigint::text, false) is not null as guard_set \gset
do $raise$
declare
  me int := current_setting('mr.worker')::int;
  pending text[] := string_to_array(nullif(current_setting('mr.pending'), ''), ',');
  server_max_scan text := current_setting('hnsw.max_scan_tuples');
  server_mem_multiplier text := current_setting('hnsw.scan_mem_multiplier');
  started timestamptz := clock_timestamp();
  deadline timestamptz := statement_timestamp() + current_setting('mr.raise_guard')::numeric * interval '1 second';
  cancelled boolean := false;
  lockkey int;
  i int;
  got boolean;
  e_kind text;
  e_fcase text;
  e_form text;
  e_qi bigint;
  e_project text;
  it record;
  q record;
  owner_join text;
  walk_order text;
  raised bigint;
  counted bigint;
  missing bigint;
  stays boolean;
  path text;
  count_sql text;
begin
  begin
    select value::int into lockkey from meaning_recall.mr_param where name = 'lockkey';
  exception when query_canceled then
    cancelled := true;
    select value::int into lockkey from meaning_recall.mr_param where name = 'lockkey';
  end;
  for i in 1 .. coalesce(array_length(pending, 1), 0) loop
    begin
      got := pg_try_advisory_xact_lock(lockkey, i);
    exception when query_canceled then
      cancelled := true;
      got := pg_try_advisory_xact_lock(lockkey, i);
    end;
    continue when not got;
    begin
      insert into meaning_recall.mr_claim values (-1, i);
    exception
      when unique_violation or serialization_failure then
        continue;
      when query_canceled then
        cancelled := true;
        begin
          insert into meaning_recall.mr_claim values (-1, i);
        exception when unique_violation or serialization_failure then
          continue;
        end;
    end;
    e_kind := split_part(pending[i], ':', 1);
    e_fcase := split_part(pending[i], ':', 2);
    e_form := split_part(pending[i], ':', 3);
    e_qi := split_part(pending[i], ':', 4)::bigint;
    e_project := substring(pending[i] from '^(?:[^:]*:){4}(.*)$');
    raised := null;
    counted := null;
    missing := null;
    stays := null;
    begin
      if cancelled or clock_timestamp() >= deadline then
        raise exception using errcode = 'query_canceled';
      end if;
      select s.copies, u.l, u.ef, k.bits, k.owner_from, k.owner_key, k.vkey, k.status, k.author, k.written, k.t, c.pred
        into it
        from meaning_recall.mr_slice s
        join meaning_recall.mr_run u on u.kind = s.kind and u.fcase = e_fcase and u.form = e_form and u.step = 0
        join meaning_recall.mr_kind k on k.kind = s.kind
        join meaning_recall.mr_case c on c.kind = s.kind and c.fcase = e_fcase
       where s.kind = e_kind and s.project_key = e_project;
      select * into q from meaning_recall.mr_query where kind = e_kind and qi = e_qi;
      count_sql := format('from w_own o join public.meaning_vectors v '
                          || 'on v.project_key = %L and v.kind = %L and v.owner_id = o.okey '
                          || 'where o.kind = %L and o.fcase = %L and o.project_key = %L and o.live and v.model = %L '
                          || 'and (v.project_key, v.id) <> (%L, %L) and v.%I is not null',
                          e_project, e_kind, e_kind, e_fcase, e_project, q.model, q.project_key, q.id, it.bits);
      execute format('select count(*) from (select 1 %s limit %s) z', count_sql, it.t + 1) into counted;
      if counted <= it.t then
        path := 'read_codes';
        stays := false;
      else
        path := 'walked';
        owner_join := format(' join lateral (select %s as f_status, %s as f_author, %s as f_written from %s where %s = %s limit 1) o on true',
                             it.status, it.author, it.written, it.owner_from, it.owner_key, it.vkey);
        walk_order := format('v.%I operator(public.<~>) %L::bit(1024)', it.bits, q.bits);
        truncate w_raise;
        perform set_config('hnsw.ef_search', it.ef::text, true);
        perform set_config('enable_sort', 'off', true);
        perform set_config('hnsw.max_scan_tuples', '2147483647', true);
        perform set_config('hnsw.scan_mem_multiplier', '1000', true);
        execute format('insert into w_raise (project_key, id, walk_distance) select v.project_key, v.id, %s from public.meaning_vectors v%s '
                       || 'where v.project_key = %L and v.kind = %L and v.model = %L and (v.project_key, v.id) <> (%L, %L)%s '
                       || 'order by %s limit %s',
                       walk_order, owner_join, e_project, e_kind, q.model, q.project_key, q.id, it.pred, walk_order, it.l);
        get diagnostics raised = row_count;
        perform set_config('hnsw.scan_mem_multiplier', server_mem_multiplier, true);
        perform set_config('hnsw.max_scan_tuples', server_max_scan, true);
        perform set_config('enable_sort', 'on', true);
        stays := false;
        if raised < it.l then
          execute format('select count(*), count(*) filter (where not exists '
                         || '(select 1 from w_raise r where r.project_key = v.project_key and r.id = v.id)) %s', count_sql)
            into counted, missing;
          stays := missing > 0;
        end if;
      end if;
    exception when query_canceled then
      cancelled := true;
      path := 'cut';
      raised := null;
      counted := null;
      stays := null;
    end;
    begin
      insert into meaning_recall.mr_raise values (e_kind, e_fcase, e_form, e_qi, e_project, raised, counted, stays, path);
    exception when query_canceled then
      cancelled := true;
      insert into meaning_recall.mr_raise values (e_kind, e_fcase, e_form, e_qi, e_project, raised, counted, stays, path);
    end;
  end loop;
  begin
    insert into meaning_recall.mr_worker values (-1, me, started, clock_timestamp());
  exception when query_canceled then
    cancelled := true;
    insert into meaning_recall.mr_worker values (-1, me, started, clock_timestamp());
  end;
end
$raise$;
set statement_timeout = 0;
\else

-- Per item, as B'4 2.1 to 2.7 and 2.10 give it, with the filters applied inside the walk as the
-- head applies them (api/search_meaning_vector_arms.go:17-23 at ec7a3646): one walk statement per
-- walked slice in the item's scope (every walked slice of the kind, or the slice of the query row's
-- own project, or for a case at T chosen in one slice that slice), sorts off, ef_search =
-- min(L, 1000), the transaction's relaxed iterative scan, and the server's own max_scan_tuples,
-- scan_mem_multiplier and work_mem. A filtered walk joins each
-- visited copy's owner and tests the filter before its limit, so it goes on until L copies pass or
-- the scan stops; it runs under EXPLAIN ANALYZE, whose row count of the graph's scan is the copies
-- visited, each one owner-row probe. A slice below its bound is read exactly.
-- Issues, asks and messages: a walk that hands up n < L rows is counted against the rows that
-- qualify, at most n + 1, and where more qualify it gives way to an exact read of its slice
-- (exactWhenShort, api/search_meaning_vector_parts.go:71-78, :145-152). Unfiltered document and
-- comment walks keep their rows, as their arms do (B'4 1.4).
-- A filtered document or comment slice above its bound takes spec v33's path. The item's pass reads
-- search_items over the search's projects and ends within R, or reaches R. Where it ends within R it
-- counts each slice's live passing rows: at or below T, the passing rows' codes are read exactly
-- through their items, the top L by Hamming distance in the walk's place, with no graph needed.
-- Otherwise, and above T, the walk runs with hnsw.max_scan_tuples at the kind's cap. A capped walk
-- that hands up n < L rows keeps them, and is marked filter_budget unless the pass ended within R
-- and the walk handed up every live row the pass counted for the slice; no second count is made.
-- Such a slice is never read whole
-- (dispatch://INFRA-7302/comment/b9b4695c-b087-4be0-95a1-7528fb36a121). Every walked slice's plan
-- is checked at the counted depths, whichever path it takes.
-- The merge: the first D walk and code rows by (walk distance, project, id), each one's full vector
-- read by its primary key, the exact rows added, the top 100 by (full distance, project, id). A
-- filtered issue, ask or message item at the counted depths also merges its first control: the same
-- walks with no short-walk exact read.
do $walk$
declare
  rnd int := current_setting('mr.round')::int;
  pending text[] := string_to_array(nullif(current_setting('mr.pending'), ''), ',');
  me int := current_setting('mr.worker')::int;
  lockkey int := (select value::int from meaning_recall.mr_param where name = 'lockkey');
  server_max_scan text := current_setting('hnsw.max_scan_tuples');
  started timestamptz := clock_timestamp();
  it record;
  s record;
  q record;
  t0 timestamptz;
  t1 timestamptz;
  owner_join text;
  bits_test text;
  walk_order text;
  walk_sql text;
  exact_sql text;
  plan text;
  n bigint;
  more bigint;
  got bigint;
  probes bigint;
  probes_all bigint;
  walks int;
  codes int;
  exact_ms numeric;
  how text;
  short_exact boolean;
  noshort boolean;
  tpath boolean;
  complete boolean;
  marked boolean;
  item_marked boolean;
  qpass boolean;
  counted bigint;
  t_count bigint;
  pass_ends boolean;
  pass text;
begin
  for it in
    select x.*, k.bits, k.owner_from, k.owner_key, k.vkey, k.status, k.author, k.written, k.t, k.cap, k.r, c.pred, c.tscope
      from (select r.kind, r.fcase, r.form, r.step, r.l, r.d, r.ef, mq.qi,
                   row_number() over (order by w.walked * r.l * case r.fcase when 'none' then 1 else 20 end desc,
                                               kk.ord, r.fcase, r.form, mq.qi)::int as rank
              from meaning_recall.mr_run r
              join meaning_recall.mr_kind kk using (kind)
              join meaning_recall.mr_case rc using (kind, fcase)
              join meaning_recall.mr_query mq on mq.kind = r.kind and mq.model is not null
             cross join lateral (select count(*) filter (where ms.walked) + 1 as walked
                                   from meaning_recall.mr_slice ms
                                  where ms.kind = r.kind and (r.form = 'every' or ms.project_key = coalesce(rc.tscope, mq.project_key))) w
             where r.step = rnd
               and (rnd = 0 or r.kind || ':' || r.fcase || ':' || r.form = any(pending))) x
      join meaning_recall.mr_kind k using (kind)
      join meaning_recall.mr_case c using (kind, fcase)
     order by x.rank
  loop
    continue when not pg_try_advisory_xact_lock(lockkey, it.rank);
    begin
      insert into meaning_recall.mr_claim values (rnd, it.rank);
    exception when unique_violation or serialization_failure then
      continue;
    end;
    t0 := clock_timestamp();
    perform set_config('hnsw.ef_search', it.ef::text, true);
    select * into q from meaning_recall.mr_query where kind = it.kind and qi = it.qi;
    short_exact := it.bits is null;
    noshort := it.fcase <> 'none' and it.step = 0 and it.bits is null;
    tpath := it.t is not null and it.fcase <> 'none';
    bits_test := case when it.bits is null then '' else format(' and v.%I is not null', it.bits) end;
    owner_join := case when it.fcase = 'none' then ''
                       else format(' join lateral (select %s as f_status, %s as f_author, %s as f_written from %s where %s = %s limit 1) o on true',
                                   it.status, it.author, it.written, it.owner_from, it.owner_key, it.vkey) end;
    truncate w_walk;
    truncate w_exact;
    truncate w_keyed;
    complete := true;
    item_marked := false;
    probes_all := 0;
    walks := 0;
    codes := 0;
    qpass := tpath and exists (select 1 from w_own o where o.kind = it.kind and o.fcase = it.fcase and o.okey = q.owner_id
                                                    and o.project_key = q.project_key and o.live);
    -- The item's pass: the live rows it reads over the search's projects (every project, or the one
    -- project) within R. The setup refused to start with a pass index missing.
    pass := null;
    pass_ends := false;
    if tpath then
      pass := case when coalesce((select sum(p.n) from w_passrows p
                                   where p.kind = it.kind and p.fcase = it.fcase
                                     and (it.form = 'every' or p.project_key = coalesce(it.tscope, q.project_key))), 0) > it.r
                   then 'reached_r'
                   else 'counted' end;
      pass_ends := pass = 'counted';
    end if;
    for s in select * from meaning_recall.mr_slice
              where kind = it.kind and (it.form = 'every' or project_key = coalesce(it.tscope, q.project_key)) order by project_key loop
      n := null;
      more := null;
      probes := null;
      exact_ms := null;
      t_count := null;
      marked := null;
      exact_sql := format('insert into w_exact (project_key, id, d) '
                          || 'select v.project_key, v.id, v.embedding operator(public.<=>) %L::public.halfvec(1536) '
                          || 'from public.meaning_vectors v%s '
                          || 'where v.project_key = %L and v.kind = %L and v.model = %L and (v.project_key, v.id) <> (%L, %L)%s%s '
                          || 'order by 3, 1, 2 limit 1000',
                          q.embedding::text, owner_join, s.project_key, it.kind, q.model, q.project_key, q.id, bits_test, it.pred);
      walk_order := case when it.bits is null
                         then format('v.embedding_prefix operator(public.<=>) %L::public.halfvec(1024)', q.prefix)
                         else format('v.%I operator(public.<~>) %L::bit(1024)', it.bits, q.bits) end;
      walk_sql := format('insert into w_walk (project_key, id, walk_distance) select v.project_key, v.id, %s from public.meaning_vectors v%s '
                         || 'where v.project_key = %L and v.kind = %L and v.model = %L and (v.project_key, v.id) <> (%L, %L)%s '
                         || 'order by %s limit %s',
                         walk_order, owner_join, s.project_key, it.kind, q.model, q.project_key, q.id, it.pred, walk_order, it.l);
      if s.walked and s.graph_ok and s.def_ok and it.step = 0
         and not exists (select 1 from w_planned p where p.kind = it.kind and p.fcase = it.fcase and p.project_key = s.project_key) then
        perform set_config('enable_sort', 'off', true);
        execute 'explain (format json) ' || walk_sql into plan;
        perform set_config('enable_sort', 'on', true);
        insert into meaning_recall.mr_plan values (it.kind, it.fcase, s.project_key,
          strpos(plan, format('"Index Name": "%s"', s.graph)) > 0 and plan !~ '"Node Type": "(Incremental )?Sort"');
        insert into w_planned values (it.kind, it.fcase, s.project_key);
      end if;
      if not s.walked then
        t1 := clock_timestamp();
        execute exact_sql;
        get diagnostics got = row_count;
        exact_ms := round(extract(epoch from clock_timestamp() - t1)::numeric * 1000, 1);
        update w_exact set why = 'bound' where why is null;
        complete := complete and got < 1000;
        how := 'read_exactly_bound';
      elsif tpath then
        if pass_ends then
          select w.n into counted from w_count w
           where w.kind = it.kind and w.fcase = it.fcase and w.project_key = s.project_key and w.model = q.model;
          if not found then
            execute format('select count(*) from w_own o join public.meaning_vectors v '
                           || 'on v.project_key = %L and v.kind = %L and v.owner_id = o.okey '
                           || 'where o.kind = %L and o.fcase = %L and o.project_key = %L and o.live and v.model = %L and v.%I is not null',
                           s.project_key, it.kind, it.kind, it.fcase, s.project_key, q.model, it.bits) into counted;
            insert into w_count values (it.kind, it.fcase, s.project_key, q.model, counted);
          end if;
          t_count := counted - case when qpass and q.project_key = s.project_key then 1 else 0 end;
        end if;
        if pass_ends and t_count <= it.t then
          t1 := clock_timestamp();
          execute format('insert into w_walk (project_key, id, walk_distance) '
                         || 'select v.project_key, v.id, v.%I operator(public.<~>) %L::bit(1024) '
                         || 'from w_own o join public.meaning_vectors v on v.project_key = %L and v.kind = %L and v.owner_id = o.okey '
                         || 'where o.kind = %L and o.fcase = %L and o.project_key = %L and v.model = %L and (v.project_key, v.id) <> (%L, %L) and v.%I is not null '
                         || 'order by 3, 1, 2 limit %s',
                         it.bits, q.bits, s.project_key, it.kind, it.kind, it.fcase, s.project_key, q.model, q.project_key, q.id, it.bits, it.l);
          get diagnostics n = row_count;
          exact_ms := round(extract(epoch from clock_timestamp() - t1)::numeric * 1000, 1);
          codes := codes + 1;
          complete := complete and n < it.l;
          how := 'read_codes';
        elsif not s.graph_ok then
          complete := false;
          how := 'no_graph';
        elsif not s.def_ok then
          complete := false;
          how := 'other_graph';
        else
          perform set_config('enable_sort', 'off', true);
          perform set_config('hnsw.max_scan_tuples', it.cap::text, true);
          execute 'explain (analyze, timing off, format json) ' || walk_sql into plan;
          perform set_config('hnsw.max_scan_tuples', server_max_scan, true);
          perform set_config('enable_sort', 'on', true);
          select count(*) into n from w_walk where project_key = s.project_key;
          probes := coalesce(round(jsonb_path_query_first(plan::jsonb, '$.** ? (@."Index Name" == $g)."Actual Rows"',
                                                          jsonb_build_object('g', s.graph))::numeric), 0);
          probes_all := probes_all + probes;
          walks := walks + 1;
          if n < it.l then
            -- Not marked only where the pass ended within R and the walk handed up every live row that
            -- the pass counted for the slice (spec v33, "A short walk"): a test of rows, not of counts.
            marked := not pass_ends;
            if not marked then
              execute format('select exists (select 1 from w_own o join public.meaning_vectors v '
                             || 'on v.project_key = %L and v.kind = %L and v.owner_id = o.okey '
                             || 'where o.kind = %L and o.fcase = %L and o.project_key = %L and o.live and v.model = %L '
                             || 'and (v.project_key, v.id) <> (%L, %L) and v.%I is not null '
                             || 'and not exists (select 1 from w_walk w where w.project_key = v.project_key and w.id = v.id))',
                             s.project_key, it.kind, it.kind, it.fcase, s.project_key, q.model, q.project_key, q.id, it.bits)
                into marked;
            end if;
            if marked then
              item_marked := true;
              complete := false;
              how := 'walked_capped_filter_budget';
            else
              how := 'walked_capped_short_whole';
            end if;
            insert into meaning_recall.mr_short values (it.kind, it.fcase, it.form, it.step, it.qi, s.project_key, n, t_count, false);
          else
            marked := false;
            complete := false;
            how := 'walked_capped';
          end if;
        end if;
      elsif s.graph_ok and s.def_ok then
        perform set_config('enable_sort', 'off', true);
        if it.fcase = 'none' then
          execute walk_sql;
          get diagnostics n = row_count;
        else
          execute 'explain (analyze, timing off, format json) ' || walk_sql into plan;
          select count(*) into n from w_walk where project_key = s.project_key;
          probes := coalesce(round(jsonb_path_query_first(plan::jsonb, '$.** ? (@."Index Name" == $g)."Actual Rows"',
                                                          jsonb_build_object('g', s.graph))::numeric), 0);
          probes_all := probes_all + probes;
        end if;
        perform set_config('enable_sort', 'on', true);
        walks := walks + 1;
        how := 'walked';
        if n < it.l then
          execute format('select count(*) from (select from public.meaning_vectors v%s '
                         || 'where v.project_key = %L and v.kind = %L and v.model = %L and (v.project_key, v.id) <> (%L, %L)%s%s limit %s) z',
                         owner_join, s.project_key, it.kind, q.model, q.project_key, q.id, bits_test, it.pred, n + 1) into more;
          if more > n and short_exact then
            t1 := clock_timestamp();
            execute exact_sql;
            get diagnostics got = row_count;
            exact_ms := round(extract(epoch from clock_timestamp() - t1)::numeric * 1000, 1);
            update w_exact set why = 'short' where why is null;
            update w_walk set replaced = true where project_key = s.project_key;
            complete := complete and got < 1000;
            how := 'read_exactly_short';
          elsif more > n then
            complete := false;
            how := 'walked_short_kept';
          else
            how := 'walked_short_whole';
          end if;
          insert into meaning_recall.mr_short values (it.kind, it.fcase, it.form, it.step, it.qi, s.project_key, n, more,
                                                      how = 'read_exactly_short');
        else
          complete := false;
        end if;
      else
        complete := false;
        how := case when s.graph_ok then 'other_graph' else 'no_graph' end;
      end if;
      if it.step = 0 then
        insert into meaning_recall.mr_slicelog values (it.kind, it.fcase, it.form, it.qi, s.project_key, how, n, more, probes, exact_ms,
                                                       t_count, marked, case when tpath and s.walked then pass end);
      end if;
    end loop;
    complete := complete and (select count(*) from w_walk where not replaced) <= it.d;
    insert into w_keyed (project_key, id, d)
    select k.project_key, k.id, m.embedding operator(public.<=>) q.embedding
      from (select a.project_key, a.id
              from (select w.project_key, w.id from w_walk w where not w.replaced
                     order by w.walk_distance, w.project_key, w.id limit it.d) a
            union
            select b.project_key, b.id
              from (select w.project_key, w.id from w_walk w
                     order by w.walk_distance, w.project_key, w.id limit it.d) b
             where noshort) k
     cross join lateral (select m.embedding from public.meaning_vectors m
                          where m.project_key = k.project_key and m.kind = it.kind and m.id = k.id
                         offset 0) m;
    insert into meaning_recall.mr_top (kind, fcase, form, step, variant, qi, project_key, id, d, r)
    select it.kind, it.fcase, it.form, it.step, 'run', it.qi, z.project_key, z.id, z.d, z.r
      from (select c.project_key, c.id, c.d, row_number() over (order by c.d, c.project_key, c.id) as r
              from (select y.project_key, y.id, y.d
                      from (select w.project_key, w.id from w_walk w where not w.replaced
                             order by w.walk_distance, w.project_key, w.id limit it.d) a
                      join w_keyed y using (project_key, id)
                    union all
                    select x.project_key, x.id, x.d from w_exact x) c) z
     where z.r <= 100;
    if noshort then
      insert into meaning_recall.mr_top (kind, fcase, form, step, variant, qi, project_key, id, d, r)
      select it.kind, it.fcase, it.form, it.step, 'noshort', it.qi, z.project_key, z.id, z.d, z.r
        from (select c.project_key, c.id, c.d, row_number() over (order by c.d, c.project_key, c.id) as r
                from (select y.project_key, y.id, y.d
                        from (select w.project_key, w.id from w_walk w
                               order by w.walk_distance, w.project_key, w.id limit it.d) b
                        join w_keyed y using (project_key, id)
                      union all
                      select x.project_key, x.id, x.d from w_exact x where x.why = 'bound') c) z
       where z.r <= 100;
    end if;
    insert into meaning_recall.mr_item values (it.kind, it.fcase, it.form, it.step, it.qi, me,
      round(extract(epoch from clock_timestamp() - t0)::numeric, 3), (select count(*) from w_walk), complete, walks,
      case when it.fcase = 'none' then null else probes_all end, noshort, item_marked, codes);
  end loop;
  insert into meaning_recall.mr_worker values (rnd, me, started, clock_timestamp());
end
$walk$;
\endif
commit;
