-- cb-meaning-recall (INFRA-7302), v2: recall@100 of the meaning walks against exact full-vector
-- reads, on a copy at its multiple, for issues, asks, messages, documents and comments: in two forms,
-- a search of every project (B'4 v3 2.1 to 2.7; Part II v2 a.2, a.3, a.7) and a search of one project
-- (B'4 v3 2.10); unfiltered and under selective cases of the filters status, author and
-- updated_since (dispatch://INFRA-7165/comment/f809d2ca-6e9a-46f6-a242-f42bb29f4ca6); each with its
-- negative controls (Verification v54, FIXES-10 R6 and R8). A filtered document or comment slice
-- above its bound takes spec v33's path (approved with Verification v55,
-- dispatch://INFRA-7302/comment/fdb412ec-d234-4b73-a32b-8e8d4c72ea36): a pass over search_items
-- within the kind's budget R counts its passing rows; at or below T their codes are read exactly;
-- otherwise the walk runs with hnsw.max_scan_tuples at the kind's cap, and a short walk keeps its
-- rows, marked filter_budget unless the count shows it complete. A marked query is posted with its
-- recall, not judged (dispatch://INFRA-7165/comment/08db3cd6-4b55-441c-82f4-3a59cb1f01d2). No such
-- slice is read whole (dispatch://INFRA-7302/comment/b9b4695c-b087-4be0-95a1-7528fb36a121).
-- meaning-recall-check.sh runs it, with the guard block G1 first in every session, in phases
-- (-v phase=...):
--   setup   in the session that then exports the check's one snapshot: the owner-table read, the
--           inputs, the pass indexes, the cases and every step's depths;
--   owners  after the export, under that snapshot (-v snap): each filtered document and comment
--           case's passing items and the live rows its pass reads, written to -v owners_file;
--   raise   after the counted walks, outside the snapshot: the raised-cap control's items;
--   exact   after the raised-cap controls: the exact passes under that
--           snapshot (-v snap), then round 1's list;
--   next    after control round n - 1 (-v round=n): round n's list;
--   report  the output; then it drops the scratch schema meaning_recall.
-- meaning-recall-worker.sql does every walk, code read, merge and raised-cap control, in -v sessions
-- sessions on that snapshot.
--
-- Required at setup, each as psql -v name=value: head and main (the head's and the merged main's
-- commit SHAs), multiple (the copy's multiple), frozen_at (the copy's now() at the freeze; only rows
-- whose source embeddings row was embedded before it are picked or sampled); from the head's commit,
-- for issue, ask, message, document and comment: <kind>_l and <kind>_d (every project), <kind>_one
-- (one project, L = D) and <kind>_x (the exact-read bound); and document_t, document_cap,
-- document_r, comment_t, comment_cap and comment_r (spec v33's T, cap and R). The wrapper refuses a
-- missing or malformed one before any read; the setup refuses it again. Overrides: workers (8),
-- sessions (16), filter_share (the share of a kind's rows that each 5% case aims at, 0.05),
-- raise_guard (the raised-cap round's wall-clock guard in seconds, 900).
--
-- Output, one line each, SHAs, counts, recall values, settings and seconds only. Fields after the
-- v1 ones are marked +; lines H, B, A and L are new:
--   P|round|kind:case:form,...   the forms that walk in that control round (phases exact and next)
--   M|head|<sha>|main|<sha>|multiple|<n>|+version|<sha256 of the four files>
--   N|kind|rows by the partitions' statistics
--   H|kind|rows_cut_from_pick|rows_cut_from_sample|picked_queries_at_or_after_frozen_at
--   F|kind|case|sample_rows|sample_rows_passing|+t|+fullest_slice_rows|+candidates_tested|+one_project_slice
--   B|kind|filter|no_value|t|values_counted|<slice>:<smallest passing count found>,...   a filter with no value at or below T
--   R|kind|case|form|query|hits|k|merge_rows|merge_rows_found|rows_within_bound|short_walks|short_walks_read_exactly|+filter_budget|+code_reads
--   C|kind|case|form|control|query|hits|k|merge_rows|short_walks     the control that decides the verdict
--   D|kind|case|form|control|L|D|ef_search|queries|mean|lowest|floor  every control that ran
--   K|kind|case|form|L|D|ef_search|crossover|slices_walked|slices_exact|walked_without_graph|graphs_not_as_specified|slices_reading_graph|default_rows|queries|queries_walked|mean|lowest|control|ctl_L|ctl_D|ctl_ef_search|ctl_mean|ctl_lowest|verdict|+t|+cap|+t_class|+reason
--   A|kind|case|form|L|D|ef_search|t|cap|queries|mean|lowest|queries_marked|fullest_slice_rows|raised_controls|marks_stayed|raised_cut   a form's queries marked filter_budget: posted, not judged
--   L|kind|case|form|query|slice|copies|walk_rows|passing_rows|mark_stayed|path   each raised-cap control
--   Q|kind|case|form|query|slice|copies|how|walk_rows|qualifying_counted|owner_probes|exact_read_ms|+t_count|+t|+filter_budget|+pass   per filtered query and slice
--   Z|kind|case|form|walks|short_walks|short_whole|short_read_exactly|bound_reads|exact_read_seconds|exact_read_ms_max|+code_reads|+capped_walks|+filter_budget_walks
--   O|kind|case|form|probes_per_search_mean|p95|max|probes_per_walk_mean|p95|max        filtered walks' owner-row probes
--   U|kind|case|form|counted_walk_session_seconds|control_walk_session_seconds
--   W|name|n
--   S|hnsw.max_scan_tuples|hnsw.scan_mem_multiplier|work_mem_kb|max_parallel_workers|max_worker_processes|max_connections
--   T|phase|seconds
--   V|verdict
--   STOPPED|not_ready|<what>   alone, where the copy is not ready (setup): search_items_fill or
--                              pass_index:<the missing index's columns>; the wrapper exits 4

\set ON_ERROR_STOP on
\set QUIET on
-- An error's context would print the statement, with the query rows' keys, ids and vectors.
\set VERBOSITY terse
\set SHOW_CONTEXT never
\pset format unaligned
\pset tuples_only on
\pset footer off

\if :{?phase} \else \set phase '' \endif
\if :{?round} \else \set round 0 \endif
\if :{?version} \else \set version '' \endif
\if :{?snap} \else \set snap '' \endif
select :'phase' = 'setup' as phase_setup, :'phase' = 'exact' as phase_exact,
       :'phase' = 'next' as phase_next, :'phase' = 'report' as phase_report, :'phase' = 'owners' as phase_owners,
       :'phase' = 'raise' as phase_raise,
       :'phase' in ('setup', 'owners', 'raise', 'exact', 'next', 'report') and :'round' ~ '^[0-9]+$' as phase_ok \gset
\if :phase_ok
\else
  do $$ begin raise exception 'refusing: run through meaning-recall-check.sh, which sets -v phase'; end $$;
\endif

set statement_timeout = 0;
set client_min_messages = warning;
set idle_in_transaction_session_timeout = 0;
-- The exact passes read each merge's last distance back from a literal; this keeps it exact.
set extra_float_digits = 1;

\if :phase_setup

\if :{?workers} \else \set workers 8 \endif
\if :{?sessions} \else \set sessions 16 \endif
\if :{?filter_share} \else \set filter_share 0.05 \endif
\if :{?raise_guard} \else \set raise_guard 900 \endif
\if :{?head} \else \set head '' \endif
\if :{?main} \else \set main '' \endif
\if :{?multiple} \else \set multiple '' \endif

-- The depths, T, the cap and R have no defaults: they come from the head's commit, which fixes
-- them. The wrapper refuses the first missing, empty or malformed input before any read; this
-- repeats it for a direct run, in the wrapper's order, with the same one line, REFUSED|input|<name>,
-- and psql's exit 3.
\if :{?neighbour_prefix} \else \set neighbour_prefix '' \endif
\if :{?instance_prefix} \else \set instance_prefix '' \endif
\if :{?frozen_at} \else \set frozen_at '' \endif
\if :{?issue_l} \else \set issue_l '' \endif
\if :{?issue_d} \else \set issue_d '' \endif
\if :{?issue_one} \else \set issue_one '' \endif
\if :{?issue_x} \else \set issue_x '' \endif
\if :{?ask_l} \else \set ask_l '' \endif
\if :{?ask_d} \else \set ask_d '' \endif
\if :{?ask_one} \else \set ask_one '' \endif
\if :{?ask_x} \else \set ask_x '' \endif
\if :{?message_l} \else \set message_l '' \endif
\if :{?message_d} \else \set message_d '' \endif
\if :{?message_one} \else \set message_one '' \endif
\if :{?message_x} \else \set message_x '' \endif
\if :{?document_l} \else \set document_l '' \endif
\if :{?document_d} \else \set document_d '' \endif
\if :{?document_one} \else \set document_one '' \endif
\if :{?document_x} \else \set document_x '' \endif
\if :{?comment_l} \else \set comment_l '' \endif
\if :{?comment_d} \else \set comment_d '' \endif
\if :{?comment_one} \else \set comment_one '' \endif
\if :{?comment_x} \else \set comment_x '' \endif
\if :{?document_t} \else \set document_t '' \endif
\if :{?document_cap} \else \set document_cap '' \endif
\if :{?document_r} \else \set document_r '' \endif
\if :{?comment_t} \else \set comment_t '' \endif
\if :{?comment_cap} \else \set comment_cap '' \endif
\if :{?comment_r} \else \set comment_r '' \endif
select set_config('mr.frozen_at', :'frozen_at', false) is not null as frozen_set \gset
do $$ begin perform current_setting('mr.frozen_at')::timestamptz;
exception when others then perform set_config('mr.frozen_at', '', false); end $$;
select coalesce((select x.name
                   from unnest(array['HEAD_SHA', 'MAIN_SHA', 'COPY_MULTIPLE', 'neighbour_prefix', 'instance_prefix', 'frozen_at',
                                     'issue_l', 'issue_d', 'issue_one', 'issue_x', 'ask_l', 'ask_d', 'ask_one', 'ask_x',
                                     'message_l', 'message_d', 'message_one', 'message_x',
                                     'document_l', 'document_d', 'document_one', 'document_x',
                                     'comment_l', 'comment_d', 'comment_one', 'comment_x',
                                     'document_t', 'document_cap', 'document_r', 'comment_t', 'comment_cap', 'comment_r',
                                     'sessions', 'workers', 'filter_share', 'raise_guard'],
                               array[:'head', :'main', :'multiple', :'neighbour_prefix', :'instance_prefix',
                                     current_setting('mr.frozen_at'),
                                     :'issue_l', :'issue_d', :'issue_one', :'issue_x', :'ask_l', :'ask_d', :'ask_one', :'ask_x',
                                     :'message_l', :'message_d', :'message_one', :'message_x',
                                     :'document_l', :'document_d', :'document_one', :'document_x',
                                     :'comment_l', :'comment_d', :'comment_one', :'comment_x',
                                     :'document_t', :'document_cap', :'document_r', :'comment_t', :'comment_cap', :'comment_r',
                                     :'sessions', :'workers', :'filter_share', :'raise_guard'],
                               array['^[0-9a-f]{7,40}$', '^[0-9a-f]{7,40}$', '^[0-9]+(\.[0-9]+)?$', '.', '.', '.',
                                     '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[0-9]{1,9}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[0-9]{1,9}$', '^[1-9][0-9]{0,8}$', '^[1-9][0-9]{0,8}$',
                                     '^[1-9][0-9]?$', '^[0-9]{1,2}$', '^0?\.[0-9]+$',
                                     '^([1-9][0-9]{0,4}(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$'])
                        with ordinality as x(name, value, pattern, o)
                  where x.value !~ x.pattern
                  order by x.o limit 1), '') as refused \gset
select :'refused' = '' as inputs_ok \gset
\if :inputs_ok
\else
  select 'REFUSED|input|' || :'refused';
  \set VERBOSITY sqlstate
  do $$ begin raise exception 'REFUSED'; end $$;
\endif

set max_parallel_workers_per_gather = :workers;

-- The cast loads pgvector, so the hnsw settings the walk sessions set are checked, not kept as placeholders.
select coalesce((select string_to_array(split_part(extversion, '-', 1), '.')::int[] >= '{0,8,0}'::int[]
                   from pg_extension where extname = 'vector'), false)
       and '[0]'::public.halfvec is not null as vector_ok \gset
\if :vector_ok
\else
  do $$ begin raise exception 'refusing: pgvector 0.8.0 or later is required for hnsw.iterative_scan'; end $$;
\endif

-- The copy must be ready: the fill of search_items done (Verification v55; searchItemsReady) and
-- the pass's indexes present (spec v33, "The count"; Verification v57). Where it is not, the setup
-- prints one line, STOPPED|not_ready|<what>, and stops with an error; the wrapper prints that line
-- and exits 4, which is neither a refused input (3) nor a verdict (0).
select coalesce((select bool_and(done) from public.search_items_fill), false) as filled \gset
\if :filled
\else
  select 'STOPPED|not_ready|search_items_fill';
  \set VERBOSITY sqlstate
  do $$ begin raise exception 'STOPPED'; end $$;
\endif

-- The pass's own readiness read: one read over all its indexes, by what they cover and not by
-- name: valid, ready and live btree indexes with no predicate, on search_items over project_key,
-- kind and then the author's id, written_at or issue_key, and on issues over project_key and
-- status. The first one missing, in this order, is named.
select coalesce((select n.label from (values (1, 'search_items(project_key,kind,(author->>''id''))', 'search_items', 'author'),
                                           (2, 'search_items(project_key,kind,written_at)', 'search_items', 'written_at'),
                                           (3, 'search_items(project_key,kind,issue_key)', 'search_items', 'issue_key'),
                                           (4, 'issues(project_key,status)', 'issues', 'status')) n(o, label, tab, col)
                  where not exists (
                    select 1 from pg_index i join pg_class c on c.oid = i.indrelid join pg_class x on x.oid = i.indexrelid
                                             join pg_am am on am.oid = x.relam
                     where c.relnamespace = 'public'::regnamespace and c.relname = n.tab
                       and i.indisvalid and i.indisready and i.indislive and i.indpred is null and am.amname = 'btree'
                       and pg_get_indexdef(i.indexrelid, 1, true) = 'project_key'
                       and case n.tab when 'issues' then pg_get_indexdef(i.indexrelid, 2, true) = 'status'
                            else pg_get_indexdef(i.indexrelid, 2, true) = 'kind'
                                 and case n.col when 'author' then replace(pg_get_indexdef(i.indexrelid, 3, true), ' ', '') like '%author->>''id''%'
                                                else pg_get_indexdef(i.indexrelid, 3, true) = n.col end end)
                  order by n.o limit 1), '') as missing_index \gset
select :'missing_index' = '' as indexes_ready \gset
\if :indexes_ready
\else
  select 'STOPPED|not_ready|pass_index:' || :'missing_index';
  \set VERBOSITY sqlstate
  do $$ begin raise exception 'STOPPED'; end $$;
\endif

-- The inputs are read in one transaction and committed before the check's snapshot is exported, so
-- every walk session sees them; the walks, merges and exact passes all read that later snapshot.
begin isolation level repeatable read;

drop schema if exists meaning_recall cascade;
create schema meaning_recall;
create unlogged table meaning_recall.mr_param (name text primary key, value text not null);
insert into meaning_recall.mr_param values
  ('head', :'head'), ('main', :'main'), ('multiple', :'multiple'), ('workers', :'workers'),
  ('sessions', :'sessions'), ('filter_share', :'filter_share'), ('frozen_at', :'frozen_at'),
  ('lockkey', floor(random() * 2147483647)::int::text);
create unlogged table meaning_recall.mr_mark (phase text not null, at timestamptz not null);
insert into meaning_recall.mr_mark values ('setup start', clock_timestamp());
create unlogged table meaning_recall.mr_note (name text not null, value bigint);

-- The owner tables that the filtered walks probe, read before them (section 7's G4): with pg_prewarm
-- where the copy has it, else by a sequential read of each heap. Only the heaps and their primary
-- keys, which the probes read; not their TOAST.
insert into meaning_recall.mr_mark values ('owner read start', clock_timestamp());
do $g4$
declare
  r record;
  prewarm boolean := exists (select 1 from pg_extension where extname = 'pg_prewarm');
  n bigint;
  blocks bigint := 0;
begin
  perform set_config('enable_indexscan', 'off', true);
  perform set_config('enable_indexonlyscan', 'off', true);
  perform set_config('enable_bitmapscan', 'off', true);
  for r in select c.oid::regclass as rel, c.relkind, c.relpages
             from pg_class c
            where c.oid in (select t.oid from unnest(array['public.issues', 'public.asks', 'public.messages', 'public.artifacts',
                                                           'public.document_search', 'public.comments', 'public.projects']) x
                              join pg_class t on t.oid = to_regclass(x))
               or c.oid in (select i.indexrelid from pg_index i
                             where i.indisprimary
                               and i.indrelid in (select to_regclass(x) from unnest(array['public.issues', 'public.asks', 'public.messages',
                                                                                          'public.artifacts', 'public.document_search',
                                                                                          'public.comments', 'public.projects']) x))
            order by c.relkind desc, c.relname loop
    if prewarm then
      execute format('select pg_prewarm(%L::regclass)', r.rel) into n;
      blocks := blocks + n;
    elsif r.relkind = 'r' then
      execute format('select count(*) from only %s', r.rel) into n;
      blocks := blocks + greatest(r.relpages, 0);
    end if;
  end loop;
  perform set_config('enable_indexscan', 'on', true);
  perform set_config('enable_indexonlyscan', 'on', true);
  perform set_config('enable_bitmapscan', 'on', true);
  insert into meaning_recall.mr_note values ('owner read by pg_prewarm', prewarm::int), ('owner read blocks', blocks);
end
$g4$;
insert into meaning_recall.mr_mark values ('owner read end', clock_timestamp());

-- Per kind: its exact-read bound (exact_at_bound: documents and comments are read exactly at copies
-- <= the bound, the graph kinds only below their crossover, B'4 1.1), its bits column, its rows in
-- the default partition, its T, cap and R (spec v33; documents and comments only), and its owner
-- reads and filter columns, as the head's arms read them inside the walk
-- (api/search_meaning_vector_arms.go:24-76 at ec7a3646; #9339 api/search_meaning_vectors.go:154-171,
-- :326-339 at d1c6e72b): owner_from is the owner's tables, owner_key the owner's key in them, vkey a
-- copy's owner_id read as that key, and status, author and written the three filters' columns
-- (api/search.go:238-263). si_kind is the kind's name in search_items, which the pass reads (spec
-- v33, "The count"); its id is a copy's owner_id (store/migrations/20261212052520_meaning_vectors.up.sql,
-- meaning_vectors_owner).
create unlogged table meaning_recall.mr_kind (
  kind text primary key, ord int not null, crossover int not null, exact_at_bound boolean not null, bits text,
  owner_from text not null, owner_key text not null, vkey text not null, si_kind text,
  status text not null, author text not null, written text not null, default_rows bigint, t int, cap int, r int);
insert into meaning_recall.mr_kind values
  ('issue', 1, :'issue_x'::int, false, null,
   'public.issues i', 'i.key', 'v.owner_id', null,
   'i.status', 'i.created_by', 'i.updated_at', null, null, null, null),
  ('ask_part', 2, :'ask_x'::int, false, null,
   'public.asks k left join public.issues i on i.key = k.issue_key', 'k.id', 'v.owner_id::uuid', null,
   'i.status', 'k.author', 'coalesce(k.edited_at, k.created_at)', null, null, null, null),
  ('message_block', 3, :'message_x'::int, false, null,
   'public.messages m join public.issues i on i.key = m.issue_key', 'm.id', 'v.owner_id::uuid', null,
   'i.status', 'm.author', 'coalesce(m.edited_at, m.created_at)', null, null, null, null),
  ('document_block', 4, :'document_x'::int, true, 'document_bits',
   'public.artifacts a left join public.issues i on i.key = a.issue_key join public.projects p on p.key = a.project_key'
     || ' join public.document_search ds on ds.artifact_id = a.id', 'a.id',
   '(case when v.owner_id ~ ''^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'' then v.owner_id::uuid end)', 'document',
   'i.status', 'a.created_by', 'ds.created_at', null, :'document_t'::int, :'document_cap'::int, :'document_r'::int),
  ('comment_block', 5, :'comment_x'::int, true, 'comment_bits',
   'public.comments c left join public.issues i on i.key = c.issue_key', 'c.id',
   '(case when v.owner_id ~ ''^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'' then v.owner_id::uuid end)', 'comment',
   'i.status', 'c.author', 'coalesce(c.edited_at, c.created_at)', null, :'comment_t'::int, :'comment_cap'::int, :'comment_r'::int);

update meaning_recall.mr_kind k
   set default_rows = (select count(*) from public.meaning_vectors_default x where x.kind = k.kind);

create unlogged table meaning_recall.mr_depth (kind text primary key, l int not null, d int not null, one int not null);
insert into meaning_recall.mr_depth values
  ('issue', :'issue_l'::int, :'issue_d'::int, :'issue_one'::int),
  ('ask_part', :'ask_l'::int, :'ask_d'::int, :'ask_one'::int),
  ('message_block', :'message_l'::int, :'message_d'::int, :'message_one'::int),
  ('document_block', :'document_l'::int, :'document_d'::int, :'document_one'::int),
  ('comment_block', :'comment_l'::int, :'comment_d'::int, :'comment_one'::int);

create unlogged table meaning_recall.mr_slice (
  kind text, project_key text, part regclass not null, graph text not null, copies bigint not null,
  walked boolean, graph_ok boolean, def_ok boolean, sno int, primary key (kind, project_key));
create unlogged table meaning_recall.mr_query (
  kind text, qi bigint, project_key text not null, id text not null, model text, owner_id text,
  embedding public.halfvec(1536), prefix text, bits text, primary key (kind, qi));
-- tested: for a case chosen to fit T, the candidate values counted; tscope: where that value fits T
-- only in some walked slices, the project whose slice its one-project form searches.
create unlogged table meaning_recall.mr_case (kind text, fcase text, pred text not null, sample_rows bigint, sample_pass bigint,
  tested int, tscope text, primary key (kind, fcase));
create unlogged table meaning_recall.mr_run (kind text, fcase text, form text, step int, l int not null, d int not null, ef int not null,
  primary key (kind, fcase, form, step));
-- Per kind: the rows that the frozen_at cut left out of the pick (rows ahead of the last picked
-- query in the pick's order) and of the filters' sample, and the picked queries whose source row was
-- embedded at or after frozen_at or never (cut_after, which must be 0).
create unlogged table meaning_recall.mr_cut (kind text primary key, cut_pick bigint, cut_sample bigint, cut_after bigint);
-- The owners phase lists here, under the snapshot, the owners that pass each filtered document and
-- comment case.
create unlogged table meaning_recall.mr_own (kind text, fcase text, okey text, project_key text, live boolean);
-- What the walk sessions write. A session takes an item only while it holds the item's advisory
-- lock and its row in mr_claim is new. A session that has committed has released its locks, but its
-- claims stay, and a later insert of the same key fails at once, though the snapshot does not show
-- the row. No result table has a key, so no result insert can fail that way.
create unlogged table meaning_recall.mr_claim (round int, rank int, primary key (round, rank));
create unlogged table meaning_recall.mr_item (kind text, fcase text, form text, step int, qi bigint, worker int,
  seconds numeric, walk_rows bigint, complete boolean, walks int, probes bigint, noshort boolean, marked boolean, codes int);
create unlogged table meaning_recall.mr_top (kind text, fcase text, form text, step int, variant text, qi bigint,
  project_key text, id text, d float8, r bigint);
create unlogged table meaning_recall.mr_short (kind text, fcase text, form text, step int, qi bigint, project_key text,
  n bigint, qualifying bigint, replaced boolean);
create unlogged table meaning_recall.mr_plan (kind text, fcase text, project_key text, ok boolean);
-- pass: for a filtered document or comment slice above the bound, how the item's pass ended:
-- 'counted' (within R, every searched slice counted, deleted items left out) or 'reached_r' (no
-- count). t_count is that count, less the query's own row.
create unlogged table meaning_recall.mr_slicelog (kind text, fcase text, form text, qi bigint, project_key text, how text,
  walk_rows bigint, qualifying bigint, probes bigint, exact_ms numeric, t_count bigint, marked boolean, pass text);
-- The raised-cap control (Verification v57, approved with spec v34): per kind, case and form with a
-- marked query, the marked query first in the pick order, in each slice where it was marked, with R
-- raised until its pass ends, so the pass gives the slice its count. path: 'read_codes' where the
-- slice's live passing rows are at or below T (read exactly, never marked); 'walked' where they are
-- above T, walked with hnsw.max_scan_tuples at its largest value and hnsw.scan_mem_multiplier at its
-- top; 'cut' where the round's wall-clock guard (-v raise_guard, 900 s) stopped the item. passing:
-- the count up to T + 1, or every live passing row behind a short raised walk. stays: the raised walk
-- still came back short of them, so it ended on the graph, not on the budget.
create unlogged table meaning_recall.mr_raise (kind text, fcase text, form text, qi bigint, project_key text,
  walk_rows bigint, passing bigint, stays boolean, path text);
create unlogged table meaning_recall.mr_worker (round int, worker int, started timestamptz, ended timestamptz);
-- What the exact phase writes: each query's bounds, and per form the rows within them, ranked.
create unlogged table meaning_recall.mr_tau (kind text, fcase text, qi bigint, te float8, tp float8);
create unlogged table meaning_recall.mr_e (form text, kind text, fcase text, qi bigint, project_key text, id text, r bigint);

create temp table mr_sample (kind text, f_status text, f_author text, f_written timestamptz) on commit drop;
create temp table mr_sql (name text primary key, sql text not null) on commit drop;

-- Each project's slice of each kind, counted as the head's reach counts it: the partition's
-- statistics, uncapped (B'4 1.1), or else the rows themselves up to the bound and one more.
insert into meaning_recall.mr_slice (kind, project_key, part, graph, copies)
select k.kind, p.key, c.oid::regclass, c.relname || '_' || k.kind || '_hnsw',
       coalesce(
         (select round(c.reltuples * coalesce((select m.frequency
                                                 from unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(value, frequency)
                                                where m.value = k.kind), 0))::bigint
            from pg_stats s
           where c.reltuples >= 0 and s.schemaname = 'public' and s.tablename = c.relname and s.attname = 'kind'
           limit 1),
         (select count(*) from (select from public.meaning_vectors v
                                 where v.project_key = p.key and v.kind = k.kind limit k.crossover + 1) n))
  from public.projects p
  join pg_class c on c.relname = public.meaning_vectors_partition_name(p.key) and c.relnamespace = 'public'::regnamespace
  join pg_inherits h on h.inhrelid = c.oid and h.inhparent = 'public.meaning_vectors'::regclass
 cross join meaning_recall.mr_kind k;

-- A walked slice's graph must be valid, ready and live, and built as B'4 1.1 and Part II a.2 give
-- it: hnsw on embedding_prefix with halfvec_cosine_ops and "where kind = '<kind>'", or on the
-- kind's bits column with bit_hamming_ops and no predicate, at m 16 and ef_construction 64 (the
-- pgvector defaults when the options are not stored). sno numbers a kind's slices, largest first.
update meaning_recall.mr_slice s
   set walked = case when k.exact_at_bound then s.copies > k.crossover else s.copies >= k.crossover end,
       graph_ok = exists (select 1 from pg_class x join pg_index i on i.indexrelid = x.oid
                           where x.relname = s.graph and x.relnamespace = 'public'::regnamespace
                             and i.indrelid = s.part and i.indisvalid and i.indisready and i.indislive),
       def_ok = exists (select 1 from pg_class x
                          join pg_index i on i.indexrelid = x.oid
                          join pg_am am on am.oid = x.relam
                          join pg_attribute a on a.attrelid = i.indrelid and a.attnum = i.indkey[0]
                          join pg_opclass oc on oc.oid = i.indclass[0]
                         where x.relname = s.graph and x.relnamespace = 'public'::regnamespace and i.indrelid = s.part
                           and am.amname = 'hnsw' and i.indnatts = 1
                           and a.attname = coalesce(k.bits, 'embedding_prefix')
                           and oc.opcname = case when k.bits is null then 'halfvec_cosine_ops' else 'bit_hamming_ops' end
                           and coalesce(pg_get_expr(i.indpred, i.indrelid), '')
                               = case when k.bits is null then format('(kind = %L::text)', s.kind) else '' end
                           and coalesce((select split_part(o, '=', 2) from unnest(x.reloptions) o where o like 'm=%'), '16') = '16'
                           and coalesce((select split_part(o, '=', 2) from unnest(x.reloptions) o where o like 'ef_construction=%'), '64') = '64'),
       sno = z.sno
  from meaning_recall.mr_kind k,
       (select kind, project_key, row_number() over (partition by kind order by copies desc, project_key) as sno
          from meaning_recall.mr_slice) z
 where k.kind = s.kind and z.kind = s.kind and z.project_key = s.project_key;

-- The queries and the filters' sample: per kind, the rows of a project's partition (documents and
-- comments: not repeats) in the order of (hashtext(id), id, project_key), P4's rule. The hash bound
-- keeps about 4,000 rows a kind in one parallel pass over the heap. Only rows whose source
-- embeddings row was embedded before frozen_at count (cut_ok): the first 20 of them are the
-- queries, which every case, form and control uses, and all of them are the filters' sample. A kind
-- the bound leaves short of 20 such rows is picked again below without the bound.
insert into pg_temp.mr_sql (name, sql)
select 'pick', format($f$create temp table mr_pick on commit drop as
select v.kind, v.project_key, v.id, v.owner_id, hashtext(v.id) as h
  from public.meaning_vectors v
 where v.kind = any(%L::text[]) and v.project_key = any(%L::text[])
   and hashtext(v.id) < case v.kind %s end
   and (v.kind not in ('document_block', 'comment_block') or v.document_bits is not null or v.comment_bits is not null)$f$,
       array_agg(k.kind order by k.ord),
       (select array_agg(distinct s.project_key order by s.project_key) from meaning_recall.mr_slice s),
       string_agg(format('when %L then %s', k.kind,
                         -2147483648 + least(4294967296,
                           ceil(4294967296.0 * 4000 / greatest((select sum(s.copies) from meaning_recall.mr_slice s where s.kind = k.kind), 1)))::bigint),
                  ' ' order by k.ord))
  from meaning_recall.mr_kind k;

-- Each estimate of the heap passes' output is far too high for a Gather to look cheap; at zero
-- cost the planner takes the workers the tables' sizes give it.
set local parallel_setup_cost = 0;
set local parallel_tuple_cost = 0;
-- EXPLAIN ANALYZE runs the pass, so it makes the table, and reports the workers planned and
-- launched; TIMING OFF keeps the clock reads out of every row.
do $pass$
declare
  plan text;
begin
  execute 'explain (analyze, timing off, format json) ' || (select sql from pg_temp.mr_sql where name = 'pick') into plan;
  insert into meaning_recall.mr_note values
    ('pick workers planned', (select coalesce(max(m[1]::bigint), 0) from regexp_matches(plan, '"Workers Planned": ([0-9]+)', 'g') m)),
    ('pick workers launched', (select coalesce(max(m[1]::bigint), 0) from regexp_matches(plan, '"Workers Launched": ([0-9]+)', 'g') m));
end
$pass$;
reset parallel_setup_cost;
reset parallel_tuple_cost;

-- embedded_at is set at each embedding write (embedqueue/queue.go at ec7a3646), so the cut also
-- leaves out a row written before the freeze but embedded during the run.
alter table pg_temp.mr_pick add column cut_ok boolean;
update pg_temp.mr_pick p
   set cut_ok = coalesce((select e.embedded_at < :'frozen_at'::timestamptz
                            from public.embeddings e where e.kind = p.kind and e.id = p.id), false);
analyze pg_temp.mr_pick;

insert into meaning_recall.mr_query (kind, qi, project_key, id)
select kind, qi, project_key, id
  from (select p.kind, p.project_key, p.id, row_number() over (partition by p.kind order by p.h, p.id, p.project_key) as qi
          from pg_temp.mr_pick p where p.cut_ok) z
 where qi <= 20;

insert into meaning_recall.mr_cut (kind, cut_pick, cut_sample)
select k.kind,
       (select count(*) from pg_temp.mr_pick p
         where p.kind = k.kind and not p.cut_ok
           and (p.h, p.id, p.project_key) < (select hashtext(q.id), q.id, q.project_key from meaning_recall.mr_query q
                                              where q.kind = k.kind order by hashtext(q.id) desc, q.id desc, q.project_key desc limit 1)),
       (select count(*) from pg_temp.mr_pick p where p.kind = k.kind and not p.cut_ok)
  from meaning_recall.mr_kind k;

do $repick$
declare
  k record;
  base text;
begin
  for k in select m.* from meaning_recall.mr_kind m
            where (select count(*) from meaning_recall.mr_query q where q.kind = m.kind) < 20 order by m.ord loop
    delete from meaning_recall.mr_query where kind = k.kind;
    base := format('from public.meaning_vectors v where v.kind = %L and v.project_key = any(%L::text[])%s',
                   k.kind, (select array_agg(distinct s.project_key) from meaning_recall.mr_slice s),
                   case when k.bits is null then '' else format(' and v.%I is not null', k.bits) end);
    execute format('insert into meaning_recall.mr_query (kind, qi, project_key, id) '
                   || 'select %L, row_number() over (order by z.h, z.id, z.project_key), z.project_key, z.id '
                   || 'from (select v.project_key, v.id, hashtext(v.id) as h %s '
                   || 'and exists (select 1 from public.embeddings e where e.kind = v.kind and e.id = v.id '
                   || 'and e.embedded_at < current_setting(''mr.frozen_at'')::timestamptz) '
                   || 'order by hashtext(v.id), v.id, v.project_key limit 20) z',
                   k.kind, base);
    execute format('update meaning_recall.mr_cut set cut_pick = (select count(*) %s '
                   || 'and (hashtext(v.id), v.id, v.project_key) < (select hashtext(q.id), q.id, q.project_key from meaning_recall.mr_query q '
                   || 'where q.kind = %L order by hashtext(q.id) desc, q.id desc, q.project_key desc limit 1) '
                   || 'and not exists (select 1 from public.embeddings e where e.kind = v.kind and e.id = v.id '
                   || 'and e.embedded_at < current_setting(''mr.frozen_at'')::timestamptz)) where kind = %L',
                   base, k.kind, k.kind);
  end loop;
end
$repick$;

update meaning_recall.mr_query q
   set model = m.model, owner_id = m.owner_id, embedding = m.embedding,
       prefix = public.subvector(m.embedding, 1, 1024)::text,
       bits = public.binary_quantize(public.subvector(m.embedding, 1, 1024))::text
  from public.meaning_vectors m
 where m.project_key = q.project_key and m.kind = q.kind and m.id = q.id;

update meaning_recall.mr_cut x
   set cut_after = (select count(*) from meaning_recall.mr_query q
                     where q.kind = x.kind
                       and not coalesce((select e.embedded_at < :'frozen_at'::timestamptz
                                           from public.embeddings e where e.kind = q.kind and e.id = q.id), false));

-- The filters' 5% cases, chosen on the copy from the sample. Per kind and filter, the value whose
-- share of the sampled rows lies nearest filter_share: an issue status; an author's id; and a time T
-- for updated_since, the sample's (1 - filter_share) quantile of the written time, so about that
-- share of rows is written at or after T. A row whose owner has no issue matches no status
-- (api/search.go:222-225). The values never print; the F lines print the sample's counts.
do $sample$
declare
  k record;
begin
  for k in select * from meaning_recall.mr_kind order by ord loop
    execute format('insert into pg_temp.mr_sample '
                   || 'select %L, o.f_status, o.f_author->>''id'', o.f_written from pg_temp.mr_pick v '
                   || 'left join lateral (select %s as f_status, %s as f_author, %s as f_written from %s where %s = %s limit 1) o on true '
                   || 'where v.kind = %L and v.cut_ok',
                   k.kind, k.status, k.author, k.written, k.owner_from, k.owner_key, k.vkey, k.kind);
  end loop;
end
$sample$;

insert into meaning_recall.mr_case (kind, fcase, pred, sample_rows, sample_pass)
select k.kind, 'none', '', null::bigint, null::bigint from meaning_recall.mr_kind k;
insert into meaning_recall.mr_case (kind, fcase, pred, sample_rows, sample_pass)
select distinct on (z.kind) z.kind, 'status', format(' and o.f_status = %L', z.val), z.total, z.n
  from (select s.kind, s.f_status as val, count(*) as n,
               (select count(*) from pg_temp.mr_sample t where t.kind = s.kind) as total
          from pg_temp.mr_sample s where s.f_status is not null group by s.kind, s.f_status) z
 order by z.kind, abs(z.n::numeric / z.total - :'filter_share'::numeric), z.n, z.val;
insert into meaning_recall.mr_case (kind, fcase, pred, sample_rows, sample_pass)
select distinct on (z.kind) z.kind, 'author', format(' and o.f_author->>''id'' = %L', z.val), z.total, z.n
  from (select s.kind, s.f_author as val, count(*) as n,
               (select count(*) from pg_temp.mr_sample t where t.kind = s.kind) as total
          from pg_temp.mr_sample s where s.f_author is not null group by s.kind, s.f_author) z
 order by z.kind, abs(z.n::numeric / z.total - :'filter_share'::numeric), z.n, z.val;
insert into meaning_recall.mr_case (kind, fcase, pred, sample_rows, sample_pass)
select z.kind, 'written', format(' and o.f_written >= %L::timestamptz', z.t), z.total,
       (select count(*) from pg_temp.mr_sample s where s.kind = z.kind and s.f_written >= z.t)
  from (select s.kind, percentile_disc(1 - :'filter_share'::float8) within group (order by s.f_written) as t,
               (select count(*) from pg_temp.mr_sample u where u.kind = s.kind) as total
          from pg_temp.mr_sample s where s.f_written is not null group by s.kind) z;

-- The cases chosen to fit T (status_t, author_t, written_t), for documents and comments: for each
-- filter, a value that passes at least one and at most T rows in a slice above the bound, so that its
-- slice is read exactly (Verification v55, cb-meaning-recall;
-- dispatch://INFRA-7302/comment/8c7f36ec-2a9d-4c82-b275-bae7602146ff). A value that fits T in every
-- walked slice keeps both forms' usual scopes. A value that fits only in some walked slices takes,
-- for its one-project form, a search of the first such slice found, largest first (tscope), whatever
-- each query's own project; its every-project form reads the other slices above T, as any case does.
-- The kind's live search_items rows (comments not deleted, documents with no deletion mark), with
-- their project and their issue's status, are read once. Candidates: for status and author, each
-- value whose estimate in some walked slice is at most 2T, the estimate being its owners in that
-- slice's project times the slice's copies per owner; those estimated at or below T in every slice
-- first, largest first, then the others, largest fitting estimate first. For updated_since, the
-- written time of the owner at rank T / (copies per owner) / 2^j, j = 0 to 9. Up to 20 candidates
-- are counted, through their owners in each slice's own project, up to T + 1 rows a slice: one
-- estimated at or below T everywhere (or a time) in every walked slice, largest first; another only
-- in the slices where it may fit, largest estimate first, until one fits. The first that counts at
-- most T rows in every walked slice, and at least one row in all, is the case; else the first that
-- counts 1 to T rows in some slice. Where none fits, each walked slice also counts every status
-- value, or the 3 authors with the fewest owners, in its project; one that fits becomes the case.
-- Else the filter has no value at or below T on this copy (mr_novalue): the smallest passing count
-- found in each walked slice is the proof, and the filter has no case at T. A kind with no slice
-- above its bound has no value for any filter, with an empty proof.
-- Under the snapshot, the walk sessions count every case again, and those counts choose each
-- slice's path.
insert into meaning_recall.mr_mark values ('cases at T start', clock_timestamp());
create unlogged table meaning_recall.mr_novalue (kind text, filter text, tested int, primary key (kind, filter));
create unlogged table meaning_recall.mr_novalue_slice (kind text, filter text, project_key text, n bigint);
create temp table mr_tc (ord int, val text, pred text, est numeric) on commit drop;
create temp table mr_tce (val text, project_key text, est numeric) on commit drop;
create temp table mr_own (okey text, oproject text) on commit drop;
create temp table mr_okind (okey text, oproject text, f_status text, f_author jsonb, f_written timestamptz) on commit drop;
create temp table mr_wp (project_key text, wp numeric) on commit drop;
create temp table mr_proof (project_key text primary key, n bigint) on commit drop;
-- The rows of a slice that pass the case whose owners in the slice's project are in pg_temp.mr_own,
-- counted up to p_limit, the most of the kind's query models.
create function meaning_recall.mr_tcount(p_kind text, p_bits text, p_slice text, p_models text[], p_limit int)
returns bigint language plpgsql as $f$
declare
  m text;
  n bigint;
  most bigint := 0;
begin
  foreach m in array p_models loop
    execute format('select count(*) from (select 1 from pg_temp.mr_own o join public.meaning_vectors v '
                   || 'on v.project_key = %L and v.kind = %L and v.owner_id = o.okey '
                   || 'where o.oproject = %L and v.model = %L and v.%I is not null limit %s) z',
                   p_slice, p_kind, p_slice, m, p_bits, p_limit) into n;
    most := greatest(most, n);
  end loop;
  return most;
end
$f$;
do $tcase$
declare
  k record;
  c record;
  x record;
  f text;
  s text;
  models text[];
  slices text[];
  ownq text;
  owners bigint;
  w numeric;
  col text;
  tmpl text;
  times timestamptz[];
  r bigint;
  n bigint;
  everywhere boolean;
  total bigint;
  fit_slice text;
  slice_list text[];
  wide boolean;
  tested int;
  chosen text;
  scope text;
  some_pred text;
  some_scope text;
  sample_n bigint;
  sample_p bigint;
begin
  for k in select * from meaning_recall.mr_kind where t is not null order by ord loop
    select coalesce(array_agg(distinct q.model), '{}') into models from meaning_recall.mr_query q where q.kind = k.kind and q.model is not null;
    select coalesce(array_agg(z.project_key order by z.copies desc, z.project_key), '{}') into slices
      from meaning_recall.mr_slice z where z.kind = k.kind and z.walked;
    truncate pg_temp.mr_okind;
    insert into pg_temp.mr_okind
    select si.id, si.project_key, i.status, jsonb_build_object('id', si.author->>'id'), si.written_at
      from public.search_items si left join public.issues i on i.key = si.issue_key
     where si.kind = k.si_kind and si.project_key is not null
       and case k.kind when 'comment_block'
                then not exists (select 1 from public.comments cm where cm.id = si.id::uuid and cm.deleted_at is not null)
                else not exists (select 1 from public.artifact_deletions ad where ad.artifact_id = si.id::uuid and ad.deleted_at is not null) end;
    analyze pg_temp.mr_okind;
    ownq := '(select okey, oproject, f_status, f_author, f_written from pg_temp.mr_okind) o';
    select count(*) into owners from pg_temp.mr_okind;
    w := greatest((select coalesce(sum(z.copies), 0) from meaning_recall.mr_slice z where z.kind = k.kind)::numeric
                  / greatest(owners, 1), 1e-6);
    truncate pg_temp.mr_wp;
    insert into pg_temp.mr_wp
    select z.project_key, z.copies::numeric / greatest((select count(*) from pg_temp.mr_okind o where o.oproject = z.project_key), 1)
      from meaning_recall.mr_slice z where z.kind = k.kind and z.walked;
    foreach f in array array['status', 'author', 'written'] loop
      if cardinality(slices) = 0 then
        insert into meaning_recall.mr_novalue values (k.kind, f, 0);
        continue;
      end if;
      truncate pg_temp.mr_tc;
      truncate pg_temp.mr_tce;
      truncate pg_temp.mr_proof;
      col := case f when 'status' then 'o.f_status' when 'author' then '(o.f_author->>''id'')' else null end;
      tmpl := case f when 'status' then ' and o.f_status = %L' when 'author' then ' and o.f_author->>''id'' = %L' else null end;
      if f = 'written' then
        execute format('select array_agg(z.x order by z.x desc) from (select o.f_written as x from %s where o.f_written is not null '
                       || 'order by 1 desc limit %s) z', ownq, greatest(1, floor(k.t / w))::bigint) into times;
        for j in 0..9 loop
          r := greatest(1, floor(k.t / w / 2 ^ j))::bigint;
          if r <= coalesce(array_length(times, 1), 0) then
            insert into pg_temp.mr_tc values (j, null, format(' and o.f_written >= %L::timestamptz', times[r]), r * w);
          end if;
        end loop;
      else
        execute format('insert into pg_temp.mr_tc '
                       || 'select row_number() over (order by z.most <= %3$s desc, case when z.most <= %3$s then -z.most else -z.fitting end, z.val), '
                       || 'z.val, format(%4$L, z.val), z.most '
                       || 'from (select y.val, max(y.n * p.wp) as most, max(y.n * p.wp) filter (where y.n * p.wp <= 2 * %3$s) as fitting '
                       || 'from (select %1$s as val, o.oproject, count(*) as n from %2$s where %1$s is not null group by 1, 2) y '
                       || 'join pg_temp.mr_wp p on p.project_key = y.oproject group by y.val) z where z.fitting is not null',
                       col, ownq, k.t, tmpl);
        execute format('insert into pg_temp.mr_tce select %1$s, o.oproject, count(*) * p.wp from %2$s '
                       || 'join pg_temp.mr_wp p on p.project_key = o.oproject where %1$s is not null group by 1, 2, p.wp',
                       col, ownq);
      end if;
      tested := 0;
      chosen := null;
      scope := null;
      some_pred := null;
      some_scope := null;
      for c in select * from pg_temp.mr_tc order by ord limit 20 loop
        tested := tested + 1;
        truncate pg_temp.mr_own;
        execute format('insert into pg_temp.mr_own select o.okey, o.oproject from %s where true%s', ownq, c.pred);
        analyze pg_temp.mr_own;
        -- A value estimated at or below T in every walked slice counts each of them, largest first;
        -- another counts only the slices where it may fit (estimate at most 2T), largest estimate
        -- first, and stops at the first fit.
        wide := c.val is null or c.est <= k.t;
        if wide then
          slice_list := slices;
        else
          select coalesce(array_agg(e.project_key order by e.est desc, e.project_key), '{}') into slice_list
            from pg_temp.mr_tce e where e.val = c.val and e.est <= 2 * k.t;
        end if;
        everywhere := wide;
        total := 0;
        fit_slice := null;
        foreach s in array slice_list loop
          n := meaning_recall.mr_tcount(k.kind, k.bits, s, models, k.t + 1);
          if n > 0 then
            insert into pg_temp.mr_proof values (s, n) on conflict (project_key) do update set n = least(pg_temp.mr_proof.n, excluded.n);
          end if;
          everywhere := everywhere and n <= k.t;
          total := total + n;
          if n between 1 and k.t and fit_slice is null then
            fit_slice := s;
          end if;
          exit when not everywhere and (fit_slice is not null or some_pred is not null);
        end loop;
        if everywhere and total > 0 then
          chosen := c.pred;
          exit;
        end if;
        if fit_slice is not null and some_pred is null then
          some_pred := c.pred;
          some_scope := fit_slice;
        end if;
      end loop;
      if chosen is null and some_pred is not null then
        chosen := some_pred;
        scope := some_scope;
      end if;
      if chosen is null and col is not null then
        <<proof>>
        foreach s in array slices loop
          for x in execute format('select %1$s as val from %2$s where o.oproject = %3$L and %1$s is not null '
                                  || 'group by 1 order by count(*), 1 limit %4$s', col, ownq, s,
                                  case f when 'status' then 'all' else '3' end) loop
            tested := tested + 1;
            truncate pg_temp.mr_own;
            execute format('insert into pg_temp.mr_own select o.okey, o.oproject from %s where o.oproject = %L%s',
                           ownq, s, format(tmpl, x.val));
            analyze pg_temp.mr_own;
            n := meaning_recall.mr_tcount(k.kind, k.bits, s, models, k.t + 1);
            if n > 0 then
              insert into pg_temp.mr_proof values (s, n) on conflict (project_key) do update set n = least(pg_temp.mr_proof.n, excluded.n);
            end if;
            if n between 1 and k.t then
              chosen := format(tmpl, x.val);
              scope := s;
              exit proof;
            end if;
          end loop;
        end loop;
      end if;
      if chosen is null then
        insert into meaning_recall.mr_novalue values (k.kind, f, tested);
        insert into meaning_recall.mr_novalue_slice
        select k.kind, f, z.project_key, p.n
          from meaning_recall.mr_slice z left join pg_temp.mr_proof p using (project_key)
         where z.kind = k.kind and z.walked;
      else
        execute format('select count(*), count(*) filter (where true%s) from (select s.f_status, jsonb_build_object(''id'', s.f_author) as f_author, '
                       || 's.f_written from pg_temp.mr_sample s where s.kind = %L) o', chosen, k.kind)
          into sample_n, sample_p;
        insert into meaning_recall.mr_case (kind, fcase, pred, sample_rows, sample_pass, tested, tscope)
        values (k.kind, f || '_t', chosen, sample_n, sample_p, tested, scope);
      end if;
    end loop;
  end loop;
end
$tcase$;
insert into meaning_recall.mr_mark values ('cases at T end', clock_timestamp());

-- Every step's depths, per kind, case and form. Step 0 is the counted depths: (L, D) for a search of
-- every project, L = D for one project. Each control step halves both L and D, down to L = D = 10
-- (Verification v54, FIXES-10 R6); where L = D they stay equal. ef_search is min(L, 1000) (B'4 2.1,
-- 2.10). A filtered issue, ask or message form's first control is its counted walks with no
-- short-walk exact read, which the walk sessions merge at step 0 (FIXES-10 R8).
insert into meaning_recall.mr_run (kind, fcase, form, step, l, d, ef)
with recursive steps as (
  select c.kind, c.fcase, f.form, 0 as step,
         case f.form when 'every' then m.l else m.one end as l,
         case f.form when 'every' then m.d else m.one end as d
    from meaning_recall.mr_case c
    join meaning_recall.mr_depth m using (kind)
   cross join (values ('every'), ('one')) as f(form)
  union all
  select kind, fcase, form, step + 1, least(l, greatest(10, l / 2)), least(d, greatest(10, d / 2))
    from steps
   where l > 10 or d > 10)
select kind, fcase, form, step, l, d, least(l, 1000) from steps;

-- Each run's recall per query: the share of its case and form's exact top k that its 100 rows hold,
-- where k is 100, or fewer where fewer rows pass. The counted run is judged only when the exact pass
-- found all its rows again and it held 100 rows, or held every row that qualifies in its scope
-- (complete), or its bound was open (mr_tau). A control is judged against the same exact top k. A
-- query whose scope, read completely, holds no row that passes its case (k = 0, no row returned) is
-- judged but has no recall: a selective case can pass no row of a query's own project. The floor
-- leaves it out. A filtered document or comment query whose counted answer carries filter_budget
-- is posted with its recall, not judged, at every step (spec v33 and Verification v56, decision A.1:
-- the floor's exemption is the mark, not T; the root accepted it,
-- dispatch://INFRA-7165/comment/08db3cd6-4b55-441c-82f4-3a59cb1f01d2).
create view meaning_recall.mr_result as
with m as (
  select t.kind, t.fcase, t.form, t.step, t.variant, t.qi, count(*) as merge_rows, count(e.id) as merge_found,
         count(*) filter (where e.r <= 100) as hits
    from meaning_recall.mr_top t
    left join meaning_recall.mr_e e on e.form = t.form and e.kind = t.kind and e.fcase = t.fcase and e.qi = t.qi
                                   and e.project_key = t.project_key and e.id = t.id
   group by t.kind, t.fcase, t.form, t.step, t.variant, t.qi),
en as (select form, kind, fcase, qi, count(*) as n from meaning_recall.mr_e group by form, kind, fcase, qi),
h as (select kind, fcase, form, step, qi, count(*) as shorts, count(*) filter (where replaced) as short_exact
        from meaning_recall.mr_short group by kind, fcase, form, step, qi)
select z.*,
       case when z.k = 0 then z.merge_rows = 0 and (z.complete or z.open)
            when z.variant = 'run' and z.step = 0
            then z.merge_found = z.merge_rows and (z.merge_rows = 100 or (z.complete and z.merge_rows = z.k) or z.open)
            else true end as judged
  from (select i.kind, i.fcase, i.form, i.step, v.variant, i.qi,
               least(100, coalesce(en.n, 0)) as k,
               coalesce(m.merge_rows, 0) as merge_rows, coalesce(m.merge_found, 0) as merge_found,
               coalesce(en.n, 0) as within_bound, coalesce(m.hits, 0) as hits,
               coalesce(h.shorts, 0) as shorts, coalesce(h.short_exact, 0) as short_exact,
               i.walk_rows, i.complete, i.marked, i.codes, pm.qi is not null as posted,
               coalesce(case i.form when 'every' then tau.te else tau.tp end > 2, false) as open
          from meaning_recall.mr_item i
         cross join lateral (select 'run'::text as variant
                             union all
                             select 'noshort' where i.noshort) v
          left join (select x.kind, x.fcase, x.form, x.qi from meaning_recall.mr_item x where x.step = 0 and x.marked) pm
                 on pm.kind = i.kind and pm.fcase = i.fcase and pm.form = i.form and pm.qi = i.qi
          left join meaning_recall.mr_tau tau on tau.kind = i.kind and tau.fcase = i.fcase and tau.qi = i.qi
          left join en on en.form = i.form and en.kind = i.kind and en.fcase = i.fcase and en.qi = i.qi
          left join m on m.kind = i.kind and m.fcase = i.fcase and m.form = i.form and m.step = i.step
                     and m.variant = v.variant and m.qi = i.qi
          left join h on h.kind = i.kind and h.fcase = i.fcase and h.form = i.form and h.step = i.step and h.qi = i.qi) z;

-- The forms' queries whose counted answer carries filter_budget.
create view meaning_recall.mr_posted as
select kind, fcase, form, count(*) as n from meaning_recall.mr_item where step = 0 and marked group by kind, fcase, form;

-- The floor, per run (Verification v53, the rule P4h was judged by): a mean of at least 0.99 and no
-- query below 0.94, over the 20 queries less those posted, each judged.
create view meaning_recall.mr_ladder as
select r.kind, r.fcase, r.form, r.step, r.variant, u.l, u.d, u.ef,
       count(*) as queries, avg(r.hits::numeric / nullif(r.k, 0)) as mean, min(r.hits::numeric / nullif(r.k, 0)) as lowest,
       case when count(*) <> 20 - coalesce(p.n, 0) or count(distinct r.qi) <> count(*) or not bool_and(r.judged)
                 or count(*) filter (where r.k > 0) = 0 then 'unjudged'
            when avg(r.hits::numeric / nullif(r.k, 0)) >= 0.99 and min(r.hits::numeric / nullif(r.k, 0)) >= 0.94 then 'met'
            else 'missed' end as floor
  from meaning_recall.mr_result r
  join meaning_recall.mr_run u using (kind, fcase, form, step)
  left join meaning_recall.mr_posted p using (kind, fcase, form)
 where not r.posted
 group by r.kind, r.fcase, r.form, r.step, r.variant, u.l, u.d, u.ef, p.n;

-- The controls in their order: a filtered issue, ask or message form's control with no short-walk
-- exact read first, then the halving steps.
create view meaning_recall.mr_control as
select l.*, case when l.variant = 'noshort' then 0 else l.step end as cstep,
       case when l.variant = 'noshort' then 'noshort' else 'halving_' || l.step end as control
  from meaning_recall.mr_ladder l
 where not (l.variant = 'run' and l.step = 0);

-- Per kind, case and form, the verdict. A kind whose picked queries include a row embedded at or
-- after frozen_at is invalid: such a query's vector may come from the runs' stub embedder. A case
-- chosen to fit T is present where one search of either form read exactly, by codes, every slice
-- above the bound that it reads, with a pass that ended within R and a count at or below T
-- (Verification v57: "The required case may be in either form: a one-project search of any project
-- whose slice holds more than 10,000 copies counts"); where no search of either form did, it gives
-- no pass. t_class says, per form, at_or_below_t where one of its searches did, else why none did:
-- the pass reached R, the count was above T, or no slice above the bound was in its scope. A form
-- whose searches did not fit, beside one whose search did, is judged like any case above T. A form
-- whose walks did not all read graphs built as specified, or whose judged queries were not all
-- judged (a run whose judged queries all have no passing row is unjudged), is invalid: the check
-- could not measure it, which is not a recall miss. The judged queries must meet the floor. A form
-- with a marked query whose raised-cap control kept its mark gets no pass and goes to the architect,
-- as no_proof. A form whose 20 answers all carry filter_budget has no judged query and no verdict of
-- its own ('posted' here, never printed). Otherwise some control must miss the floor: the first
-- control that misses decides, and its depth prints. A form whose controls meet the floor all the
-- way down to L = D = 10 has no proof and gives no pass. walked, exact, no_graph, other_graph,
-- graph_read and queries_walked keep v1's meanings for the K line (queries_walked: the queries with
-- at least one walked slice; a code read is not a walk); the verdict reads the slices each form
-- walked (walked_here).
create view meaning_recall.mr_label as
select v.*,
       case when v.cut_failed then 'invalid'
            when v.t_required and not v.case_fits then 'invalid'
            when v.no_graph_here > 0 or v.other_graph_here > 0 or v.graph_read_here < v.need_plan then 'invalid'
            when v.posted_n < 20 and (v.judged <> 20 - v.posted_n or v.run_floor = 'unjudged' or v.ctl_unjudged > 0) then 'invalid'
            when v.posted_n < 20 and v.run_floor = 'missed' then 'miss'
            when v.stays_n > 0 or v.cuts_n > 0 then 'no_proof'
            when v.posted_n = 20 then 'posted'
            when v.ctl_floor = 'missed' then 'pass'
            else 'no_proof' end as verdict
  from (select w.*, coalesce(bool_or(w.fit_searches > 0) over (partition by w.kind, w.fcase), false) as case_fits
  from (select k.kind, k.ord, k.t, k.cap, cs.fcase, cs.cord, cs.tscope, f.form, f.ford, k.crossover, k.default_rows, u.l, u.d, u.ef,
               g.walked, g.exact, g.no_graph, g.other_graph, g.graph_read,
               g.no_graph_here, g.other_graph_here, g.graph_read_here, g.need_plan,
               coalesce((select x.cut_after > 0 from meaning_recall.mr_cut x where x.kind = k.kind), true) as cut_failed,
               coalesce((select p.n from meaning_recall.mr_posted p where p.kind = k.kind and p.fcase = cs.fcase and p.form = f.form), 0) as posted_n,
               (select count(*) from meaning_recall.mr_raise x
                 where x.kind = k.kind and x.fcase = cs.fcase and x.form = f.form and x.stays) as stays_n,
               (select count(*) from meaning_recall.mr_raise x
                 where x.kind = k.kind and x.fcase = cs.fcase and x.form = f.form and x.path = 'cut') as cuts_n,
               cs.fcase like '%\_t' as t_required,
               (select count(*) from (select sl.qi from meaning_recall.mr_slicelog sl
                                       where sl.kind = k.kind and sl.fcase = cs.fcase and sl.form = f.form and sl.pass is not null
                                       group by sl.qi having bool_and(sl.how = 'read_codes')) z) as fit_searches,
               case when k.t is null or cs.fcase = 'none' then null
                    when exists (select 1 from meaning_recall.mr_slicelog sl
                                  where sl.kind = k.kind and sl.fcase = cs.fcase and sl.form = f.form and sl.pass is not null
                                  group by sl.qi having bool_and(sl.how = 'read_codes')) then 'at_or_below_t'
                    when exists (select 1 from meaning_recall.mr_slicelog sl where sl.kind = k.kind and sl.fcase = cs.fcase
                                    and sl.form = f.form and sl.pass = 'reached_r') then 'pass_reached_r'
                    when exists (select 1 from meaning_recall.mr_slicelog sl where sl.kind = k.kind and sl.fcase = cs.fcase
                                    and sl.form = f.form and sl.t_count > k.t) then 'above_t'
                    else 'no_slice_above_bound' end as t_class,
               (select count(*) from meaning_recall.mr_item i
                 where i.kind = k.kind and i.fcase = cs.fcase and i.form = f.form and i.step = 0) as queries,
               coalesce(run.queries, 0) as judged, run.mean, run.lowest, coalesce(run.floor, 'unjudged') as run_floor,
               (select count(*) from meaning_recall.mr_item i
                 where i.kind = k.kind and i.fcase = cs.fcase and i.form = f.form and i.step = 0 and i.walks > 0) as queries_walked,
               (select max(i.step) from meaning_recall.mr_item i
                 where i.kind = k.kind and i.fcase = cs.fcase and i.form = f.form) as last_step,
               (select count(*) from meaning_recall.mr_control c
                 where c.kind = k.kind and c.fcase = cs.fcase and c.form = f.form and c.floor = 'unjudged') as ctl_unjudged,
               ctl.control, ctl.variant as ctl_variant, ctl.step as ctl_step, ctl.l as ctl_l, ctl.d as ctl_d, ctl.ef as ctl_ef,
               ctl.mean as ctl_mean, ctl.lowest as ctl_lowest, ctl.floor as ctl_floor
          from meaning_recall.mr_kind k
          join (select kind, fcase, tscope,
                       case fcase when 'none' then 1 when 'status' then 2 when 'author' then 3 when 'written' then 4
                                  when 'status_t' then 5 when 'author_t' then 6 else 7 end as cord
                  from meaning_recall.mr_case) cs on cs.kind = k.kind
         cross join (values ('every', 1), ('one', 2)) as f(form, ford)
          join meaning_recall.mr_run u on u.kind = k.kind and u.fcase = cs.fcase and u.form = f.form and u.step = 0
          left join meaning_recall.mr_ladder run on run.kind = k.kind and run.fcase = cs.fcase and run.form = f.form
                                                and run.step = 0 and run.variant = 'run'
          left join lateral (select c.* from meaning_recall.mr_control c
                              where c.kind = k.kind and c.fcase = cs.fcase and c.form = f.form
                              order by c.floor = 'missed' desc, case when c.floor = 'missed' then c.cstep else -c.cstep end
                              limit 1) ctl on true
         cross join lateral (
           select count(*) filter (where s.walked) as walked,
                  count(*) filter (where not s.walked) as exact,
                  count(*) filter (where s.walked and not s.graph_ok) as no_graph,
                  count(*) filter (where s.walked and s.graph_ok and not s.def_ok) as other_graph,
                  count(*) filter (where s.walked and s.graph_ok and s.def_ok and pl.ok) as graph_read,
                  count(*) filter (where sl.no_graph) as no_graph_here,
                  count(*) filter (where sl.other_graph) as other_graph_here,
                  count(*) filter (where sl.walked_here) as need_plan,
                  count(*) filter (where sl.walked_here and pl.ok) as graph_read_here
             from meaning_recall.mr_slice s
             left join lateral (select bool_or(x.how = 'no_graph') as no_graph, bool_or(x.how = 'other_graph') as other_graph,
                                       bool_or(x.how like 'walked%' or x.how = 'read_exactly_short') as walked_here
                                  from meaning_recall.mr_slicelog x
                                 where x.kind = s.kind and x.fcase = cs.fcase and x.form = f.form and x.project_key = s.project_key) sl on true
             left join lateral (select bool_or(p.ok) as ok from meaning_recall.mr_plan p
                                 where p.kind = s.kind and p.fcase = cs.fcase and p.project_key = s.project_key) pl on true
            where s.kind = k.kind
              and (f.form = 'every' or s.project_key = cs.tscope
                   or (cs.tscope is null and s.project_key in (select q.project_key from meaning_recall.mr_query q where q.kind = k.kind)))) g) w) v;

-- The forms that walk in control round n: those with no verdict yet (the counted run met the floor
-- and no control has missed it, and no marked query kept its mark), whose step n - 1 walked, and
-- that have a step n.
create function meaning_recall.mr_pending(n int) returns text language sql stable as $$
  select format('P|%s|%s', n, coalesce(string_agg(l.kind || ':' || l.fcase || ':' || l.form, ',' order by l.ord, l.cord, l.ford), ''))
    from meaning_recall.mr_label l
   where l.verdict = 'no_proof' and l.stays_n = 0 and l.cuts_n = 0 and l.last_step = n - 1
     and exists (select 1 from meaning_recall.mr_run r
                  where r.kind = l.kind and r.fcase = l.fcase and r.form = l.form and r.step = n)
$$;

insert into meaning_recall.mr_mark values ('setup end', clock_timestamp());
commit;

\elif :phase_owners

-- Under the check's snapshot, after the export and before the walks: spec v33's pass, for each
-- filtered document and comment case. It reads search_items (the item's project, issue, author and
-- written time) and, for status, the project's issues in that status; it lists the items that pass,
-- each with its project and whether it is live, and counts per project the live rows it reads:
-- search_items rows of comments not deleted and of documents with no deletion mark, and for status
-- the issue rows (R counts them, "The count"; the v33 review record, round 4). Deleted items do not
-- count in a slice's passing count either; the list keeps them, since the walks and the exact side
-- leave out the arm's live tests (section 3.7) and the code reads keep to the exact side. The walk
-- sessions' snapshot hides rows committed after it, their own temp tables included, so the lists
-- reach them as a script of COPY data that each walk session reads inside its snapshot's
-- transaction (-v owners_file, a path that the wrapper names and deletes).
\if :{?owners_file}
\else
  do $$ begin raise exception 'refusing: run through meaning-recall-check.sh, which sets -v owners_file'; end $$;
\endif
begin isolation level repeatable read;
set transaction snapshot :'snap';
insert into meaning_recall.mr_mark values ('owners start', clock_timestamp());
create temp table mr_passrows (kind text, fcase text, project_key text, n bigint) on commit drop;
do $own$
declare
  k record;
  c record;
  tests text;
  ors text;
begin
  for k in select * from meaning_recall.mr_kind where t is not null order by ord loop
    select string_agg(format('case when true%s then %L end', x.pred, x.fcase), ', ' order by x.fcase),
           string_agg(format('(true%s)', x.pred), ' or ' order by x.fcase)
      into tests, ors
      from meaning_recall.mr_case x where x.kind = k.kind and x.fcase <> 'none';
    execute format('insert into meaning_recall.mr_own (kind, fcase, okey, project_key, live) '
                   || 'select %L, f.fcase, o.okey, o.project_key, %s '
                   || 'from (select si.id as okey, si.project_key, i.status as f_status, si.author as f_author, si.written_at as f_written '
                   || 'from public.search_items si left join public.issues i on i.key = si.issue_key '
                   || 'where si.kind = %L and si.project_key is not null) o '
                   || 'cross join lateral unnest(array_remove(array[%s], null)) as f(fcase) where %s',
                   k.kind,
                   case k.kind when 'comment_block'
                        then 'not exists (select 1 from public.comments c where c.id = o.okey::uuid and c.deleted_at is not null)'
                        else 'not exists (select 1 from public.artifact_deletions d where d.artifact_id = o.okey::uuid and d.deleted_at is not null)' end,
                   k.si_kind, tests, ors);
    insert into pg_temp.mr_passrows
    select o.kind, o.fcase, o.project_key, count(*) from meaning_recall.mr_own o where o.kind = k.kind and o.live group by 1, 2, 3;
    for c in select x.fcase, x.pred from meaning_recall.mr_case x where x.kind = k.kind and x.fcase in ('status', 'status_t') loop
      execute format('insert into pg_temp.mr_passrows select %L, %L, o.project_key, count(*) '
                     || 'from (select i.project_key, i.status as f_status, null::jsonb as f_author, null::timestamptz as f_written '
                     || 'from public.issues i) o where o.project_key is not null%s group by 3', k.kind, c.fcase, c.pred);
    end loop;
  end loop;
end
$own$;
\o :owners_file
select 'copy pg_temp.w_own (kind, fcase, okey, project_key, live) from stdin;';
copy (select kind, fcase, okey, project_key, live from meaning_recall.mr_own) to stdout;
select '\.';
select 'copy pg_temp.w_passrows (kind, fcase, project_key, n) from stdin;';
copy (select kind, fcase, project_key, sum(n) from pg_temp.mr_passrows group by 1, 2, 3) to stdout;
select '\.';
\o
insert into meaning_recall.mr_note select 'owners listed', count(*) from meaning_recall.mr_own;
insert into meaning_recall.mr_mark values ('owners end', clock_timestamp());
commit;

\elif :phase_raise

-- After the counted walks, outside the snapshot, which hides their rows: the raised-cap control's
-- items, one line of kind:case:form:query:project, comma-separated, largest slice first. Each is a
-- slice where the first marked query of its kind, case and form (the least qi, the pick's
-- hashtext order) was marked (Verification v57). The wrapper passes the line to the raise round.
select coalesce(string_agg(format('%s:%s:%s:%s:%s', g.kind, g.fcase, g.form, g.qi, g.project_key), ','
                           order by s.copies desc, g.kind, g.fcase, g.form, g.project_key), '')
  from meaning_recall.mr_slicelog g
  join (select i.kind, i.fcase, i.form, min(i.qi) as qi from meaning_recall.mr_item i
         where i.step = 0 and i.marked group by i.kind, i.fcase, i.form) f using (kind, fcase, form, qi)
  join meaning_recall.mr_slice s using (kind, project_key)
 where g.marked;

\elif :phase_exact

select value as workers from meaning_recall.mr_param where name = 'workers' \gset
set max_parallel_workers_per_gather = :workers;

-- Each query's bounds, per case: te, the farthest of its counted every-project run's rows, and tp,
-- the farthest of both counted runs' rows, for the rows of its own project; each plus 1e-6 for any
-- rounding between the two computations. A counted run marked filter_budget that holds fewer than
-- 100 rows does not bound its exact top 100, so its form's bound opens to 2 + 1e-6, past every
-- cosine distance: the pass keeps every row that passes the case in its scope, so the recall that
-- the post gives for that marked query is exact (Verification v56). Controls need no bound: their
-- rows count only where they fall in the exact top k, which lies within these.
begin;
analyze meaning_recall.mr_top;
analyze meaning_recall.mr_item;
insert into meaning_recall.mr_tau
select z.kind, z.fcase, z.qi,
       case when z.open_every then 2 else z.te end + 1e-6,
       case when z.open_every or z.open_one then 2 else greatest(z.te, z.tp) end + 1e-6
  from (select i.kind, i.fcase, i.qi,
               max(t.dmax) filter (where i.form = 'every') as te, max(t.dmax) filter (where i.form = 'one') as tp,
               coalesce(bool_or(i.marked and t.n < 100) filter (where i.form = 'every'), false) as open_every,
               coalesce(bool_or(i.marked and t.n < 100) filter (where i.form = 'one'), false) as open_one
          from meaning_recall.mr_item i
          cross join lateral (select max(t.d) as dmax, count(*) as n from meaning_recall.mr_top t
                               where t.kind = i.kind and t.fcase = i.fcase and t.form = i.form and t.qi = i.qi
                                 and t.step = 0 and t.variant = 'run') t
         where i.step = 0
         group by i.kind, i.fcase, i.qi) z;
analyze meaning_recall.mr_tau;

create temp table mr_sql (name text primary key, sql text not null) on commit drop;

-- The exact passes. A row is kept for a query when it lies within the case's te, or within tp if it
-- is of the query's project. Every counted run's rows lie within its bound, so at least 100 rows do
-- (or every row that qualifies, where fewer do), and the exact top 100 over every project, or over
-- the query's project, is the top 100 of those kept: each pass is exact, and reads each row once
-- instead of once per query. The exact sets are over every row, whenever it was embedded.
-- The unfiltered pass reads every vector of the five kinds; its comparisons are a filter of
-- constants on the scan itself, so the workers that read the rows compare them, and only kept rows
-- reach the leader. A filter on an OFFSET 0 subquery stays above the Gather, and so does a lateral
-- join to the queries, which would leave every comparison to the leader. In shape A each comparison
-- reads the vector from TOAST again, from shared buffers.
insert into pg_temp.mr_sql (name, sql)
select 'exact', format($f$create temp table mr_cand as
select v.kind, v.project_key, v.id, v.model, v.embedding
  from public.meaning_vectors v
 where v.kind = any(%L::text[]) and v.project_key = any(%L::text[])
   and (v.kind not in ('document_block', 'comment_block') or v.document_bits is not null or v.comment_bits is not null)
   and case v.kind %s end$f$,
       (select array_agg(kind order by ord) from meaning_recall.mr_kind),
       (select array_agg(distinct s.project_key order by s.project_key) from meaning_recall.mr_slice s),
       coalesce(string_agg(format('when %L then %s', f.kind, f.test), ' '), 'when null then false'))
  from (select q.kind,
               string_agg(format('(v.embedding operator(public.<=>) %L::public.halfvec(1536)) <= (case when v.project_key = %L then %s else %s end)',
                                 q.embedding::text, q.project_key, coalesce(t.tp, -1), coalesce(t.te, -1)), ' or ' order by q.qi) as test
          from meaning_recall.mr_query q
          join meaning_recall.mr_tau t on t.kind = q.kind and t.qi = q.qi and t.fcase = 'none'
         group by q.kind) f;

-- The filtered pass: per kind, the copies whose owner passes one of the kind's filtered cases,
-- joined to those owners, which are few; a copy is compared only with its passing cases' queries, in
-- a test that names the owner, so it runs after the join and reads only those copies' vectors.
-- passes lists the cases a copy passes.
do $fsql$
declare
  k record;
  c record;
  p text[];
  t text[];
  names text[];
  cmp text;
  keys text[];
  parts text[] := '{}';
begin
  select array_agg(distinct project_key order by project_key) into keys from meaning_recall.mr_slice;
  for k in select * from meaning_recall.mr_kind order by ord loop
    p := '{}';
    t := '{}';
    names := '{}';
    for c in select x.fcase, x.tscope, '(' || substr(x.pred, 6) || ')' as test from meaning_recall.mr_case x
              where x.kind = k.kind and x.fcase <> 'none' order by x.fcase loop
      select string_agg(format('(v.embedding operator(public.<=>) %L::public.halfvec(1536)) <= (case when v.project_key = %L then %s else %s end)',
                               q.embedding::text, coalesce(c.tscope, q.project_key), coalesce(x.tp, -1), coalesce(x.te, -1)), ' or ' order by q.qi)
        into cmp
        from meaning_recall.mr_query q join meaning_recall.mr_tau x on x.kind = q.kind and x.qi = q.qi and x.fcase = c.fcase
       where q.kind = k.kind;
      names := names || c.fcase;
      p := p || c.test;
      t := t || case when cmp is null or c.test = '(false)' then 'false'
                     else '(case when ' || c.test || ' then (' || cmp || ') else false end)' end;
    end loop;
    if exists (select 1 from unnest(p) x where x <> '(false)') then
      parts := parts || format($f$select %L::text as kind, v.project_key, v.id, v.model, v.embedding,
       array_remove(array[%s], null) as passes
  from public.meaning_vectors v
  join (select * from (select %s as okey, %s as f_status, %s as f_author, %s as f_written from %s) o
         where %s) o on o.okey = %s
 where v.kind = %L and v.project_key = any(%L::text[])
   and (v.kind not in ('document_block', 'comment_block') or v.document_bits is not null or v.comment_bits is not null)
   and (%s)$f$,
        k.kind,
        (select string_agg(format('case when %s then %L end', p[i], names[i]), ', ') from generate_subscripts(p, 1) i),
        k.owner_key, k.status, k.author, k.written, k.owner_from,
        array_to_string(p, ' or '), k.vkey,
        k.kind, keys,
        array_to_string(t, ' or '));
    end if;
  end loop;
  insert into pg_temp.mr_sql values ('filtered', 'create temp table mr_fcand as '
    || coalesce(nullif(array_to_string(parts, ' union all '), ''),
                'select null::text as kind, null::text as project_key, null::text as id, null::text as model, '
                || 'null::public.halfvec(1536) as embedding, null::text[] as passes where false'));
end
$fsql$;

-- Each pass runs under EXPLAIN ANALYZE, which runs it, so it makes its table, and reports the
-- workers planned and launched; TIMING OFF keeps the clock reads out of every row. The passes are
-- carried into the snapshot's transaction as text, since rows written after the snapshot are not
-- visible in it.
select max(z.pass_do) filter (where z.name = 'exact') as exact_do, max(z.pass_do) filter (where z.name = 'filtered') as filtered_do
  from (select s.name, format('do %L', format($b$
declare
  plan text;
begin
  insert into meaning_recall.mr_mark values (%L || ' start', clock_timestamp());
  execute 'explain (analyze, timing off, format json) ' || %L into plan;
  insert into meaning_recall.mr_note values
    (%L || ' workers planned', (select coalesce(max(m[1]::bigint), 0) from regexp_matches(plan, '"Workers Planned": ([0-9]+)', 'g') m)),
    (%L || ' workers launched', (select coalesce(max(m[1]::bigint), 0) from regexp_matches(plan, '"Workers Launched": ([0-9]+)', 'g') m));
  insert into meaning_recall.mr_mark values (%L || ' end', clock_timestamp());
end
$b$, x.label, s.sql, x.label, x.label, x.label)) as pass_do
          from pg_temp.mr_sql s join (values ('exact', 'exact'), ('filtered', 'filtered exact')) x(name, label) using (name)) z
\gset
commit;

begin isolation level repeatable read;
set transaction snapshot :'snap';
set local parallel_setup_cost = 0;
set local parallel_tuple_cost = 0;
select sql from (values (1, :'exact_do'), (2, :'filtered_do')) x(o, sql) order by o \gexec
commit;

-- The rows the passes kept, matched to their own kind's queries, per case, by the same distance and
-- bounds; then, per form, the rows within the bounds, ranked.
begin;
create temp table mr_s as
select q.kind, 'none'::text as fcase, q.qi, c.project_key, c.id, c.embedding operator(public.<=>) q.embedding as d
  from pg_temp.mr_cand c
  join meaning_recall.mr_query q on q.kind = c.kind and q.model = c.model and (q.project_key, q.id) <> (c.project_key, c.id)
  join meaning_recall.mr_tau t on t.kind = q.kind and t.fcase = 'none' and t.qi = q.qi
 where (c.embedding operator(public.<=>) q.embedding) <= case when c.project_key = q.project_key then t.tp else t.te end
union all
select q.kind, f.fcase, q.qi, c.project_key, c.id, c.embedding operator(public.<=>) q.embedding
  from pg_temp.mr_fcand c
 cross join lateral unnest(c.passes) as f(fcase)
  join meaning_recall.mr_case mc on mc.kind = c.kind and mc.fcase = f.fcase
  join meaning_recall.mr_query q on q.kind = c.kind and q.model = c.model and (q.project_key, q.id) <> (c.project_key, c.id)
  join meaning_recall.mr_tau t on t.kind = q.kind and t.fcase = f.fcase and t.qi = q.qi
 where (c.embedding operator(public.<=>) q.embedding)
       <= case when c.project_key = coalesce(mc.tscope, q.project_key) then t.tp else t.te end;
insert into meaning_recall.mr_e (form, kind, fcase, qi, project_key, id, r)
select 'every', s.kind, s.fcase, s.qi, s.project_key, s.id,
       row_number() over (partition by s.kind, s.fcase, s.qi order by s.d, s.project_key, s.id)
  from pg_temp.mr_s s join meaning_recall.mr_tau t using (kind, fcase, qi)
 where s.d <= t.te
union all
select 'one', s.kind, s.fcase, s.qi, s.project_key, s.id,
       row_number() over (partition by s.kind, s.fcase, s.qi order by s.d, s.project_key, s.id)
  from pg_temp.mr_s s join meaning_recall.mr_query q using (kind, qi) join meaning_recall.mr_case mc using (kind, fcase)
 where s.project_key = coalesce(mc.tscope, q.project_key);
analyze meaning_recall.mr_e;
analyze meaning_recall.mr_short;
insert into meaning_recall.mr_mark values ('match end', clock_timestamp());
commit;

select meaning_recall.mr_pending(:'round'::int);

\elif :phase_next

begin;
analyze meaning_recall.mr_top;
analyze meaning_recall.mr_item;
commit;
select meaning_recall.mr_pending(:'round'::int);

\elif :phase_report

select '[0]'::public.halfvec is not null as vector_loaded \gset
begin;
analyze meaning_recall.mr_top;
analyze meaning_recall.mr_item;
analyze meaning_recall.mr_short;
analyze meaning_recall.mr_slicelog;
create temp table mr_l on commit drop as select * from meaning_recall.mr_label;
create temp table mr_r on commit drop as select * from meaning_recall.mr_result;

select format('M|head|%s|main|%s|multiple|%s|version|%s',
              (select value from meaning_recall.mr_param where name = 'head'),
              (select value from meaning_recall.mr_param where name = 'main'),
              (select value from meaning_recall.mr_param where name = 'multiple'), :'version');

select format('N|%s|%s', k.kind, (select coalesce(sum(s.copies), 0) from meaning_recall.mr_slice s where s.kind = k.kind))
  from meaning_recall.mr_kind k order by k.ord;

select format('H|%s|%s|%s|%s', x.kind, x.cut_pick, x.cut_sample, x.cut_after)
  from meaning_recall.mr_cut x join meaning_recall.mr_kind k using (kind)
 order by k.ord;

select format('F|%s|%s|%s|%s|%s|%s|%s|%s', c.kind, c.fcase, c.sample_rows, c.sample_pass, coalesce(k.t::text, ''),
              case when k.t is null then ''
                   else coalesce((select max(g.t_count) from meaning_recall.mr_slicelog g
                                   where g.kind = c.kind and g.fcase = c.fcase)::text, '') end,
              coalesce(c.tested::text, ''),
              coalesce((select s.sno::text from meaning_recall.mr_slice s where s.kind = c.kind and s.project_key = c.tscope), ''))
  from meaning_recall.mr_case c join meaning_recall.mr_kind k using (kind)
 where c.fcase <> 'none'
 order by k.ord, c.fcase;

-- A filter with no value at or below T on this copy: each walked slice's smallest passing count
-- found, by the slice's rank; T + 1 means more than T, and - that no value counted passed a row there.
-- For status every value is counted in each slice. An empty list: the kind has no slice above its bound.
select format('B|%s|%s|no_value|%s|%s|%s', n.kind, n.filter, k.t, n.tested,
              (select string_agg(s.sno || ':' || coalesce(x.n::text, '-'), ',' order by s.sno)
                 from meaning_recall.mr_novalue_slice x join meaning_recall.mr_slice s using (kind, project_key)
                where x.kind = n.kind and x.filter = n.filter))
  from meaning_recall.mr_novalue n join meaning_recall.mr_kind k using (kind)
 order by k.ord, n.filter;

select format('R|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', r.kind, r.fcase, r.form, r.qi,
              r.hits, r.k, r.merge_rows, r.merge_found, r.within_bound, r.shorts, r.short_exact,
              case when l.t is null or r.fcase = 'none' then '' else coalesce(r.marked, false)::int::text end,
              case when l.t is null or r.fcase = 'none' then '' else r.codes::text end)
  from pg_temp.mr_r r join pg_temp.mr_l l using (kind, fcase, form)
 where r.step = 0 and r.variant = 'run'
 order by l.ord, l.cord, l.ford, r.qi;

-- The control that decides a pass or a no_proof, query by query; none where the raised-cap control
-- decided (its L lines name the slice).
select format('C|%s|%s|%s|%s|%s|%s|%s|%s|%s', r.kind, r.fcase, r.form, l.control, r.qi, r.hits, r.k, r.merge_rows, r.shorts)
  from pg_temp.mr_r r join pg_temp.mr_l l using (kind, fcase, form)
 where r.step = l.ctl_step and r.variant = l.ctl_variant and l.verdict <> 'posted' and not r.posted
   and not (l.verdict = 'no_proof' and (l.stays_n > 0 or l.cuts_n > 0))
 order by l.ord, l.cord, l.ford, r.qi;

select format('D|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', c.kind, c.fcase, c.form, c.control, c.l, c.d, c.ef, c.queries,
              round(c.mean, 4), round(c.lowest, 2), c.floor)
  from meaning_recall.mr_control c join pg_temp.mr_l l using (kind, fcase, form)
 where l.verdict <> 'posted'
 order by l.ord, l.cord, l.ford, c.cstep;

-- Where a raised-cap control's mark stayed, or the guard cut one, and nothing outranks it (invalid or
-- miss), the form is no_proof and its control is raised_cap or raised_cap_cut, with no depth; reason
-- names it wherever a mark stayed (raised_cap) or, failing that, a cut happened (raised_cap_cut).
select format('K|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', kind, fcase, form, l, d, ef,
              crossover, walked, exact, no_graph, other_graph, graph_read, default_rows, judged, queries_walked,
              round(mean, 4), round(lowest, 2),
              case when rc then rcause else coalesce(control, '') end,
              case when rc then null else ctl_l end, case when rc then null else ctl_d end, case when rc then null else ctl_ef end,
              case when rc then null else round(ctl_mean, 4) end, case when rc then null else round(ctl_lowest, 2) end, verdict,
              case when t_class is null then '' else t::text end, case when t_class is null then '' else cap::text end,
              coalesce(t_class, ''), coalesce(rcause, ''))
  from (select l.*, l.verdict = 'no_proof' and (l.stays_n > 0 or l.cuts_n > 0) as rc,
               case when l.stays_n > 0 then 'raised_cap' when l.cuts_n > 0 then 'raised_cap_cut' end as rcause
          from pg_temp.mr_l l) l
 where verdict <> 'posted'
 order by ord, cord, ford;

-- The queries whose counted answer carries filter_budget, per form: posted with their recall, not
-- judged; and their raised-cap controls.
select format('A|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', l.kind, l.fcase, l.form, l.l, l.d, l.ef, l.t, l.cap,
              count(r.qi) filter (where r.judged), round(avg(r.hits::numeric / nullif(r.k, 0)) filter (where r.judged), 4),
              round(min(r.hits::numeric / nullif(r.k, 0)) filter (where r.judged), 2),
              l.posted_n,
              (select max(g.t_count) from meaning_recall.mr_slicelog g where g.kind = l.kind and g.fcase = l.fcase and g.form = l.form),
              (select count(*) from meaning_recall.mr_raise x where x.kind = l.kind and x.fcase = l.fcase and x.form = l.form),
              l.stays_n, l.cuts_n)
  from pg_temp.mr_l l
  join pg_temp.mr_r r on r.kind = l.kind and r.fcase = l.fcase and r.form = l.form and r.step = 0 and r.variant = 'run' and r.posted
 group by l.ord, l.cord, l.ford, l.kind, l.fcase, l.form, l.l, l.d, l.ef, l.t, l.cap, l.posted_n, l.stays_n, l.cuts_n
 order by l.ord, l.cord, l.ford;

-- Each raised-cap control: the slice, the raised walk's rows, the passing rows the raised pass counted
-- and how the slice was read. A mark that stays, or a cut, gives its form no pass and goes to
-- INFRA-7302's architect (Verification v57, approved with spec v34; the architect, 05:30Z).
select format('L|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', x.kind, x.fcase, x.form, x.qi, s.sno, s.copies, x.walk_rows, x.passing,
              coalesce(x.stays::int::text, ''), x.path)
  from meaning_recall.mr_raise x
  join meaning_recall.mr_slice s using (kind, project_key)
  join meaning_recall.mr_kind k using (kind)
 order by k.ord, x.fcase, x.form, x.qi, s.sno;

select format('Q|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', g.kind, g.fcase, g.form, g.qi, s.sno, s.copies, g.how,
              g.walk_rows, g.qualifying, g.probes, g.exact_ms, g.t_count, k.t,
              case when k.t is null or g.how not like 'walked_capped%' then '' else coalesce(g.marked, false)::int::text end,
              coalesce(g.pass, ''))
  from meaning_recall.mr_slicelog g
  join meaning_recall.mr_slice s using (kind, project_key)
  join meaning_recall.mr_kind k using (kind)
 where g.fcase <> 'none'
 order by k.ord, g.fcase, g.form, g.qi, s.sno;

select format('Z|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s', g.kind, g.fcase, g.form,
              count(*) filter (where g.how like 'walked%' or g.how = 'read_exactly_short'),
              count(*) filter (where g.how in ('walked_short_whole', 'walked_short_kept', 'read_exactly_short',
                                               'walked_capped_short_whole', 'walked_capped_filter_budget')),
              count(*) filter (where g.how in ('walked_short_whole', 'walked_capped_short_whole')),
              count(*) filter (where g.how = 'read_exactly_short'),
              count(*) filter (where g.how = 'read_exactly_bound'),
              round(coalesce(sum(g.exact_ms), 0) / 1000, 1), round(coalesce(max(g.exact_ms), 0)),
              count(*) filter (where g.how = 'read_codes'),
              count(*) filter (where g.how like 'walked_capped%'),
              count(*) filter (where g.marked))
  from meaning_recall.mr_slicelog g join meaning_recall.mr_kind k using (kind)
 where g.fcase <> 'none'
 group by k.ord, g.kind, g.fcase, g.form
 order by k.ord, g.fcase, g.form;

select format('O|%s|%s|%s|%s|%s|%s|%s|%s|%s', a.kind, a.fcase, a.form, a.mean, a.p95, a.max, w.mean, w.p95, w.max)
  from (select i.kind, i.fcase, i.form, round(avg(i.probes)) as mean,
               round(percentile_cont(0.95) within group (order by i.probes)) as p95, max(i.probes) as max
          from meaning_recall.mr_item i
         where i.fcase <> 'none' and i.step = 0
         group by i.kind, i.fcase, i.form) a
  left join (select g.kind, g.fcase, g.form, round(avg(g.probes)) as mean,
                    round(percentile_cont(0.95) within group (order by g.probes)) as p95, max(g.probes) as max
               from meaning_recall.mr_slicelog g
              where g.probes is not null and g.fcase <> 'none'
              group by g.kind, g.fcase, g.form) w using (kind, fcase, form)
  join meaning_recall.mr_kind k using (kind)
 order by k.ord, a.fcase, a.form;

select format('U|%s|%s|%s|%s|%s', l.kind, l.fcase, l.form,
              coalesce((select round(sum(i.seconds), 1) from meaning_recall.mr_item i
                         where i.kind = l.kind and i.fcase = l.fcase and i.form = l.form and i.step = 0), 0),
              coalesce((select round(sum(i.seconds), 1) from meaning_recall.mr_item i
                         where i.kind = l.kind and i.fcase = l.fcase and i.form = l.form and i.step > 0), 0))
  from pg_temp.mr_l l
 order by l.ord, l.cord, l.ford;

select format('W|%s|%s', name, value)
  from (select name, value from meaning_recall.mr_note
        union all
        select 'walk sessions', value::bigint from meaning_recall.mr_param where name = 'sessions') z
 order by name;

select format('S|%s|%s|%s|%s|%s|%s', current_setting('hnsw.max_scan_tuples'), current_setting('hnsw.scan_mem_multiplier'),
              (select setting from pg_settings where name = 'work_mem'), current_setting('max_parallel_workers'),
              current_setting('max_worker_processes'), current_setting('max_connections'));

-- Phase times: the setup, with its owner-table read and its choice of the cases at T inside it, each
-- walk round's wall time, the exact passes and the match, and the total.
select format('T|%s|%s', phase, seconds)
  from (select 1 as o, x.n, x.label as phase,
               round(extract(epoch from (select max(at) from meaning_recall.mr_mark where phase = x.label || ' end')
                                      - (select max(at) from meaning_recall.mr_mark where phase = x.label || ' start'))::numeric, 1) as seconds
          from (values (0, 'setup'), (1, 'owner read'), (2, 'cases at T'), (3, 'owners')) x(n, label)
        union all
        select 2, w.round, case when w.round = 0 then 'counted walks' when w.round = -1 then 'raised-cap controls'
                                else 'control walks ' || w.round end,
               round(extract(epoch from max(w.ended) - min(w.started))::numeric, 1)
          from meaning_recall.mr_worker w group by w.round
        union all
        select 3, 0, x.label,
               round(extract(epoch from (select max(at) from meaning_recall.mr_mark where phase = x.label || ' end')
                                      - (select max(at) from meaning_recall.mr_mark where phase = x.label || ' start'))::numeric, 1)
          from (values ('exact'), ('filtered exact')) x(label)
        union all
        select 4, 0, 'match',
               round(extract(epoch from (select max(at) from meaning_recall.mr_mark where phase = 'match end')
                                      - (select max(at) from meaning_recall.mr_mark where phase = 'filtered exact end'))::numeric, 1)
        union all
        select 5, 0, 'total',
               round(extract(epoch from clock_timestamp()
                                      - (select max(at) from meaning_recall.mr_mark where phase = 'setup start'))::numeric, 1)) z
 order by o, n, phase;

-- V in the architect's order (03:56Z), with no exception: miss, then invalid, then no_proof, then
-- pass. A kind whose pick took a row embedded at or after frozen_at has every form invalid, which
-- ranks after a miss. A posted form (every answer marked filter_budget) is not judged.
select format('V|%s', case when bool_or(verdict = 'miss') then 'miss'
                           when bool_or(verdict = 'invalid') then 'invalid'
                           when bool_or(verdict = 'no_proof') then 'no_proof'
                           else 'pass' end)
  from pg_temp.mr_l
 where verdict <> 'posted';
commit;

drop schema meaning_recall cascade;

\endif
