-- A parent change can invalidate an approval without a new review. An older
-- settler may drain the ordinary issue-tree mark without repairing that basis.
create function check_states_owe_reparented_approval() returns trigger language plpgsql as $$
begin
  insert into check_state_serials (issue_key, serial, basis_owed)
    values (new.key, 0, pg_current_xact_id())
    on conflict (issue_key) do update set basis_owed = excluded.basis_owed;
  perform pg_notify('dispatch_check_states_owed', '');
  return null;
end $$;

create trigger check_states_owe_reparented_approval
  after update of parent_key on issues for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function check_states_owe_reparented_approval();
