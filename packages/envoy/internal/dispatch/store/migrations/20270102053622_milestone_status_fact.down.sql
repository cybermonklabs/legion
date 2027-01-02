set local lock_timeout = '500ms';
alter table public.workflow_tuples drop constraint if exists workflow_milestone_status_fact_shape;
