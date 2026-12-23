-- A statement that adds a process to the registry (server_processes: a registration, or a
-- heartbeat that writes a pruned row again) or removes one (a deregistration, a prune) notifies
-- dispatch_server_processes (processes.MembershipChannel) at its commit, once whatever number of
-- rows it wrote, and a statement that wrote none notifies nothing, so the prune that finds no row
-- each minute wakes no one. A heartbeat is an update and fires neither trigger: it changes no
-- member, and the one heartbeat that does, the renewal of a row that had lapsed, notifies from
-- processes itself. The loops that read who the members are wake on the channel.
--
-- Each trigger reads the rows its statement wrote through a transition table, which Postgres
-- takes for a trigger of one event alone, so there are two.
--
-- The migration only adds objects: the release before reads and writes server_processes as it
-- did, and never listens on the channel. Its registrations, deregistrations and prunes still fire
-- the triggers when they write a row, so each of those commits now carries a notification, and
-- with it the lock a notifying commit holds through its commit (PreCommit_Notify in PostgreSQL's
-- src/backend/commands/async.c). Creating the triggers takes server_processes' SHARE ROW
-- EXCLUSIVE for the catalog write, which the heartbeats' updates queue behind for that moment,
-- under the runner's lock timeout.
create function server_processes_membership_notify() returns trigger
  language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if exists (select from server_processes_joined) then
      perform pg_notify('dispatch_server_processes', '');
    end if;
  elsif exists (select from server_processes_left) then
    perform pg_notify('dispatch_server_processes', '');
  end if;
  return null;
end
$$;

create trigger server_processes_joined after insert on server_processes
  referencing new table as server_processes_joined
  for each statement execute function server_processes_membership_notify();

create trigger server_processes_left after delete on server_processes
  referencing old table as server_processes_left
  for each statement execute function server_processes_membership_notify();
