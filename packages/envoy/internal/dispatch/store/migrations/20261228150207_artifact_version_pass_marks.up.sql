-- 20261228150207_artifact_version_pass_marks.up.sql — a version write marks its document owed to
-- the version pass, and the triggers that a demotion fires skip it.
--
-- document_block_versions_owe() runs from artifact_versions_block_index_owed on each insert of a
-- document version (0122, 20261108070000). It also stamps the document's mark in
-- artifact_version_pass_owed (20261228150206), so a version that any build writes, the previous
-- release's during a roll among them, reaches the pass, whatever the sweep's cursor has passed.
--
-- A demotion (versions.DemoteStatement) sets a whole row's markdown null and writes its delta in
-- its form row: it changes no version's text, and the newest version of a document, which the
-- question map and the search coverage read, stays whole. So artifact_versions_question_revisions()
-- and search_coverage_artifact_versions_refresh() return at once for an update that keeps the row's
-- artifact_id and number and sets a non-null markdown null, as artifact_versions_search() keeps the
-- row's vector for it (20261222010749). Every other write moves them as before.
--
-- search_upkeep_artifact_versions_mark() (20261224030415) marks no issue text for a demotion. It
-- still takes the issue's slot and keeps the row's text for each mark that names the version: a
-- delete of the row copies its markdown, which a delta row does not hold, and the slot makes the
-- demotion wait for a mark that another transaction has not committed yet.
--
-- Each statement is a create or replace function, so no lock is taken on artifact_versions or on
-- any other existing table, and no trigger or when clause changes.
create or replace function document_block_versions_owe() returns trigger language plpgsql as $$
begin
  insert into document_block_versions (artifact_id, version, windows_owed_at)
  values (new.artifact_id, null, now())
  on conflict (artifact_id) do update
    set version = null,
        windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at);
  insert into artifact_version_pass_owed (artifact_id, owed_at, claimed_until)
  values (new.artifact_id, clock_timestamp(), null)
  on conflict (artifact_id) do update
    set owed_at = excluded.owed_at,
        claimed_until = null;
  return null;
end;
$$;

create or replace function artifact_versions_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.markdown is not null and new.markdown is null
    and new.artifact_id = old.artifact_id and new.number = old.number then
    return null;
  end if;
  if tg_op <> 'INSERT' then
    perform question_document_bump(old.artifact_id);
    perform question_version_bump(old.artifact_id, old.number);
  end if;
  if tg_op <> 'DELETE' then
    perform question_document_bump(new.artifact_id);
    perform question_version_bump(new.artifact_id, new.number);
  end if;
  return null;
end $$;

create or replace function public.search_coverage_artifact_versions_refresh() returns trigger
language plpgsql as $$
declare
  v_old text;
  v_new text;
begin
  if tg_op = 'UPDATE' and old.markdown is not null and new.markdown is null
    and new.artifact_id = old.artifact_id and new.number = old.number then
    return null;
  end if;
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

create or replace function public.search_upkeep_artifact_versions_mark() returns trigger
language plpgsql as $$
declare
  v_marking boolean := (select marking from public.search_upkeep_state where id);
  v_count bigint := 0;
  v_artifacts uuid[];
  v_owners text[];
  v_seen_primary text[];
  v_held text[] := array[]::text[];
  v_next text[];
  v_primary text[];
  v_demotion boolean := false;
begin
  if tg_op = 'INSERT' then
    if v_marking is not true then
      return null;
    end if;
    select pg_catalog.count(*), pg_catalog.array_agg(distinct artifact_id) into v_count, v_artifacts from new_rows;
  elsif tg_op = 'DELETE' then
    select -pg_catalog.count(*), pg_catalog.array_agg(distinct artifact_id) into v_count, v_artifacts from old_rows;
  else
    v_artifacts := array[old.artifact_id, new.artifact_id];
    v_demotion := old.markdown is not null and new.markdown is null
      and new.artifact_id = old.artifact_id and new.number = old.number;
  end if;

  -- Take the owning issues' slots without locking the artifact row. At READ COMMITTED
  -- a primary move may have committed while we waited for the old slot: look again
  -- after touching and take any new slots before emitting for the union of primary
  -- owners we saw. A move from a primary owner whose slot we hold must wait for us.
  -- At REPEATABLE READ a move after the snapshot instead conflicts on the slot update.
  loop
    select pg_catalog.array_agg(distinct issue_key) filter (where tg_op <> 'INSERT' or is_primary),
           pg_catalog.array_agg(distinct issue_key) filter (where is_primary)
    into v_owners, v_seen_primary
    from public.artifacts where id = any(v_artifacts) and issue_key is not null;
    v_primary := v_primary || v_seen_primary;
    v_next := array(select key from pg_catalog.unnest(v_owners) as owners(key) where key <> all(v_held));
    exit when pg_catalog.cardinality(v_next) = 0;
    perform public.search_upkeep_touch_issues(v_next);
    exit when not v_marking;
    v_held := v_held || v_next;
  end loop;
  if tg_op <> 'INSERT' then
    -- Preserve previously committed marks even if the gate has since stopped new marks.
    if tg_op = 'DELETE' then
      insert into public.search_upkeep_mark_texts (mark_id, markdown)
      select m.id, v.markdown from old_rows v
      join public.search_upkeep_marks m on m.version_id = v.id and m.source = 'issue_text'
      on conflict (mark_id) do nothing;
    else
      insert into public.search_upkeep_mark_texts (mark_id, markdown)
      select m.id, old.markdown from public.search_upkeep_marks m where m.source = 'issue_text' and m.version_id = old.id
      on conflict (mark_id) do nothing;
    end if;
  end if;
  if v_marking and not v_demotion then
    perform public.search_upkeep_emit_issue_text(v_primary);
    perform public.search_upkeep_emit_count('document_version', v_count);
  end if;
  return null;
end $$;
