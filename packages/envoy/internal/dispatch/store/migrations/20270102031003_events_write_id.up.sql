-- pgmigrate:non-transactional
-- Keeps each write_id of a status write on at most one event, on that issue or another. The event
-- holds the id as it was sent, so the key is its lower case: a UUID in upper case is the same id.
-- The server answers 409 WRITE_ID_TAKEN where an insert violates the index of this name.
create unique index concurrently if not exists events_write_id
    on public.events (lower(payload->>'write_id'))
    where payload->>'write_id' is not null;
