-- 20270102071502_delivery_intents_first_tries_unannounced.up.sql: a delivery intent that is written in the commit of its
-- event notifies no outbox.
--
-- A commit that notifies holds one lock of the whole PostgreSQL instance until its WAL is flushed. The event of such an
-- intent wakes the outbox itself. The batch of that event sends the intent, and then wakes the pass over the intents that it
-- left. The two rows have one created_at, the time of their transaction. An event of an earlier commit wakes nobody again, so
-- each other intent still notifies: that of a Retry, also of the first one of an answer, which was stored with no attempt; an
-- intent with no event; and an insert that finds the row of its attempt and adds none, since its caller then makes that row
-- due again.
--
-- The function reads events with the rights of its caller. An event that a row policy hides from the caller does not count, nor
-- one whose row is not there yet (name_recipient_of_older_reply), so such an intent notifies where it need not.
--
-- In the release before, the batch sends and wakes as here. Without NATS no batch runs, and that release then finds an intent
-- that notified nobody at the next pass, at most one minute later (outbox.adoptEvery). So while it serves, a direct message
-- can wait that minute too, and not a mention alone.
--
-- CREATE OR REPLACE TRIGGER takes SHARE ROW EXCLUSIVE on delivery_intents, which holds back its writers and no reader. The
-- timeout bounds the wait for that lock. The lock comes first, so no insert runs the new function under the old trigger.
set local lock_timeout = '1s';
lock table public.delivery_intents in share row exclusive mode;

create or replace function public.delivery_intents_notify() returns trigger
language plpgsql as $$
begin
  if not exists (select from inserted) or exists (
    select from inserted intent
    where not exists (select from public.events event where event.id = intent.event_id and event.created_at = intent.created_at)
  ) then
    perform pg_notify('dispatch_delivery_intents', '');
  end if;
  return null;
end $$;

create or replace trigger delivery_intents_notify after insert on public.delivery_intents
  referencing new table as inserted for each statement execute function public.delivery_intents_notify();
