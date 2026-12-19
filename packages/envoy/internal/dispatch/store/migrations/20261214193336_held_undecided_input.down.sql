-- Run only after 20261214211525_held_awaiting_take is rolled back, which replaces the attempt
-- check again, and after every undecided_input hold, of an attempt or a session, and every
-- output_and_messages session hold has drained. One statement keeps both checks and the migration
-- record intact if a row still holds either reason or that later migration is still recorded: the
-- runner would not apply it again, so its widening would be lost. Each check is added validated,
-- a scan of its table under the lock that refuses such a row, and then replaced not valid, as the
-- schema before the up file held it. The locks come first, so a runner cannot record that
-- migration between the guard and the change.
do $$
begin
  lock table message_deliveries, session_holds in access exclusive mode;
  if exists (select 1 from schema_migrations where version = 20261214211525) then
    raise exception 'roll back 20261214211525_held_awaiting_take first: it replaces message_delivery_held_reason_valid and is still recorded';
  end if;
  alter table message_deliveries drop constraint message_delivery_held_reason_valid;
  alter table message_deliveries add constraint message_delivery_held_reason_valid
    check (held_reason in ('record_unsaved', 'behind_undecided'));
  alter table session_holds drop constraint session_holds_held_reason_check;
  alter table session_holds add constraint session_holds_held_reason_check
    check (held_reason in ('record_unsaved', 'behind_undecided', 'output_unsaved'));
  alter table message_deliveries
    drop constraint message_delivery_held_reason_valid,
    add constraint message_delivery_held_reason_valid
      check (held_reason in ('record_unsaved', 'behind_undecided')) not valid;
  alter table session_holds
    drop constraint session_holds_held_reason_check,
    add constraint session_holds_held_reason_check
      check (held_reason in ('record_unsaved', 'behind_undecided', 'output_unsaved')) not valid;
  delete from schema_migrations where version = 20261214193336;
end $$;
