-- Existing rows already satisfy the narrower check. NOT VALID avoids scanning them while the
-- catalog change holds ACCESS EXCLUSIVE; every later write is checked against the wider set.
alter table session_holds
  -- The same ALTER TABLE re-adds the widened check, which still admits every earlier value.
  -- squawk-ignore ban-drop-constraint
  drop constraint session_holds_held_reason_check,
  add constraint session_holds_held_reason_check
    check (held_reason in ('record_unsaved', 'behind_undecided', 'output_unsaved')) not valid;
