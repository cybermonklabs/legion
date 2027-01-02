-- An earlier server can run with the column in place. Run this only after stopping all builds that read or write it.
-- Dropping the column discards the recorded recipients of approval openings from this release.
set local lock_timeout = '3s';
alter table public.events drop column approval_recipient;

delete from public.schema_migrations where version = 20270102111059;
