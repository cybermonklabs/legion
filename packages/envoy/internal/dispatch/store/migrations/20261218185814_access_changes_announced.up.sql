-- 20261218185814_access_changes_announced.up.sql
--
-- A change of a person's member kind (people.member_kind), which decides the projects a viewer
-- sees (access.VisibleProjectsSQL), notifies dispatch_access_changed (store.AccessChangedChannel)
-- at commit, as the access package's writes already do in Go (store.AnnounceAccessChange). A
-- trigger, so a write announces itself whoever makes it, an operator's statement included; it
-- fires only where the value changed, so a sign-in's update of people announces nothing. The
-- function runs as the writer: pg_notify needs no privilege. The next migration hangs it on
-- agent_tokens.projects in a transaction of its own, so neither holds two tables' locks at once.
--
-- The create takes people's SHARE ROW EXCLUSIVE; a write of people waits behind it for at most the
-- runner's lock timeout of each attempt (pgmigrate.LockTimeout, 5 s). The release before reads and
-- writes people as it did; rollback is an image rollback, and the trigger announces to nobody.
create function access_change_announced() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_access_changed', '');
  return null;
end $$;
create trigger people_member_kind_announced after update of member_kind on people
  for each row when (old.member_kind is distinct from new.member_kind)
  execute function access_change_announced();
