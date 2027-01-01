-- pgmigrate:non-transactional
-- 20270101114858_events_check_in_reminded.up.sql: bound the read of one check-in's reminder events.
-- The payload uses fixed-width UTC time so its text can be indexed in timestamp order.
create index concurrently if not exists events_check_in_reminded
    on public.events ((payload->>'check_in_id'), ((payload->>'inserted_at') collate "C"), id, (payload->>'session_id'))
    where type = 'check_in.reminded';
