-- Auto-review approves the rows its judgment passes: the plan's approver is auto_review, with no
-- sign-in generation. The old check already proves the existing rows satisfy the widened one.
-- The add below puts the same check back, widened by one approver kind, in the same transaction.
-- squawk-ignore ban-drop-constraint
alter table going_plans drop constraint going_plans_approver_check;
alter table going_plans add constraint going_plans_approver_check check (
    (approver_kind is null or approver_kind in ('sign_in', 'iap', 'header', 'auto_review')) and
    ((approver_kind is not distinct from 'sign_in') =
      (approver_generation is not null and approver_expires_at is not null))
  ) not valid;

-- How Auto-review judged each row of a plan in that mode: passed or waits, and why.
alter table going_plan_rows add column review jsonb;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (review) on public.going_plan_rows to dispatch_reader;
    end if;
end
$$;
