\set ON_ERROR_STOP on
set client_min_messages = warning;
set synchronous_commit = off;
set work_mem = '256MB';
set maintenance_work_mem = '1GB';

select :'step' = 'forms' as step_forms, :'step' = 'rows' as step_rows, :'step' = 'drop-facts' as step_drop_facts,
  :'step' = 'counts' as step_counts, :'step' = 'report' as step_report \gset

\if :step_forms

create function load_rows.sha(of text) returns text language sql immutable
  return left(encode(sha256(convert_to(of, 'UTF8')), 'hex'), 40);

create table load_rows.pieces (piece integer primary key, body text storage plain not null);
select setseed(0.5);
insert into load_rows.pieces
select piece, left(string_agg(words[1 + floor(random() * 4000)::integer], ' '), 2000)
from (select array_agg(translate(substr(md5(n::text), 1, 3 + n % 7), '0123456789', 'ghijklmnop')) as words from generate_series(1, 4000) n) vocabulary,
  generate_series(0, 4999) piece, generate_series(1, 400)
group by piece;
analyze load_rows.pieces;

create function load_rows.words(seed bigint, length integer) returns text language sql stable
  return (select left(string_agg(body, '' order by piece), length) from load_rows.pieces
    where piece between seed % 4800 and seed % 4800 + (length - 1) / 2000);

create table load_rows.placed as
select issue_number::integer, check_number::integer, names_ci = 1 as names_ci, after_merge = 1 as after_merge,
  case when in_the_document_now = 1 then
    row_number() over (partition by issue_number, in_the_document_now order by names_ci, after_merge, check_number) end as place,
  results::integer, commits::integer, not_pass::integer, pictures::integer,
  observed_bytes, run_bytes, control_bytes
from load_rows.checks;
create index on load_rows.placed (issue_number);
analyze load_rows.placed;

create table load_rows.issue_forms as
select i.issue_number::integer, dense_rank() over (order by f.checks, f.after_merge, f.names_ci)::integer as form, f.checks, f.after_merge, f.names_ci
from load_rows.issues i
cross join lateral (
  select count(*)::integer as checks, count(*) filter (where p.after_merge)::integer as after_merge, count(*) filter (where p.names_ci)::integer as names_ci
  from load_rows.placed p where p.issue_number = i.issue_number and p.place is not null
) f;

create table load_rows.forms as
select distinct form, checks, after_merge, names_ci, null::text as issue_key, null::uuid as artifact_id from load_rows.issue_forms;

create view load_rows.form_documents as
select form, '# Verification' || E'\n\nThis document has had 0 edits.\n' || coalesce((
  select string_agg(format(E'\n:::check{#c-%s%s negative_control="%s"}\n%s\n:::\n', place,
    case when place > checks - names_ci then format(' ci_check="job-%s"', 1 + (place - checks + names_ci - 1) % 41)
      when place > checks - names_ci - after_merge then ' when="after_merge"' else '' end,
    load_rows.words(form * 1000 + place, 120), load_rows.words(form * 1000 + place + 500, 1700)), '' order by place)
  from generate_series(1, checks) place), '') as markdown
from load_rows.forms;

\endif

\if :step_rows

begin;
set local session_replication_role = replica;

update projects set default_repo = 'acme/widgets' where key = 'E2E';

