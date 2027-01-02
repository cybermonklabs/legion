-- pgmigrate:non-transactional
-- 20270102122000_events_step_record.up.sql: find the newest step.recorded of one run by the run's id.
create index concurrently if not exists events_step_record
    on public.events ((payload->>'id'), id) where type = 'step.recorded';
