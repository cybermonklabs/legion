-- Gives each insert of a delivery intent its notification back. Only a server without NATS of the release before sends a
-- first intent sooner with it: in one minute at most without it, at once with it. Stop each build that holds the up file
-- first, or it runs that file again at its next boot.
-- Run as the migration login with libpq connection variables:
-- PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s -c search_path=public' \
--   psql -v ON_ERROR_STOP=1 -f <this-file>
-- This file owns its transaction; omit --single-transaction. Run it again when it ends on the lock timeout.
begin;
set local lock_timeout = '1s';

lock table public.delivery_intents in share row exclusive mode;

create or replace function public.delivery_intents_notify() returns trigger
language plpgsql as $$
begin
    perform pg_notify('dispatch_delivery_intents', '');
    return null;
end $$;

create or replace trigger delivery_intents_notify after insert on public.delivery_intents
  for each statement execute function public.delivery_intents_notify();

delete from public.schema_migrations where version = 20270102071502;
commit;
