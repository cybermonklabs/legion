-- The comparisons that were not made for the reason day get the reason time.
set local lock_timeout = '500ms';

alter table public.near_copy_checks
  drop constraint near_copy_checks_reason_check;
update public.near_copy_checks set reason = 'time' where kind = 'ask' and reason = 'day';
alter table public.near_copy_checks
  add constraint near_copy_checks_reason_check check (reason = 'unrecorded' or case kind
    when 'ask' then reason in ('time', 'unread', 'search', 'model', 'private', 'off')
    else reason in ('bound', 'failed') end) not valid;
