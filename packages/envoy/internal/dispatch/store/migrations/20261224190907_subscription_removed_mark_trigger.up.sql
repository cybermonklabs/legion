-- The refusal of a subscription.removed that lacks the native removal step's mark once the step's
-- turn-on record (native_removal_latch, migration 20261224190900) exists.
--
-- Every build that reads the turn-on record writes native_removal_protocol 1 in the payload of every
-- subscription.removed it appends, at either value of the step. A build before it writes none: it
-- completes a follow removal from the listener alone, and an older process can still serve once the
-- record exists, a lapsed one whose return the registration trigger refuses
-- (20261224190902_native_removal_protocol) or one older than server_processes, which registers
-- nothing. events_subscription_removed_mark refuses its completion, so its removal answers an error,
-- never 204, and stays pending until a sweep of a build with the mark completes it. The WHEN clause
-- admits only an unmarked subscription.removed, so every other insert on events runs no part of it.
-- With no record it refuses nothing, so no down migration ships.
--
-- The function reads the record in a statement of its own and, where it exists, refuses the insert
-- with check_violation naming events and the record. Every name is written with its schema, and
-- every function it calls with pg_catalog: the function runs under the caller's search_path, and a
-- login that can create objects in schema public must not be able to put a name of its own ahead of
-- these.
--
-- It is a migration of its own, apart from the protocol migration, since the runner applies each
-- migration in a transaction of its own: no transaction holds events while it waits for
-- server_processes, or the other way round.
--
-- Locks: the CREATE TRIGGER takes SHARE ROW EXCLUSIVE on events under the runner's lock_timeout and
-- holds it until the migration commits, so writes of events wait for it, and reads of events do not.
-- It locks no other table.
create function public.subscription_removed_mark() returns trigger language plpgsql as $$
begin
  if exists (select from public.native_removal_latch) then
    raise exception using
      errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a subscription.removed without native_removal_protocol: the native removal step''s turn-on record (native_removal_latch) exists, and only a build at the step''s protocol completes a follow removal beside it',
        tg_table_name);
  end if;
  return new;
end $$;

create trigger events_subscription_removed_mark before insert on public.events
  for each row when (new.type = 'subscription.removed' and (new.payload ->> 'native_removal_protocol') is null)
  execute function public.subscription_removed_mark();
