-- A statement that inserts an announcement of the fleet's build (server_build_announcements)
-- notifies dispatch_build_announced (startup.AnnouncedChannel) at its commit, once whatever number
-- of rows it inserted, and a statement that inserted none notifies nothing. Every process's
-- announcer waits on that channel and on the registry's members (processes.MembershipChannel), so
-- a process whose bus answers publishes, at the insert's notification, what a process whose bus is
-- down announced, and every process's /healthz fleet_commit reads the new announcement then.
--
-- The trigger reads the rows its statement inserted through a transition table, since a statement
-- trigger fires for a statement that inserted no row too.
--
-- The migration only adds objects: the release before reads and writes
-- server_build_announcements as it did, and never listens on the channel. Its announcing insert
-- still fires the trigger, so that commit now carries a notification, and with it the lock a
-- notifying commit holds through its commit (PreCommit_Notify in PostgreSQL's
-- src/backend/commands/async.c). Creating the trigger takes server_build_announcements' SHARE ROW
-- EXCLUSIVE for the catalog write, which an announcer's insert or publish queues behind for that
-- moment, under the runner's lock timeout.
create function server_build_announcements_notify() returns trigger
  language plpgsql as $$
begin
  if exists (select from server_build_announcements_added) then
    perform pg_notify('dispatch_build_announced', '');
  end if;
  return null;
end
$$;

create trigger server_build_announcements_notify after insert on server_build_announcements
  referencing new table as server_build_announcements_added
  for each statement execute function server_build_announcements_notify();
