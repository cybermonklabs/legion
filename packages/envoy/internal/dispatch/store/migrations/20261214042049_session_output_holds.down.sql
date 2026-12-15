-- Run only after the output reporter has stopped and its output holds have drained.
-- One statement keeps the old check and migration record intact if output_unsaved still exists.
do $$
begin
  lock table session_holds in access exclusive mode;
  alter table session_holds drop constraint session_holds_held_reason_check;
  alter table session_holds add constraint session_holds_held_reason_check
    check (held_reason in ('record_unsaved', 'behind_undecided'));
  delete from schema_migrations where version = 20261214042049;
end $$;
