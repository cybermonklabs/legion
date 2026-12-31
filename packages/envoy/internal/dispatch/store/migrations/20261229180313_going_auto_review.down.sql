alter table going_plan_rows drop column review;
update going_plans set approver_kind = null where approver_kind = 'auto_review';
alter table going_plans drop constraint going_plans_approver_check;
alter table going_plans add constraint going_plans_approver_check check (
    (approver_kind is null or approver_kind in ('sign_in', 'iap', 'header')) and
    ((approver_kind is not distinct from 'sign_in') =
      (approver_generation is not null and approver_expires_at is not null))
  ) not valid;
