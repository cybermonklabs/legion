-- 20270102071502_delivery_intents_first_tries_unannounced.up.sql: the first delivery intent of a post notifies no outbox.
--
-- A commit that notifies holds one lock of the whole PostgreSQL instance until its WAL is flushed. The event of such an
-- intent wakes the outbox itself. The batch of that event sends the intent, and then wakes the pass over the intents that it
-- left. An intent with no new event of its own still notifies: a retry, which has a later attempt; an intent with no event;
-- and an insert that finds the row of its attempt and adds none, since its caller then makes that row due again.
--
-- In the release before, the batch sends and wakes as here. Without NATS no batch runs, and that release then finds a first
-- intent at the next pass, at most one minute later (outbox.adoptEvery).
--
-- CREATE OR REPLACE TRIGGER takes SHARE ROW EXCLUSIVE on delivery_intents, which holds back its writers and no reader. The
-- timeout bounds the wait for that lock. The lock comes first, so no insert runs the new function under the old trigger.
set local lock_timeout = '1s';
lock table public.delivery_intents in share row exclusive mode;

create or replace function public.delivery_intents_notify() returns trigger
language plpgsql as $$
begin
  if not exists (select from inserted) or exists (select from inserted where attempt > 1 or event_id is null) then
    perform pg_notify('dispatch_delivery_intents', '');
  end if;
  return null;
end $$;

create or replace trigger delivery_intents_notify after insert on public.delivery_intents
  referencing new table as inserted for each statement execute function public.delivery_intents_notify();
