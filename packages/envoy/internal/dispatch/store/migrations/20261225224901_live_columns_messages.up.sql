-- Nullable live-source columns on messages precede every dependent stamper.
set local lock_timeout = '3s';
alter table public.messages add column if not exists undelivered_role text, add column if not exists undelivered_event_ids bigint[];
