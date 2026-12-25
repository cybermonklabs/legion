-- A review can change which Verification counts without updating the block index.
-- Leave a mark for existing readers and stamp the issue's publication row as owed.
-- An old settler can drain the ordinary mark but cannot clear this stamp.
-- The transaction ID lets a settle clear only the stamp it saw before computing.
alter table check_state_sets add column verification_serial bigint;
alter table check_state_serials add column verification_serial bigint, add column basis_owed xid8;

-- The ALTER already locks this table. No existing row meets the predicate, and
-- there is one row per issue, not one per head.
-- squawk-ignore require-concurrent-index-creation
create index check_state_serials_verification_owed on check_state_serials (issue_key)
  where basis_owed is not null or verification_serial <> serial;

create function check_states_owe_verification_approval() returns trigger language plpgsql as $$
declare
  owed text;
begin
  select a.issue_key into owed from artifacts a
  where a.id = new.artifact_id
    and (a.role = 'verification' or (a.role is null and a.issue_key is not null and a.slug = 'verification-md'));
  if owed is not null then
    insert into check_state_serials (issue_key, serial, basis_owed)
      values (owed, 0, pg_current_xact_id())
      on conflict (issue_key) do update set basis_owed = excluded.basis_owed;
    perform check_states_owe(owed);
  end if;
  return null;
end $$;

-- The previous publisher can advance the issue serial without stamping it or
-- updating its sets. An old insert can also leave an unstamped set.
create function check_states_notify_unstamped_publication() returns trigger language plpgsql as $$
begin
  if new.verification_serial is not null or exists (
    select 1 from check_state_sets where issue_key = new.issue_key and verification_serial is null
  ) then
    perform pg_notify('dispatch_check_states_owed', '');
  end if;
  return null;
end $$;

create trigger check_states_notify_unstamped_publication
  after insert or update of serial on check_state_serials for each row
  when (new.verification_serial is distinct from new.serial)
  execute function check_states_notify_unstamped_publication();

create trigger check_states_owe_verification_approval after insert on artifact_reviews
  for each row when (new.state in ('approved', 'changes_requested'))
  execute function check_states_owe_verification_approval();
