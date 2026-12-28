<<<<<<< a1e1690b9f169dd82decaf54a11f955a42114bcb
-- Nullable live-source columns on messages precede every dependent stamper.
set local lock_timeout = '3s';
alter table public.messages add column if not exists undelivered_role text, add column if not exists undelivered_event_ids bigint[];
||||||| refs/scratch/i20now
=======
-- messages stores what an undelivered notice took from its sources.
set local lock_timeout = '3s';
alter table public.messages add column undelivered_role text, add column undelivered_event_ids bigint[];
>>>>>>> c61646089d
