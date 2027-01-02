-- The primary key of event_write_ids goes on refusing a repeated write_id, so run this file only
-- while every server that runs still writes that table. The migration's version stays recorded, so
-- the background job of a release that declares the index builds it again at its next round.
drop index concurrently if exists public.events_write_id;