create table load_rows.made as
select i.issue_number::integer, f.form, copy, base + (copy - 1) * lines + i.issue_number::integer as number,
  'E2E-' || base + (copy - 1) * lines + i.issue_number::integer as key,
  md5('document/' || copy || '/' || i.issue_number)::uuid as document, forms.artifact_id as source_document, forms.issue_key as source_key,
  i.is_open = 1 as open, i.names_repository = 1 as names_repository, i.has_parent = 1 as has_parent,
  now() - i.age_days * interval '1 day' - interval '2 hours' as created_at,
  now() - i.closed_days * interval '1 day' - interval '2 hours' as closed_at,
  now() - coalesce(i.hours_since_oldest, 0) * interval '1 hour' - interval '2 hours' as oldest_at,
  now() - coalesce(i.hours_since_newest, 0) * interval '1 hour' - interval '2 hours' as newest_at,
  coalesce(r.results, 0) as results, coalesce(greatest(i.result_commits, r.most_commits), 0)::integer as commits,
  i.results_naming_repository::integer as naming_repository, i.retractions::integer as retractions,
  i.pulls::integer as pulls, i.pulls_open::integer as pulls_open, i.pulls_merged::integer as pulls_merged,
  case when i.pulls_open > 0 or i.pulls_merged = 0 then i.pulls else i.pulls_merged end::integer as newest_pull,
  f.names_ci > 0 as names_ci, i.reads_results::integer as reads
from load_rows.issues i
join load_rows.issue_forms f using (issue_number)
join load_rows.forms forms using (form)
left join (select issue_number, sum(results)::integer as results, max(commits) as most_commits from load_rows.placed group by issue_number) r using (issue_number)
cross join (select max(issue_number)::integer as lines from load_rows.issues) l
cross join (select (1 + max(number) / 1000) * 1000 as base from issues where project_key = 'E2E') b
cross join generate_series(1, :multiple) copy;
create unique index on load_rows.made (key);
create index on load_rows.made (issue_number);
analyze load_rows.made;

insert into issues (key, project_key, number, title, status, parent_key, created_by, created_at, updated_at, closed_at, last_seq, rank, repo)
select m.key, 'E2E', m.number, 'Made issue ' || m.number, case when m.open then 'in_progress' else 'done' end, p.key,
  source.created_by, m.created_at, m.newest_at, case when not m.open then coalesce(m.closed_at, m.newest_at) end, 1,
  'm' || lpad(m.number::text, 9, '0'), case when m.names_repository then 'acme/widgets' end
from load_rows.made m
join issues source on source.key = m.source_key
cross join (select array_agg(issue_number order by issue_number) as roots from load_rows.issues where has_parent = 0) r
left join load_rows.made p on m.has_parent and p.copy = m.copy and p.issue_number = r.roots[1 + m.issue_number % cardinality(r.roots)]
order by m.created_at, m.number;
update projects set next_number = (select max(number) + 1 from issues where project_key = 'E2E') where key = 'E2E';

do $copy$
declare
  copied text;
  names text;
  held text;
begin
  foreach copied in array array['artifacts', 'artifact_versions', 'doc_updates', 'doc_snapshots', 'doc_checkpoints',
    'document_blocks', 'document_block_versions', 'document_block_texts', 'document_indexed_versions'] loop
    select string_agg(quote_ident(attname), ', ' order by attnum), string_agg(case
        when attname = 'artifact_id' or copied = 'artifacts' and attname = 'id' then 'm.document'
        when attname = 'id' then 'md5(m.key || s.id::text)::uuid'
        when attname = 'issue_key' then 'm.key'
        when attname = 'ref_key' then 'replace(s.ref_key, m.source_key, m.key)'
        -- A stored text is served only where doc_update_row is the xmin of the document's newest doc_updates row.
        when attname = 'doc_update_row' then 'case when s.doc_update_row is not null then pg_current_xact_id()::xid::text end'
        else 's.' || quote_ident(attname) end, ', ' order by attnum)
      into names, held
      from pg_attribute where attrelid = copied::regclass and attnum > 0 and not attisdropped and attgenerated = '';
    execute format('insert into %I (%s) select %s from load_rows.made m join %I s on s.%I = m.source_document', copied, names, held, copied,
      case when copied = 'artifacts' then 'id' else 'artifact_id' end);
  end loop;
end
$copy$;

