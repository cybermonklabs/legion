-- replaces: 20261206010000_priority_tuples_priority_members_exclusive.up.sql sha256:d60b0c518b211e23b19d02bcb8df98e487c5f063bba1b42e8ed341eac1257285
-- replaces: 20261206010000_priority_tuples_priority_members_exclusive.up.sql sha256:bd6bbac3b07b91632de211e70cdccb90f02b4099c8d00514cc6425b4c02b88e9
-- replaces: 20261206010000_priority_tuples_priority_members_exclusive.up.sql sha256:7ceeca67b5f6e8b9295e58b1330284f73a32ef235d64dfc5fbb16aebe39e82c6
set local lock_timeout = '500ms';

create or replace function priority_members_mark_exclusive() returns trigger language plpgsql as $$
begin
  perform pg_catalog.set_config('dispatch.priority_members_exclusive', 'on', true);
  return null;
end $$;

create trigger priority_tuples_priority_members_exclusive
  after insert on priority_tuples
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_members_mark_exclusive();
