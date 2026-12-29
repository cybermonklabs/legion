-- Apply only after every serving process runs events.LogWaker, which observes
-- committed events without a notification from their writing transaction.
-- This file touches events alone; search queue cleanup commits separately.
-- The timeout bounds lock acquisition, not the granted lock through commit.
set local lock_timeout = '1s';

drop trigger if exists events_notify on public.events;
drop function if exists public.events_notify();
