-- 20261222142146_artifact_version_pass_marks.up.sql — a version write marks its document owed to
-- the version pass, and the triggers that a demotion fires skip it.
--
-- document_block_versions_owe() runs from artifact_versions_block_index_owed on each insert of a
-- document version (0122, 20261108070000). It also stamps the document's mark in
-- artifact_version_pass_owed (20261222142145), so a version that any build writes, the previous
-- release's during a roll among them, reaches the pass, whatever the sweep's cursor has passed.
--
-- A demotion (versions.DemoteStatement) sets a whole row's markdown null and writes its delta in
-- its form row: it changes no version's text, and the newest version of a document, which the
-- question map and the search coverage read, stays whole. So artifact_versions_question_revisions()
-- and search_coverage_artifact_versions_refresh() return at once for an update that keeps the row's
-- artifact_id and number and sets a non-null markdown null, as artifact_versions_search() keeps the
-- row's vector for it (20261222010749). Every other write moves them as before.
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
