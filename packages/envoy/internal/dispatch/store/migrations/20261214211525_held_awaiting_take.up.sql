-- Existing rows already satisfy the narrower check. NOT VALID scans no row while the catalog
-- change holds ACCESS EXCLUSIVE on message_deliveries; every later write is checked against the
-- wider set. The session check is unchanged: no session is held for awaiting_take. The earlier
-- release writes no awaiting_take and serves a stored one as it is.
alter table message_deliveries
  -- The same ALTER TABLE re-adds the widened check, which still admits every earlier value.
  -- squawk-ignore ban-drop-constraint
  drop constraint message_delivery_held_reason_valid,
  add constraint message_delivery_held_reason_valid
    check (held_reason in ('record_unsaved', 'behind_undecided', 'undecided_input', 'awaiting_take')) not valid;
