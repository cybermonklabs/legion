-- 20261218185814_access_changes_announced.up.sql
--
-- A change of a person's member kind (people.member_kind) notifies dispatch_access_changed
-- (store.AccessChangedChannel) at commit, as the access package's writes of a project's owner,
-- visibility and access list and of a group already do in Go (store.AnnounceAccessChange): the
-- member kind decides the projects a viewer sees (access.VisibleProjectsSQL), so a reader that
-- holds a viewer, a socket or a cached answer reads it again on the notification. A trigger rather
-- than a notify in Go, so a write announces itself whoever makes it: an operator's statement, and
-- the writers a later release adds. Postgres folds the repeats of one transaction into one
-- notification, and sends none for a transaction that rolls back. The trigger fires only where the
-- value changed, so a sign-in's update of people announces nothing. The function runs as the
-- writer (it is no security definer): pg_notify needs no privilege. The next migration hangs the
-- same function on agent_tokens.projects, in a transaction of its own, so neither holds two
-- tables' locks at once.
--
-- The create takes people's SHARE ROW EXCLUSIVE for its catalog write. While it waits for that
-- lock behind a writer, a write of people queues behind the create, for at most the runner's lock
-- timeout of each attempt (pgmigrate.LockTimeout, 5 s), after which the attempt gives the lock up
-- and the writes go on. The release before this one reads and writes people as it did, and a
-- rollback to it is an image rollback: the trigger stays and announces to a release that does not
-- listen.
create function access_change_announced() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_access_changed', '');
  return null;
end $$;
create trigger people_member_kind_announced after update of member_kind on people
  for each row when (old.member_kind is distinct from new.member_kind)
  execute function access_change_announced();
