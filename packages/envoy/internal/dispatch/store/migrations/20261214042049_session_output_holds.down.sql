-- Run only after 20261214193336_held_undecided_input is rolled back, which replaces the same check,
-- and after the output reporter has stopped and its output holds have drained. One statement keeps
-- the old check and migration record intact if output_unsaved still exists or that later
-- migration is still recorded: the runner would not apply it again, so its widening would be lost.
-- The lock comes first, so a runner cannot record that migration between the guard and the change.
do $$
begin
  lock table session_holds in access exclusive mode;
  if exists (select 1 from schema_migrations where version = 20261214193336) then
    raise exception 'roll back 20261214193336_held_undecided_input first: it replaces session_holds_held_reason_check and is still recorded';
  end if;
  alter table session_holds drop constraint session_holds_held_reason_check;
  alter table session_holds add constraint session_holds_held_reason_check
    check (held_reason in ('record_unsaved', 'behind_undecided'));
  delete from schema_migrations where version = 20261214042049;
end $$;
