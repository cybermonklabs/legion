-- replaces: 20261124011834_search_coverage_counts.up.sql sha256:1ad2985d28064e25036cc5eac65f44f81689fa35b668e43824d7b13484b7dc4a
-- replaces: 20261124011834_search_coverage_counts.up.sql sha256:191e36a646e32ba1e87f33c067b94ac47b90090819572d041ccf90a08b590d2f
-- replaces: 20261124011834_search_coverage_counts.up.sql sha256:e492a6ad141f5da6882b8668105f8f4b152b8a29855aca12267b81526ce62f20
-- replaces: 20261124011834_search_coverage_counts.up.sql sha256:ab354757f92b0f59f396b5949248abf3a6fd818507ad5b46253cd68ebe3c7af1
-- replaces: 20261124011834_search_coverage_counts.up.sql sha256:eaaf3e884847945c0f3ada4d6459b682269049f36cd2a0dc49d6c544e8fa1dfc
-- replaces: 20261124011834_search_coverage_counts.up.sql sha256:7a883446f61d7f8bed90f8076952f158d00a4ff29cbf9184d574e0aeb252e30f
set local lock_timeout = '500ms';

create table public.search_coverage_counts (
  kind text not null,
  model text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null,
  primary key (kind, model, matched, dead)
);

create table public.search_coverage_deltas (
  id bigint generated always as identity primary key,
  kind text not null,
  model text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create table public.search_coverage_issues (
  key text primary key,
  has_text boolean not null,
  matched boolean not null,
  model text not null,
  dead boolean not null,
  waited_since timestamptz not null,
  inputs text not null
);

-- The oldest lacking issue, as the window indexes give the oldest lacking window: the first entry
-- of `not dead` among the items with no vector of their text, and among the matched items of each
-- model other than the identity's, never walking the current ones.
create index search_coverage_issues_unmatched on public.search_coverage_issues (dead, waited_since)
  where has_text and not matched;
create index search_coverage_issues_matched on public.search_coverage_issues (dead, model, waited_since)
  where has_text and matched;

create table public.search_coverage_filled (
  id boolean primary key default true check (id),
  done_at timestamptz not null
);

-- An issue's inputs as search_coverage_issues records them: created_at as seconds since the epoch,
-- which no session's TimeZone or DateStyle changes, the embeddings row's id and xmin ('-' for each
-- with no row), and issueSource's value (embedqueue/coverage.go), which ends with the title, so no
-- two sets of inputs render alike.
create function public.search_coverage_issue_inputs(p_source text, p_created_at timestamptz, p_embedding_id text, p_embedding_xmin xid)
returns text
language sql stable parallel safe as $$
  select extract(epoch from p_created_at)::text || ':' || coalesce(p_embedding_id, '-') || ':'
    || coalesce(p_embedding_xmin::text, '-') || ':' || p_source
$$;

-- issueSourceFrom and issueSource are embedqueue's, word for word but for the schema each name is
-- written with, and TestTheRefreshAndTheRecountRenderAnIssuesInputsAlike
-- (embedqueue/coverage_counts_test.go) holds the two renderings equal; the text test and the hash
-- are those of the issue arm of main's statement (mainRouteCoverageStatement,
-- embedqueue/testdata/main_route_coverage_statement.sql, main at df18d9be). The loop takes the
-- state row's lock: a row another transaction inserted after the select's snapshot is not seen by
-- it, so the insert meets that row and does nothing and the loop selects it again under a new
-- snapshot; a row another transaction deleted while the select waited for it is gone, so the
-- insert makes it again.
create function public.search_coverage_issue_refresh(p_key text) returns void
language plpgsql as $$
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
      dead = issue.dead, waited_since = issue.waited_since, inputs = issue.inputs
  from (
    select c.key, c.has_text, c.matched,
           case when c.matched then coalesce(c.model, '') else '' end as model,
           c.dead, c.waited_since, c.inputs
    from (
      select i.key,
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
    and (s.has_text, s.matched, s.model, s.dead, s.waited_since, s.inputs)
      is distinct from (issue.has_text, issue.matched, issue.model, issue.dead, issue.waited_since, issue.inputs);
end $$;

-- An issue's class moved: the old one minus and the new one plus, of an item only.
create function public.search_coverage_issue_classes() returns trigger
language plpgsql as $$
begin
  if tg_op = 'UPDATE' then
    if (old.has_text, old.model, old.matched, old.dead) is not distinct from (new.has_text, new.model, new.matched, new.dead) then
      return null;
    end if;
  end if;
  if tg_op <> 'INSERT' then
    if old.has_text then
      insert into public.search_coverage_deltas (kind, model, matched, dead, items)
      values ('issue', old.model, old.matched, old.dead, -1);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.has_text then
      insert into public.search_coverage_deltas (kind, model, matched, dead, items)
      values ('issue', new.model, new.matched, new.dead, 1);
    end if;
  end if;
  return null;
end $$;

-- A statement's rows of embeddings: the window classes it moved, and the issues whose rows it
-- inserted or deleted, or, for an update, whose rows it changed in a column an issue's class or
-- wait is read from (embedding is null, embedded_hash, model, dead, pending_since), each paired
-- with its old row by id. Each branch reads the transition tables its trigger names; plpgsql plans
-- a statement only when it first runs it, so a branch another trigger takes is never planned
-- against tables it lacks.
create function public.search_coverage_count_embeddings() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from new_rows r where r.kind = 'issue') k
    order by k.id;
  elsif tg_op = 'UPDATE' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.sum(w.items)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched, -1 as items
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), 1
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4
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
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, -pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from old_rows r where r.kind = 'issue') k
    order by k.id;
  end if;
  return null;
