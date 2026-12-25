-- A nullable addition rewrites no row and holds ACCESS EXCLUSIVE on message_deliveries only for
-- the catalog change. NOT VALID scans no row; every later write is checked. The earlier release
-- neither reads nor writes the handoff and taken columns, writes no taken receipt, and serves a
-- stored one as it is.
alter table message_deliveries
  add column handoff text,
  add column handed_over_at timestamptz,
  add column taken jsonb,
  add constraint message_delivery_handoff_valid check (handoff in ('pending', 'recorded')) not valid,
  add constraint message_delivery_handoff_recorded
    check ((handoff is not distinct from 'recorded') = (handed_over_at is not null)) not valid,
  add constraint message_delivery_taken_valid
    check (taken is null or (write_receipt = 'taken' and taken->>'reason' in ('row_unsaved', 'turn_incomplete'))) not valid,
  -- The same ALTER TABLE re-adds the widened check, which still admits every earlier value.
  -- squawk-ignore ban-drop-constraint
  drop constraint message_write_receipt_valid,
  add constraint message_write_receipt_valid
    check (write_receipt in ('pending', 'written', 'unconfirmed', 'taken')) not valid;
