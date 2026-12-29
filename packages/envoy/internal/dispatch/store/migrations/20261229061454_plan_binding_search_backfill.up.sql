-- Tracks the search rebuild after the forward normalizer is installed.
-- The same cursor serves databases with or without the original synchronous rebuild.
-- This migration locks only the table it creates. An image rollback leaves its cursor in place.

create table public.plan_binding_search_backfill (
  singleton boolean generated always as (true) stored primary key,
  phase text not null default 'fence',
  after_key text,
  -- squawk-ignore prefer-bigint-over-int
  after_seq integer not null default 0,
  paused boolean not null default false
);
insert into public.plan_binding_search_backfill default values;
