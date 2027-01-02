-- 20270101224547_merge_bot_readiness_reads_parallel_safe.up.sql
-- merge_bot_readiness_sightings only takes apart the two JSON arrays that it is given.
-- merge_bot_first_readiness_history reads merge_bot_groups and merge_bot_stagings and calls only
-- merge_bot_readiness_sightings. Neither writes, uses a temporary table or changes a setting, so both
-- may run in a parallel worker.
alter function public.merge_bot_readiness_sightings(jsonb, jsonb) parallel safe;
alter function public.merge_bot_first_readiness_history(text, integer[]) parallel safe;
