-- 20261128230939_search_coverage_project_counts.up.sql — the search coverage counts by project,
-- which GET /api/v1/search/coverage sums under the request's viewer (plan departure 16, INFRA-6168).
--
-- Why it exists. The counts 20261124011834_search_coverage_counts keeps are deployment-wide: one
-- row per class, with the items of every project in it, private ones included. Under row security
-- the route runs as dispatch_app under its caller's viewer and answers the items of the projects
-- that viewer sees, so each count must carry the project of the items it counts, and row security
-- must pass a count only to a viewer of its project. The architect accepted these as new tables
-- (dispatch://INFRA-6168/comment/13cf7988-37c2-4a4b-8e81-b56aaf9f6284): main's three tables stay
-- as they are, for the release before this one, whose fold writes them on conflict of their own
-- key (kind, model, matched, dead), which a project in that key would break.
--
-- The tables, each the counterpart of main's of the same name without "project":
--
--   - search_coverage_project_counts, the folded base: one row per class and project, with how
--     many items of that project the class holds.
--   - search_coverage_project_deltas, one row per class and project a write statement moved, items
--     signed, with main's delta table's autovacuum settings for the reason 20261124011834 gives.
--   - search_coverage_project_filled, the one row the fill of these tables inserts when it ends.
--     The migration inserts no row, so the route answers 503 SEARCH_COVERAGE_NOT_FILLED until this
--     release's counts loop has filled them once, as main's route did before its first fill.
--
-- A class is main's (kind, model, matched, dead). project_key is the project of the item counted,
-- and '' for an item of no project, which passes an open viewer alone (the policies are
-- 20261128230942_row_security_search_coverage_project_deltas's and
-- 20261128230943_row_security_search_coverage_project_counts's):
--
--   - a window row of embeddings: its own project_key, which embeddings_label_project_key fills
--     with its owner's (20261110064913), '' where that is null (the windows of a conversation's
--     file, of a message on no issue);
--   - an issue: its issue's project, which search_coverage_issues now records beside the issue's
--     class (project_key, not null, '' until set). This migration sets it from issues for every
--     state row it already holds, before the fill: the fill's recount refreshes only the issues
--     whose inputs changed (embedqueue's staleIssueKeys), and the refresh writes a row only where a
--     column of its guard moved, so neither would give a row production holds today its project,
--     and every private issue's item would count under '', which every open viewer reads. From
--     then on search_coverage_issue_refresh writes it and compares it in its guard.
--   - a component: its own project_key;
--   - a document version: its document's project_key, an issue document's being its issue's
--     project (0071's artifacts_one_owner), '' for a conversation's file;
--   - a result and a handoff: the project of the issue it names (issue_key).
--
-- The functions. Each trigger of 20261124011834 stays, and the body of the function it runs is
-- replaced, so the triggers write these tables alone and no trigger writes main's three any more:
--
--   - search_coverage_issue_refresh records the issue's project in its state row and computes
--     the row from every input whatever its caller sees: it runs as its owner (security definer),
--     since it runs inside a request's write as dispatch_app, and its state row's trigger writes
--     the delta rows of an issue of any project.
--   - search_coverage_issue_classes, search_coverage_count_embeddings and
--     search_coverage_count_rows write their delta rows into search_coverage_project_deltas, each
--     under its item's project, and run as their owner: a delta row is written whatever the
--     writer's viewer passes (a limited member's write of a conversation's file counts under '',
--     which that member's viewer does not pass), and the joins that find a version's document or a
--     result's issue read every row.
--   - search_coverage_truncated zeroes and clears the kinds of a truncated table in these tables.
--     It runs as its invoker: it fires only on TRUNCATE, which dispatch_app is not granted, so its
--     invoker is the owner.
--   - search_coverage_issue_inputs, search_coverage_issues_refresh,
--     search_coverage_artifacts_refresh and search_coverage_artifact_versions_refresh are as
--     20261124011834 made them.
--
-- Each that runs as its owner pins search_path to pg_catalog, public, so a caller's search_path
-- cannot hand it a table of another schema, and every function here names every table and every
-- function of pg_catalog it calls by its schema, as 20261124011834's do.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds each to how it runs.
--
-- During a roll and after one. The release before this one reads and writes main's three tables
-- alone: once this applies, its fold finds no delta row to fold, and its recount, which counts
-- every class from its rows again at most every 11 minutes, keeps its totals within one recount
-- interval while both builds run. It reads search_coverage_issues by its columns, and the new one
-- is not among them; its refresh of a stale issue calls the function this replaces, which writes
-- the new column too. Rolled back past this release, the triggers keep writing the delta rows of
-- these tables, which no process folds, a few for each write statement, until this release runs
-- again; the release before this one recounts main's tables at its start (search_coverage_filled
-- holds its row), so its counts are current after its first recount. main's three tables are
-- dropped by a later release (comment 13cf7988 above), not by this one.
--
-- What it locks. search_coverage_issues, ACCESS EXCLUSIVE for the added column and then its rows
-- for the update, both first, so the update runs while search_coverage_issue_classes is still
-- 20261124011834's, which compares the class columns alone and writes no delta row for a row whose
-- project alone moved. Every write that refreshes an issue holds a row of that table to its
-- commit, and waits behind the migration while the migration waits; the lock_timeout below,
-- 500 ms as 20261124011834 sets, bounds that wait, and a migration that gives up applies nothing
-- and pgmigrate applies it again, as it applies every migration that meets a lock timeout. The
-- update writes one row per issue, a column no index holds. Creating a table locks only the new
-- table, which no other session reaches before the commit, and creating or replacing a function
-- writes pg_proc and locks no table.
--
-- The census. Each statement but the update is a catalog-only kind (pgmigrate's
-- catalogOnlyStatements): a set of lock_timeout; create table, with no INHERITS or PARTITION OF;
-- create function in plpgsql, replacing or not; and add column of a text column whose default is
-- a constant, with not null beside it. The update makes the migration one the census sizes, and
-- search_coverage_issues holds one narrow row per issue. Its census answers 0, for the reason
-- 0133's gives: the update fills a column only this release reads, changes no value any reader
-- had, and cannot be named by the census, which runs before the column exists.
set local lock_timeout = '500ms';

alter table public.search_coverage_issues add column project_key text not null default '';
update public.search_coverage_issues s set project_key = i.project_key
from public.issues i
where i.key = s.key and s.project_key is distinct from i.project_key;

create table public.search_coverage_project_counts (
  project_key text not null,
  kind text not null,
  model text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null,
  primary key (project_key, kind, model, matched, dead)
);

create table public.search_coverage_project_deltas (
  id bigint generated always as identity primary key,
  project_key text not null,
  kind text not null,
  model text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create table public.search_coverage_project_filled (
  id boolean primary key default true check (id),
  done_at timestamptz not null
);

-- 20261124011834's refresh, word for word, but that it records the issue's project
-- (i.key's project_key) in the state row's project_key and compares it with the row's, so a state
-- row whose project is not its issue's is written again.
create or replace function public.search_coverage_issue_refresh(p_key text) returns void
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  loop
    perform 1 from public.search_coverage_issues where key = p_key for update;
    exit when found;
    insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
    values (p_key, false, false, '', false, pg_catalog.now(), '')
    on conflict (key) do nothing;
  end loop;
  perform 1 from public.issues where key = p_key;
  if not found then
    delete from public.search_coverage_issues where key = p_key;
    return;
  end if;
  update public.search_coverage_issues s
  set has_text = issue.has_text, matched = issue.matched, model = issue.model,
      dead = issue.dead, waited_since = issue.waited_since, inputs = issue.inputs, project_key = issue.project_key
  from (
    select c.key, c.project_key, c.has_text, c.matched,
           case when c.matched then coalesce(c.model, '') else '' end as model,
           c.dead, c.waited_since, c.inputs
    from (
      select i.key, i.project_key,
             (pg_catalog.ascii(i.title) between 33 and 126
              or public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) ~ '[^[:space:]]') as has_text,
             coalesce(e.embedding is not null and e.embedded_hash = case
               when r.source = src.issue_source then e.content_hash
               else pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
                 public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex')
             end, false) as matched,
             e.model,
             coalesce(e.dead, false) as dead,
             greatest(e.pending_since, i.created_at) as waited_since,
             public.search_coverage_issue_inputs(src.issue_source, i.created_at, e.id, e.xmin) as inputs
      from public.issues i
      left join lateral (
        select v.id, v.xmin
        from public.artifact_versions v
        where v.artifact_id = (select a.id from public.artifacts a where a.issue_key = i.key and a.is_primary)
        order by v.number desc
        limit 1
      ) spec on true
      left join public.embeddings e on e.kind = 'issue' and e.id = i.key
      left join public.embedding_issue_sources r on r.key = i.key
      cross join lateral (
        select coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':'
          || coalesce(e.content_hash, '-') || ':' || i.title as issue_source
      ) src
      where i.key = p_key
    ) c
  ) issue
  where s.key = issue.key
    and (s.has_text, s.matched, s.model, s.dead, s.waited_since, s.inputs, s.project_key)
      is distinct from (issue.has_text, issue.matched, issue.model, issue.dead, issue.waited_since, issue.inputs, issue.project_key);
end $$;

-- An issue's class or project moved: the old one minus and the new one plus, of an item only, each
-- under the project its state row records.
create or replace function public.search_coverage_issue_classes() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if tg_op = 'UPDATE' then
    if (old.has_text, old.model, old.matched, old.dead, old.project_key) is not distinct from (new.has_text, new.model, new.matched, new.dead, new.project_key) then
      return null;
    end if;
  end if;
  if tg_op <> 'INSERT' then
    if old.has_text then
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      values ('issue', old.model, old.matched, old.dead, old.project_key, -1);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.has_text then
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      values ('issue', new.model, new.matched, new.dead, new.project_key, 1);
    end if;
  end if;
  return null;
end $$;

-- 20261124011834's, but that each window class it moved is also split by the row's project ('' for
-- a row of no project), so an update that moves a row to another project moves its count with it.
create or replace function public.search_coverage_count_embeddings() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, w.project_key, pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.project_key, '') as project_key,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4, 5;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from new_rows r where r.kind = 'issue') k
    order by k.id;
  elsif tg_op = 'UPDATE' then
    insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, w.project_key, pg_catalog.sum(w.items)
    from (select r.kind, r.model, r.dead, coalesce(r.project_key, '') as project_key,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched, -1 as items
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.kind, r.model, r.dead, coalesce(r.project_key, ''),
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), 1
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4, 5
    having pg_catalog.sum(w.items) <> 0;
    perform public.search_coverage_issue_refresh(k.id)
    from (select coalesce(o.id, n.id) as id
          from (select r.id, r.embedding is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                from old_rows r where r.kind = 'issue') o
          full join (select r.id, r.embedding is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                     from new_rows r where r.kind = 'issue') n on n.id = o.id
          where (o.id, o.unembedded, o.embedded_hash, o.model, o.dead, o.pending_since)
            is distinct from (n.id, n.unembedded, n.embedded_hash, n.model, n.dead, n.pending_since)) k
    order by k.id;
  else
    insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, w.project_key, -pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.project_key, '') as project_key,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4, 5;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from old_rows r where r.kind = 'issue') k
    order by k.id;
  end if;
  return null;
