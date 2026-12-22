-- Primary document ownership can change which issue text is embedded. Record the affected
-- issues after the write, and reset their base classes on a truncate. Lock artifacts alone.
set local lock_timeout = '500ms';

create function public.search_upkeep_artifacts_mark() returns trigger
language plpgsql as $$
declare
  v_keys text[];
begin
  if (select marking from public.search_upkeep_state where id) is not true then
    return null;
  end if;
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct issue_key) into v_keys from new_rows where is_primary;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct issue_key) into v_keys from old_rows where is_primary;
  else
    v_keys := array[case when old.is_primary then old.issue_key end,
                    case when new.is_primary then new.issue_key end];
  end if;
  perform public.search_upkeep_touch_issues(v_keys);
  perform public.search_upkeep_emit_issue_text(v_keys);
  return null;
end $$;

create trigger search_upkeep_artifacts_insert after insert on public.artifacts
  referencing new table as new_rows for each statement execute function public.search_upkeep_artifacts_mark();
create trigger search_upkeep_artifacts_delete after delete on public.artifacts
  referencing old table as old_rows for each statement execute function public.search_upkeep_artifacts_mark();
create trigger search_upkeep_artifacts_update after update of issue_key, is_primary on public.artifacts
  for each row when ((old.issue_key, old.is_primary) is distinct from (new.issue_key, new.is_primary)
                     and (old.is_primary or new.is_primary))
  execute function public.search_upkeep_artifacts_mark();
create trigger search_upkeep_artifacts_truncate after truncate on public.artifacts
  for each statement execute function public.search_upkeep_truncated();
