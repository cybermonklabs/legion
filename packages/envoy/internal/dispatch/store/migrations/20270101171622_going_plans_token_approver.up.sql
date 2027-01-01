-- A filing run approves its plan at its start with the credential the run carries, and a personal
-- token can start one: the plan's approver is then token, with no sign-in generation. The old check
-- already proves the existing rows satisfy the widened one, and the widened check replaces it in the same transaction.
-- squawk-ignore ban-drop-constraint
alter table going_plans drop constraint if exists going_plans_approver_check;
alter table going_plans add constraint going_plans_approver_check check (
    (approver_kind is null or approver_kind in ('sign_in', 'iap', 'header', 'auto_review', 'token')) and
    ((approver_kind is not distinct from 'sign_in') =
      (approver_generation is not null and approver_expires_at is not null))
  ) not valid;