end $$;

-- A statement's rows of a not-indexed table, under the kind its trigger names (tg_argv[0]), by the
-- project of each row: a component's own, a document version's document's ('' for a
-- conversation's file), a result's and a handoff's issue's. A table with no rule here is refused,
-- so a trigger a later migration adds on another table fails its first write rather than count
-- that table's rows under no project.
create or replace function public.search_coverage_count_rows() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if tg_table_name not in ('components', 'artifact_versions', 'check_results', 'handoffs') then
    raise exception 'search_coverage_count_rows has no project rule for the rows of %', tg_table_name;
  end if;
  if tg_op = 'INSERT' then
    if tg_table_name = 'components' then
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      select tg_argv[0], '', false, false, r.project_key, pg_catalog.count(*) from new_rows r group by r.project_key;
    elsif tg_table_name = 'artifact_versions' then
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      select tg_argv[0], '', false, false, coalesce(a.project_key, ''), pg_catalog.count(*)
      from new_rows r left join public.artifacts a on a.id = r.artifact_id
      group by coalesce(a.project_key, '');
    else
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      select tg_argv[0], '', false, false, coalesce(i.project_key, ''), pg_catalog.count(*)
      from new_rows r left join public.issues i on i.key = r.issue_key
      group by coalesce(i.project_key, '');
    end if;
  else
    if tg_table_name = 'components' then
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      select tg_argv[0], '', false, false, r.project_key, -pg_catalog.count(*) from old_rows r group by r.project_key;
    elsif tg_table_name = 'artifact_versions' then
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      select tg_argv[0], '', false, false, coalesce(a.project_key, ''), -pg_catalog.count(*)
      from old_rows r left join public.artifacts a on a.id = r.artifact_id
      group by coalesce(a.project_key, '');
    else
      insert into public.search_coverage_project_deltas (kind, model, matched, dead, project_key, items)
      select tg_argv[0], '', false, false, coalesce(i.project_key, ''), -pg_catalog.count(*)
      from old_rows r left join public.issues i on i.key = r.issue_key
      group by coalesce(i.project_key, '');
    end if;
  end if;
  return null;
end $$;

-- 20261124011834's, but that the base rows and delta rows it zeroes and clears are these tables'.
create or replace function public.search_coverage_truncated() returns trigger
language plpgsql as $$
begin
  if tg_nargs > 0 then
    update public.search_coverage_project_counts set items = 0 where kind = any (tg_argv) and items <> 0;
    delete from public.search_coverage_project_deltas where kind = any (tg_argv);
  end if;
  if tg_table_name = 'issues' then
    delete from public.search_coverage_issues;
  elsif tg_table_name in ('embeddings', 'artifacts', 'artifact_versions') then
    perform public.search_coverage_issue_refresh(i.key) from public.issues i order by i.key;
  end if;
  return null;
end $$;