create temp table line_checks on commit drop as
select p.issue_number, coalesce('c-' || p.place, 'gone-' || p.check_number) as block_id, coalesce(b.changed_version, 1) as version,
  coalesce(b.text_sha256, encode(sha256(convert_to('gone/' || p.issue_number || '/' || p.check_number, 'UTF8')), 'hex')) as sha256,
  p.results, p.commits, p.not_pass, p.pictures, row_number() over checks as nth,
  sum(p.results) over checks - p.results as results_before,
  sum(p.commits) over checks - p.commits as commits_before,
  sum(p.commits - 1) over checks - (p.commits - 1) as older_before,
  m.commits as pool, sum(p.commits - 1) over (partition by p.issue_number) >= m.commits - 1 as share_newest,
  round(p.observed_bytes / p.results)::integer as observed, round(p.run_bytes / p.results)::integer as run,
  round(p.control_bytes / p.results)::integer as control
from load_rows.placed p
join load_rows.made m on m.issue_number = p.issue_number and m.copy = 1
left join document_blocks b on b.artifact_id = m.source_document and b.block_id = 'c-' || p.place
where p.results > 0
window checks as (partition by p.issue_number order by p.check_number);

create temp table line_results on commit drop as
select c.issue_number, c.block_id, c.version, c.sha256, c.observed, c.run, c.control, c.pool,
  (c.results_before + r)::integer as ordinal, r > c.results - c.not_pass as failed, r <= c.pictures as pictured,
  c.nth * interval '20 seconds' + (r - 1) / c.commits * interval '1 minute' as after_commit,
  case when not c.share_newest then (c.commits_before + (r - 1) % c.commits) % c.pool
    when (r - 1) % c.commits = 0 then c.pool - 1
    else (c.older_before + (r - 1) % c.commits - 1) % (c.pool - 1) end::integer as place
from line_checks c cross join lateral generate_series(1, c.results) r;
create index on line_results (issue_number);
analyze line_results;

select exists (select 1 from information_schema.columns where table_name = 'check_results' and column_name = 'recorded_at') as has_recorded_at \gset
insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, surface,
  run, observed, commit_sha, negative_control, failed, verdict, screenshots, session, actor, created_at, commit_repo
  \if :has_recorded_at
  , recorded_at
  \endif
)
select md5('result/' || key || '/' || ordinal)::uuid, key, key, document, block_id, version, sha256, 'tester', 'api',
  substr(words, observed + 1, run), left(words, observed),
  load_rows.sha(case when place = pool - 1 and newest_pull > 0 then 'head/' || key || '/' || newest_pull else 'commit/' || key || '/' || place end),
  substr(words, observed + run + 1), failed::integer, case when failed then 'fail' else 'pass' end,
  case when pictured then array['https://example.com/' || key || '/' || ordinal || '.png'] else '{}' end,
  md5('session/' || key || '/' || place)::uuid::text, jsonb_build_object('kind', 'session', 'id', md5('session/' || key || '/' || place)::uuid::text),
  at, case when ordinal <= naming_repository then 'acme/widgets' end
  \if :has_recorded_at
  , at
  \endif
from (
  select r.*, m.key, m.number, m.document, m.newest_pull, m.naming_repository,
    m.newest_at - (m.newest_at - m.oldest_at) * ((r.pool - 1 - r.place)::float8 / greatest(r.pool - 1, 1)) + r.after_commit as at
  from line_results r join load_rows.made m using (issue_number)
  order by at, m.number, r.ordinal
) result
cross join lateral (select (number::bigint * 7919 + ordinal * 104729::bigint) % 4800 as first_piece) cut
cross join lateral (
  -- The body of load_rows.words: a call here is evaluated once for each use of its text.
  select left(string_agg(body, '' order by piece), observed + run + control) as words
  from load_rows.pieces where piece between first_piece and first_piece + (observed + run + control - 1) / 2000
) text;

insert into check_result_retractions (result_id, reason, session, actor, created_at)
select md5('result/' || m.key || '/' || ordinal)::uuid, load_rows.words(m.number + ordinal, 120), '', '{"kind": "user", "id": "alice"}', m.newest_at
from load_rows.made m cross join lateral generate_series(1, m.results) ordinal
where m.retractions > 0 and ordinal * 7919 % m.results < m.retractions;

