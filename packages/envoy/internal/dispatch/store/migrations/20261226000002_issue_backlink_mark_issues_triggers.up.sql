-- replaces: 20261226000002_issue_backlink_mark_issues_triggers.up.sql sha256:0c21baf541e963b8ef93e6eb9f870805ec8afcf3d4046a9334722839d22b1cb6
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_issues_insert after insert on public.issues
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_issues();
create trigger issue_backlink_mark_issues_update after update on public.issues
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_issues();
create trigger issue_backlink_mark_issues_delete after delete on public.issues
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_issues();
create trigger issue_backlink_mark_issues_truncate before truncate on public.issues
  for each statement execute function public.issue_backlink_mark_truncate();
