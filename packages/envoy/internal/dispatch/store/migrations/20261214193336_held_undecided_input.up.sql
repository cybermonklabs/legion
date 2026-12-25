-- Existing rows already satisfy both narrower checks. NOT VALID scans no row while each catalog
-- change holds ACCESS EXCLUSIVE; every later write is checked against the wider set. The earlier
-- release writes neither new reason.
alter table message_deliveries
  -- The same ALTER TABLE re-adds the widened check, which still admits every earlier value.
  -- squawk-ignore ban-drop-constraint
  drop constraint message_delivery_held_reason_valid,
  add constraint message_delivery_held_reason_valid
    check (held_reason in ('record_unsaved', 'behind_undecided', 'undecided_input')) not valid;
alter table session_holds
  -- The same ALTER TABLE re-adds the widened check, which still admits every earlier value.
  -- squawk-ignore ban-drop-constraint
  drop constraint session_holds_held_reason_check,
  add constraint session_holds_held_reason_check
    check (held_reason in ('record_unsaved', 'behind_undecided', 'undecided_input', 'output_unsaved', 'output_and_messages')) not valid;