create table load_rows.heads as
select 100 + row_number() over (order by at, key, nth) as number, key, names_ci, state, at, load_rows.sha('head/' || key || '/' || nth) as head_sha,
  case when state = 'merged' then load_rows.sha('merge/' || key || '/' || nth) else '' end as merge_sha
from (
  select m.key, m.names_ci, nth, case when nth <= m.pulls_merged then 'merged' when nth <= m.pulls - m.pulls_open then 'closed' else 'open' end as state,
    m.newest_at - greatest(m.newest_at - m.created_at, interval '1 hour') * ((m.pulls - nth)::float8 / m.pulls) as at
  from load_rows.made m cross join lateral generate_series(1, m.pulls) nth
) pull;

select exists (select 1 from information_schema.columns where table_name = 'pull_request_heads' and column_name = 'read_inputs_digest') as has_digest \gset
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at,
  attribution_rule, merge_commit_sha, merged_at, closed_at, opened_at, ci_read_sha, ci_read_whole_sha, attribution_complete
  \if :has_digest
  , read_inputs_digest
  \endif
)
select 'acme/widgets', number, head_sha, 'change-' || number, 'main', state, key, 'title', key || ': change',
  'https://github.com/acme/widgets/pull/' || number, at, now(), 2147483647, merge_sha, case when state = 'merged' then at end,
  case when state <> 'open' then at end, at - interval '1 hour', head_sha, head_sha, true
  \if :has_digest
  , ''
  \endif
from load_rows.heads order by number;

insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, backfill_completed_at, serving, control)
select 1, 'activate', 'results-load', '', now() - interval '40 days', 1, 1, 'results-load', now() - interval '40 days', true, '{}'
where not exists (select 1 from ci_lane_controls);

create temp table made_ci on commit drop as
select number, head_sha, 5000000000 + number as suite, 6000000000 + number as run, 7000000000 + number * 64 as first_job,
  now() - interval '30 days' + number * interval '1 second' as at
from load_rows.heads where names_ci;

insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, head_branch, latest_check_runs_count,
  lists_pull_request, created_at, updated_at, completed_attempt, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
select suite, 1, 'acme/widgets', head_sha, 15368, 'github-actions', 'completed', 'success', 'change-' || number, 41, true, at, at + interval '10 minutes', 1,
  at, at + interval '10 minutes', number, 1, 'suite-' || number from made_ci order by number;
insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, status, conclusion, run_started_at, updated_at,
  first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
select run, 1, suite, 'acme/widgets', head_sha, '.github/workflows/ci.yml', 'pull_request', 'change-' || number, 'completed', 'success', at, at + interval '10 minutes',
  at, at + interval '10 minutes', number, 1, 'run-' || number from made_ci order by number;
insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion, started_at, completed_at, first_stored_at, last_message_at,
  stream_seq, stream_epoch, delivery)
select first_job + job, 'acme/widgets', head_sha, run, 1, 'completed', 'success', at, at + interval '9 minutes', at, at + interval '9 minutes',
  number, 1, 'job-' || number || '-' || job from made_ci cross join generate_series(1, 41) job order by number, job;
insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, conclusion, started_at, completed_at,
  html_url, output_title, output_summary, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, check_suite_created_at)
select first_job + job, 1, 'acme/widgets', head_sha, 'job-' || job, 15368, 'github-actions', suite, 'completed', 'success', at, at + interval '9 minutes',
  'https://github.com/acme/widgets/actions/runs/' || run || '/job/' || first_job + job, '', '', at, at + interval '9 minutes', number, 1,
  'check-' || number || '-' || job, at from made_ci cross join generate_series(1, 41) job order by number, job;

