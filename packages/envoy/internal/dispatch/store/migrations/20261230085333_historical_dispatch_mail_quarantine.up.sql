-- Inventory rows hold audit evidence. A candidate listener's verified quarantine enables release.
set local lock_timeout = '3s';
alter table public.historical_dispatch_mail add column quarantined_at timestamptz;