end $$;

-- A statement's rows of a not-indexed table, under the kind its trigger names (tg_argv[0]).
create function public.search_coverage_count_rows() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select tg_argv[0], '', false, false, pg_catalog.count(*) from new_rows having pg_catalog.count(*) > 0;
  else
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select tg_argv[0], '', false, false, -pg_catalog.count(*) from old_rows having pg_catalog.count(*) > 0;
  end if;
  return null;
end $$;

-- An issue's own row: its key, and its old key where an update moved it.
create function public.search_coverage_issues_refresh() returns trigger
language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    perform public.search_coverage_issue_refresh(old.key);
    return null;
  end if;
  perform public.search_coverage_issue_refresh(new.key);
  if tg_op = 'UPDATE' then
    if old.key <> new.key then
      perform public.search_coverage_issue_refresh(old.key);
    end if;
  end if;
  return null;
end $$;

-- A primary document's issue, before the write and after it.
create function public.search_coverage_artifacts_refresh() returns trigger
language plpgsql as $$
declare
  v_old text;
  v_new text;
begin
  if tg_op <> 'INSERT' then
    if old.is_primary then
      v_old := old.issue_key;
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.is_primary then
      v_new := new.issue_key;
    end if;
  end if;
  if v_old is not null and v_old is distinct from v_new then
    perform public.search_coverage_issue_refresh(v_old);
  end if;
  if v_new is not null then
    perform public.search_coverage_issue_refresh(v_new);
  end if;
  return null;
end $$;

-- The issue whose primary document holds the version, before the write and after it.
create function public.search_coverage_artifact_versions_refresh() returns trigger
language plpgsql as $$
declare
  v_old text;
  v_new text;
begin
  if tg_op <> 'INSERT' then
    select a.issue_key into v_old from public.artifacts a where a.id = old.artifact_id and a.is_primary;
  end if;
  if tg_op <> 'DELETE' then
    select a.issue_key into v_new from public.artifacts a where a.id = new.artifact_id and a.is_primary;
  end if;
  if v_old is not null and v_old is distinct from v_new then
    perform public.search_coverage_issue_refresh(v_old);
  end if;
  if v_new is not null then
    perform public.search_coverage_issue_refresh(v_new);
  end if;
  return null;
end $$;

