-- 20270102132041_near_copy_checks_reason_day.up.sql
--
-- The comparison of a new question with the answered ones can also be not made for the reason day: the comparisons of that
-- UTC day, of all servers together, are spent.
--
-- The release before writes and reads on. It writes no such row, and it reads a reason as text. So a rollback is an image
-- rollback.
--
-- Locks. ACCESS EXCLUSIVE on near_copy_checks until commit. The check is not valid, so no row is read, and it allows every
-- reason that the one before it allows.
set local lock_timeout = '500ms';

alter table public.near_copy_checks
  -- squawk-ignore ban-drop-constraint
  drop constraint near_copy_checks_reason_check,
  add constraint near_copy_checks_reason_check check (reason = 'unrecorded' or case kind
    when 'ask' then reason in ('time', 'unread', 'search', 'model', 'private', 'off', 'day')
    else reason in ('bound', 'failed') end) not valid;
