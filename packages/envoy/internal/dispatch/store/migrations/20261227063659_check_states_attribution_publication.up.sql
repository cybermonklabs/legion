-- 20261227063659_check_states_attribution_publication.up.sql
--
-- attribution_serial identifies a publication computed under whole-history attribution semantics.
-- This settler writes it together with serial; older settlers name neither this column nor the
-- attribution repair relation. A publication that advances serial without advancing this stamp
-- appends a new repair mark, even after an earlier repair was acknowledged. The trigger inserts
-- into an append-only relation and takes no row lock there. The ALTER and trigger lock only
-- check_state_serials; the down file removes the trigger and column before the relation's rollback.
alter table check_state_serials add column attribution_serial bigint;

create function check_states_owe_attribution_publication() returns trigger language plpgsql as $$
begin
  if new.serial > 0 and new.attribution_serial is distinct from new.serial
     and (tg_op = 'INSERT' or new.serial is distinct from old.serial)
  then
    insert into check_states_attribution_owed (issue_key) values (new.issue_key);
    perform pg_notify('dispatch_check_states_owed', '');
  end if;
  return null;
end $$;

create trigger check_states_owe_attribution_publication
  after insert or update of serial on check_state_serials
  for each row execute function check_states_owe_attribution_publication();
