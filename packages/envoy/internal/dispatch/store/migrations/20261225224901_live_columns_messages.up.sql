-- messages stores what an undelivered notice took from its sources.
set local lock_timeout = '3s';
alter table public.messages add column undelivered_role text, add column undelivered_event_ids bigint[];
