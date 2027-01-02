-- pgmigrate:non-transactional
drop index concurrently if exists public.workflow_tuples_one_step_placement;
