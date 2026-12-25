-- Run only after no release records a handoff or a taken receipt and every taken receipt has
-- been replaced. One statement keeps the check and the migration record intact if an attempt
-- still holds a taken receipt: the receipt check is added validated, a scan of message_deliveries
-- under the lock that refuses such a row, and then replaced not valid, as the schema before the
-- up file held it.
do $$
begin
  lock table message_deliveries in access exclusive mode;
  alter table message_deliveries drop constraint message_write_receipt_valid;
  alter table message_deliveries add constraint message_write_receipt_valid
    check (write_receipt in ('pending', 'written', 'unconfirmed'));
  alter table message_deliveries
    drop constraint message_write_receipt_valid,
    add constraint message_write_receipt_valid
      check (write_receipt in ('pending', 'written', 'unconfirmed')) not valid;
  alter table message_deliveries
    drop constraint message_delivery_taken_valid,
    drop constraint message_delivery_handoff_recorded,
    drop constraint message_delivery_handoff_valid,
    drop column taken,
    drop column handed_over_at,
    drop column handoff;
  delete from schema_migrations where version = 20261217003000;
end $$;
