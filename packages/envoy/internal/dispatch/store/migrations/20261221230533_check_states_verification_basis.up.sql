-- Each set records the approved Verification version (0 for live) and the
-- issue's check-state serial at publication. NULL leaves pre-existing sets
-- and inserts by the previous build readable without a table rewrite.
alter table check_state_sets
  -- squawk-ignore prefer-bigint-over-int
  add column approved_verification_version integer,
  add column verification_serial bigint;

-- The previous build can advance the serial without updating a set whose
-- check IDs did not change. Wake the new settler after that publication,
-- even if the previous build also drained every owed mark.
create function check_states_notify_unstamped_publication() returns trigger language plpgsql as $$
begin
  if exists (
    select 1 from check_state_sets
    where issue_key = new.issue_key and verification_serial is distinct from new.serial
  ) then
    perform pg_notify('dispatch_check_states_owed', '');
  end if;
  return new;
end $$;

create trigger check_states_notify_unstamped_publication
  after insert or update of serial on check_state_serials
  for each row execute function check_states_notify_unstamped_publication();