commit;
vacuum (analyze) issues, artifacts, artifact_versions, doc_updates, doc_snapshots, doc_checkpoints, document_blocks, document_block_versions,
  document_block_texts, document_indexed_versions, check_results, check_result_retractions, pull_request_heads, ci_check_suites, ci_workflow_runs,
  ci_workflow_jobs, ci_check_runs, projects, ci_lane_controls;

\endif

\if :step_drop_facts

begin;
create temp table dropped on commit drop as
select h.head_sha from load_rows.heads h join load_rows.made m using (key) where m.number % 100 = 0;
delete from ci_check_runs r using dropped d where r.repo = 'acme/widgets' and r.head_sha = d.head_sha;
delete from ci_workflow_jobs r using dropped d where r.repo = 'acme/widgets' and r.head_sha = d.head_sha;
delete from ci_workflow_runs r using dropped d where r.repo = 'acme/widgets' and r.head_sha = d.head_sha;
delete from ci_check_suites r using dropped d where r.repo = 'acme/widgets' and r.head_sha = d.head_sha;
commit;

\endif

\if :step_counts

with documents as (
  select a.issue_key, count(b.block_id) as checks from artifacts a left join document_blocks b on b.artifact_id = a.id and b.type = 'check'
  where a.role = 'verification' group by a.issue_key
), results as (
  select issue_key, count(*) as results, count(distinct commit_sha) as commits from check_results group by issue_key
), pulls as (
  select issue_key, count(*) as pulls from pull_request_heads where issue_key is not null group by issue_key
), counted as (
  select what, count(*) as issues, sum(n) as total, percentile_disc(0.5) within group (order by n) as median, max(n) as greatest
  from (select 'results' as what, results as n from results union all select 'result commits', commits from results
    union all select 'checks', checks from documents where checks > 0 union all select 'pull requests', pulls from pulls) of_an_issue group by what
)
select 'rows: issues with checks or results: ' || count(*) from (select issue_key from documents where checks > 0 union select issue_key from results) either
union all
select format('rows: %s: %s in %s issues, median %s, largest %s', what, total, issues, median, greatest) from counted;

select 'rows: blocks for each 100 results of an issue with 100 or more: ' || round(100.0 * sum(blocks) / sum(results))
from (select count(*) as results, count(distinct (ctid::text::point)[0]) as blocks from check_results group by issue_key having count(*) >= 100) of_an_issue;

\endif

\if :step_report

create or replace function load_rows.field(line text, name text) returns text language sql immutable as
$$ select substring(line from '(?:^|[ ,{]"?)' || name || '(?:=|":)"?([^" ,}]*)') $$;
create temp table window_lines as
select line from load_rows.log where load_rows.field(line, 'time')::timestamptz >= :'window_start' and load_rows.field(line, 'time')::timestamptz < :'window_end';
create temp table reads as
select path[1] as version, path[2] as key, load_rows.field(line, 'status')::integer as status,
  load_rows.field(line, 'elapsed_ms')::float8 as elapsed, coalesce(load_rows.field(line, 'db_calls')::integer, 0) as calls,
  coalesce(load_rows.field(line, 'github_calls')::integer, 0) as github,
  coalesce(load_rows.field(line, 'ci_heads_unknown')::integer, 0) as unknown,
  coalesce(load_rows.field(line, 'ci_heads_not_whole')::integer, 0) as not_whole,
  coalesce(load_rows.field(line, 'ci_heads_failed')::integer, 0) as failed
from window_lines cross join lateral regexp_match(load_rows.field(line, 'path'), '^/api/(v1/issues/[^/ ]+/results|v2/issues/[^/ ]+/checks)') whole
cross join lateral (select array[split_part(whole[1], '/', 1), split_part(whole[1], '/', 3)] as path) p
where line like '%"dispatch: request"%';

create temp table routes as
select route, count(*) filter (where status = 200) as answered, count(*) filter (where status >= 500) as failed,
  count(*) filter (where status <> 200 and status < 500) as other,
  percentile_disc(array[0.5, 0.95, 0.99]) within group (order by elapsed) as ms, percentile_disc(array[0.5, 0.95, 0.99]) within group (order by calls) as calls
