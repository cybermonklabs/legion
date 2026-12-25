-- Run only after the bridge has stopped reporting awaiting_take and every awaiting_take hold has
-- cleared. One statement keeps the check and the migration record intact if an attempt still
-- holds awaiting_take: the check is added validated, a scan of message_deliveries under the lock
-- that refuses such a row, and then replaced not valid, as the schema before the up file held it.
do $$
begin
  lock table message_deliveries in access exclusive mode;
  alter table message_deliveries drop constraint message_delivery_held_reason_valid;
  alter table message_deliveries add constraint message_delivery_held_reason_valid
    check (held_reason in ('record_unsaved', 'behind_undecided', 'undecided_input'));
  alter table message_deliveries
    drop constraint message_delivery_held_reason_valid,
    add constraint message_delivery_held_reason_valid
      check (held_reason in ('record_unsaved', 'behind_undecided', 'undecided_input')) not valid;
  delete from schema_migrations where version = 20261214211525;
end $$;
