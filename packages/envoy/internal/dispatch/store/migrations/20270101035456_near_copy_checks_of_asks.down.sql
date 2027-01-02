-- Deletes the record of every comparison of a new question with the answered ones.
delete from public.near_copy_checks where kind = 'ask';
alter table public.near_copy_checks
  drop constraint near_copy_checks_kind,
  drop constraint near_copy_checks_issue,
  drop constraint near_copy_checks_ask,
  drop constraint near_copy_checks_reason_check,
  add constraint near_copy_checks_check1 check ((outcome = 'refused') = (spec is not null)),
  add constraint near_copy_checks_check2 check ((outcome = 'refused') = (issue_key is null)),
  add constraint near_copy_checks_reason_check check (reason in ('bound', 'failed', 'unrecorded')),
  drop column kind,
  drop column detail;