from (values ('v1', 'GET /api/v1/issues/{key}/results'), ('v2', 'GET /api/v2/issues/{key}/checks')) r (version, route) left join reads using (version)
group by route;
select format('reads: %s: %s answered 200 (%s a second), %s answered 5xx, %s other; p50 %s ms, p95 %s ms, p99 %s ms; database calls p50 %s, p95 %s, p99 %s',
  route, answered, round(answered / extract(epoch from :'window_end'::timestamptz - :'window_start'::timestamptz), 2), failed, other,
  ms[1], ms[2], ms[3], calls[1], calls[2], calls[3]) from routes order by route;
select format('reads: %s%% of issues with 197 results or more, %s%% of issues with 1601 or more', round(100.0 * count(*) filter (where m.results >= 197) / nullif(count(*), 0), 1),
  round(100.0 * count(*) filter (where m.results >= 1601) / nullif(count(*), 0), 1))
from reads r left join load_rows.made m using (key) where r.status = 200;
create temp table answers as
select count(*) filter (where github > 0) as github, coalesce(sum(unknown), 0) as unknown, coalesce(sum(not_whole), 0) as not_whole, coalesce(sum(failed), 0) as failed,
  (select count(*) from window_lines where line like '%could not learn a fact%') as facts from reads;
select format('answers: %s reads sent a GitHub request; CI heads unknown %s, not whole %s, failed %s; %s lines of a fact that a read could not learn',
  github, unknown, not_whole, failed, facts) from answers;
select 'missed: ' || miss from (
  select route || ': no read was answered with 200' as miss from routes where answered = 0
  union all select route || ': p95 is over 300 ms' from routes where ms[2] > 300
  union all select route || ': p99 is over 1000 ms' from routes where ms[3] > 1000
  union all select route || ': more than 1 in 1000 answers are 5xx' from routes where failed * 1000 > answered + failed + other
  union all select 'a read sent a GitHub request' from answers where github > 0
  union all select 'a read could not learn a fact' from answers where facts > 0
  union all select 'a CI head is unknown, not whole or failed' from answers where unknown + not_whole + failed > 0
) misses;

select current_setting('logging_collector') = 'on' and current_setting('log_destination') like '%jsonlog%' as has_plans \gset
\if :has_plans
create temp table plans as
select substring(message from position('{' in message))::jsonb as plan
from pg_ls_logdir() file
cross join lateral regexp_split_to_table(pg_read_file(current_setting('log_directory') || '/' || file.name), E'\n') line
cross join lateral (select case when line like '%plan:%' then line::jsonb end as entry) e
cross join lateral (select entry->>'message' as message) m
where file.name like '%.json' and file.modification >= :'window_start' and entry->>'dbname' = current_database()
  and (entry->>'timestamp')::timestamptz >= :'window_start' and (entry->>'timestamp')::timestamptz < :'window_end';
select 'plans: ' || count(*) || ' sampled' from plans;
select format('plans: %s sampled statements read %s whole: %s', count(*), node->>'Relation Name', statement)
from (select plan, left(regexp_replace(plan->>'Query Text', '\s+', ' ', 'g'), 300) as statement from plans) p
cross join lateral jsonb_path_query(plan, 'strict $.** ? (@."Relation Name" like_regex "^(issues|events|artifacts|artifact_versions|document_blocks|document_block_texts)$"
  && (@."Node Type" == "Seq Scan" || ((@."Node Type" == "Index Scan" || @."Node Type" == "Index Only Scan") && !exists(@."Index Cond"))))') node
where exists (select 1 from jsonb_object_keys(node) key where key = 'Filter')
  or not exists (select 1 from jsonb_path_query(plan, 'strict $.** ? (@."Node Type" == "Limit").Plans[*]') limited where limited = node)
group by node->>'Relation Name', statement order by count(*) desc;
\else
select 'plans: none, because the server has no logging_collector with jsonlog';
\endif

\endif
