-- Put back the functions that update a slot's row and never create one. They need the row of every
-- slot, which the down file of the next migration puts back: run that one first.
drop function if exists public.search_upkeep_try_slots(int[]);

create or replace function public.search_upkeep_touch_slots(p_slots int[]) returns void
language plpgsql as $$
begin
  with locked as materialized (
    select s.slot from public.search_upkeep_window_slots s where s.slot = any(p_slots)
      and s.xmin <> pg_catalog.pg_current_xact_id()::xid
    order by s.slot for no key update
  )
  update public.search_upkeep_window_slots s set touched = s.touched + 1
  from locked where s.slot = locked.slot;
end $$;

create or replace function public.search_upkeep_preserve_truncated_markdown() returns trigger
language plpgsql as $$
begin
  -- Wait for every mark writer before reading the retained text, even one that committed
  -- while TRUNCATE was waiting. At repeatable read this instead raises 40001.
  perform public.search_upkeep_touch_slots(array(select pg_catalog.generate_series(0, 65535)));
  insert into public.search_upkeep_mark_texts (mark_id, markdown)
  select m.id, v.markdown from public.search_upkeep_marks m
  join public.artifact_versions v on v.id = m.version_id where m.source = 'issue_text'
  on conflict (mark_id) do nothing;
  return null;
end $$;

delete from public.schema_migrations where version = 20261230073259;
