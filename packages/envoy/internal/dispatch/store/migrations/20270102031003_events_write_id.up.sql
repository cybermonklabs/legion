-- pgmigrate:non-transactional
-- Keeps each id of a status write to one event, in place of the key of event_write_ids. Two spellings of one UUID that differ
-- in case are one id. The server knows a repeated id by the name of this index.
create unique index concurrently if not exists events_write_id
  on public.events (lower(payload->>'write_id')) where payload->>'write_id' is not null;