-- A truncate of a counted table: the base rows of the kinds its trigger names (tg_argv) go to 0
-- and their delta rows go, and the issues' rows follow what the truncate took from them. A
-- truncate takes ACCESS EXCLUSIVE on its table, so no write of that table is still open; a fold
-- that holds a delta row or a base row this trigger writes makes it wait, and it then reads that
-- row as the fold left it.
create function public.search_coverage_truncated() returns trigger
language plpgsql as $$
begin
  if tg_nargs > 0 then
    update public.search_coverage_counts set items = 0 where kind = any (tg_argv) and items <> 0;
    delete from public.search_coverage_deltas where kind = any (tg_argv);
  end if;
  if tg_table_name = 'issues' then
    delete from public.search_coverage_issues;
  elsif tg_table_name in ('embeddings', 'artifacts', 'artifact_versions') then
    perform public.search_coverage_issue_refresh(i.key) from public.issues i order by i.key;
  end if;
  return null;
end $$;
create trigger search_coverage_issues_rows after insert or update of title, created_at or delete on public.issues
  for each row execute function public.search_coverage_issues_refresh();
create trigger search_coverage_issues_truncate after truncate on public.issues
  for each statement execute function public.search_coverage_truncated();

create trigger search_coverage_artifacts_rows after insert or update of issue_key, is_primary or delete on public.artifacts
  for each row execute function public.search_coverage_artifacts_refresh();
create trigger search_coverage_artifacts_truncate after truncate on public.artifacts
  for each statement execute function public.search_coverage_truncated();

create trigger search_coverage_artifact_versions_insert after insert on public.artifact_versions
  referencing new table as new_rows
  for each statement execute function public.search_coverage_count_rows('document_version');
create trigger search_coverage_artifact_versions_delete after delete on public.artifact_versions
  referencing old table as old_rows
  for each statement execute function public.search_coverage_count_rows('document_version');
create trigger search_coverage_artifact_versions_rows after insert or update of markdown or delete on public.artifact_versions
  for each row execute function public.search_coverage_artifact_versions_refresh();
create trigger search_coverage_artifact_versions_truncate after truncate on public.artifact_versions
  for each statement execute function public.search_coverage_truncated('document_version');

create trigger search_coverage_embeddings_insert after insert on public.embeddings
  referencing new table as new_rows
  for each statement execute function public.search_coverage_count_embeddings();
create trigger search_coverage_embeddings_update after update on public.embeddings
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.search_coverage_count_embeddings();
create trigger search_coverage_embeddings_delete after delete on public.embeddings
  referencing old table as old_rows
  for each statement execute function public.search_coverage_count_embeddings();
create trigger search_coverage_embeddings_truncate after truncate on public.embeddings
  for each statement execute function public.search_coverage_truncated('document_block', 'comment_block', 'message_block', 'ask_part');

create trigger search_coverage_components_insert after insert on public.components
  referencing new table as new_rows
  for each statement execute function public.search_coverage_count_rows('component');
create trigger search_coverage_components_delete after delete on public.components
  referencing old table as old_rows
  for each statement execute function public.search_coverage_count_rows('component');
create trigger search_coverage_components_truncate after truncate on public.components
  for each statement execute function public.search_coverage_truncated('component');

create trigger search_coverage_check_results_insert after insert on public.check_results
  referencing new table as new_rows
  for each statement execute function public.search_coverage_count_rows('result');
create trigger search_coverage_check_results_delete after delete on public.check_results
  referencing old table as old_rows
  for each statement execute function public.search_coverage_count_rows('result');
create trigger search_coverage_check_results_truncate after truncate on public.check_results
  for each statement execute function public.search_coverage_truncated('result');

create trigger search_coverage_handoffs_insert after insert on public.handoffs
  referencing new table as new_rows
  for each statement execute function public.search_coverage_count_rows('handoff');
create trigger search_coverage_handoffs_delete after delete on public.handoffs
  referencing old table as old_rows
  for each statement execute function public.search_coverage_count_rows('handoff');
create trigger search_coverage_handoffs_truncate after truncate on public.handoffs
  for each statement execute function public.search_coverage_truncated('handoff');

create trigger search_coverage_issue_classes after insert or update or delete on public.search_coverage_issues
  for each row execute function public.search_coverage_issue_classes();
