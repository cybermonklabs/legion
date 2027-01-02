-- 20270102032000_key_fill_leaves_architecture_tables.up.sql
--
-- The key fill walks component_facts and spec_sources no more. Files after this one drop both tables. This file comes first,
-- because it locks neither.
--
-- The rows of key_fills stay, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. Each gets both times, because the fill of an earlier release passes over a step at once only
-- where the row has both.
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('component_facts', now(), now()), ('spec_sources', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
