-- Drops what 20270101221033_comments_check_in_report.up.sql adds. Run the down files of
-- 20270101221035 and 20270101221034 first.
set local lock_timeout = '500ms';

alter table public.comments
  -- squawk-ignore ban-drop-constraint
  drop constraint if exists comments_check_in_report_both,
  -- squawk-ignore ban-drop-column
  drop column if exists check_in_due_at,
  -- squawk-ignore ban-drop-column
  drop column if exists check_in_id;
