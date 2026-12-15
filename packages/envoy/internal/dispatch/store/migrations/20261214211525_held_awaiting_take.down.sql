-- Run only after the bridge has stopped reporting awaiting_take and every awaiting_take hold has
-- cleared. One statement keeps the check and the migration record intact if an attempt still
-- holds awaiting_take. The validated check scans message_deliveries while the lock is held.
do $$
begin
  lock table message_deliveries in access exclusive mode;
  alter table message_deliveries drop constraint message_delivery_held_reason_valid;
  alter table message_deliveries add constraint message_delivery_held_reason_valid
    check (held_reason in ('record_unsaved', 'behind_undecided', 'undecided_input'));
  delete from schema_migrations where version = 20261214211525;
end $$;
