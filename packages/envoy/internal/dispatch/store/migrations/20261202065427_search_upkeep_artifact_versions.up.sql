-- Count inserted and deleted document versions, mark changes to primary document text, and
-- retain old markdown for marks whose version is about to disappear or change in place.
-- This migration installs triggers on artifact_versions alone.
set local lock_timeout = '500ms';

create function public.search_upkeep_emit_count(p_kind text, p_items bigint) returns void
language plpgsql as $$
begin
  if p_items <> 0 then
    insert into public.search_upkeep_marks (source, kind, items) values ('count', p_kind, p_items);
    perform pg_catalog.pg_notify('dispatch_upkeep', '');
  end if;
end $$;

-- Other non-indexed kinds count their transition table, without touching the base.
create function public.search_upkeep_count_rows() returns trigger
language plpgsql as $$
declare
  v_items bigint;
begin
  if (select marking from public.search_upkeep_state where id) is not true then
    return null;
  end if;
  if tg_op = 'INSERT' then
    select pg_catalog.count(*) into v_items from new_rows;
  else
    select -pg_catalog.count(*) into v_items from old_rows;
  end if;
  perform public.search_upkeep_emit_count(tg_argv[0], v_items);
  return null;
end $$;

create function public.search_upkeep_artifact_versions_mark() returns trigger
language plpgsql as $$
declare
  v_marking boolean := (select marking from public.search_upkeep_state where id);
  v_count bigint := 0;
  v_artifacts uuid[];
  v_owners text[];
  v_primary text[];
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
  end if;

  -- Stabilize the owning issues while choosing slots: an artifact move can otherwise move a
  -- version from one issue's slot to another between this lookup and the markdown read.
  select pg_catalog.array_agg(distinct a.issue_key),
         pg_catalog.array_agg(distinct a.issue_key) filter (where a.is_primary)
  into v_owners, v_primary
  from (select issue_key, is_primary from public.artifacts
        where id = any(v_artifacts) and issue_key is not null order by id for share) a;
  if tg_op = 'INSERT' then
    perform public.search_upkeep_touch_issues(v_primary);
  else
    -- Preserve previously committed marks even if the gate has since stopped new marks.
    perform public.search_upkeep_touch_issues(v_owners);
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
  if v_marking then
    perform public.search_upkeep_emit_issue_text(v_primary);
    perform public.search_upkeep_emit_count('document_version', v_count);
  end if;
  return null;
end $$;

create function public.search_upkeep_preserve_truncated_markdown() returns trigger
language plpgsql as $$
begin
  -- Wait for every mark writer before reading the retained text, even one that committed
  -- while TRUNCATE was waiting. At repeatable read this instead raises 40001.
  with locked as materialized (
    select slot from public.search_upkeep_window_slots order by slot for no key update
  )
  update public.search_upkeep_window_slots s set touched = s.touched + 1
  from locked where s.slot = locked.slot;
  insert into public.search_upkeep_mark_texts (mark_id, markdown)
  select m.id, v.markdown from public.search_upkeep_marks m
  join public.artifact_versions v on v.id = m.version_id where m.source = 'issue_text'
  on conflict (mark_id) do nothing;
  return null;
end $$;

create trigger search_upkeep_artifact_versions_insert after insert on public.artifact_versions
  referencing new table as new_rows for each statement execute function public.search_upkeep_artifact_versions_mark();
create trigger search_upkeep_artifact_versions_delete after delete on public.artifact_versions
  referencing old table as old_rows for each statement execute function public.search_upkeep_artifact_versions_mark();
create trigger search_upkeep_artifact_versions_update after update of markdown on public.artifact_versions
  for each row when (old.markdown is distinct from new.markdown)
  execute function public.search_upkeep_artifact_versions_mark();
create trigger search_upkeep_artifact_versions_before_truncate before truncate on public.artifact_versions
  for each statement execute function public.search_upkeep_preserve_truncated_markdown();
create trigger search_upkeep_artifact_versions_truncate after truncate on public.artifact_versions
  for each statement execute function public.search_upkeep_truncated('document_version');
