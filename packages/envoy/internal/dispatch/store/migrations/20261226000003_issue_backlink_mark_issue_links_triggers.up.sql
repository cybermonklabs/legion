-- replaces: 20261226000003_issue_backlink_mark_issue_links_triggers.up.sql sha256:6f89ad4e5bf70f6bbc0805f5358ecfca6f6278ba64c592232ed352f5b85ea81d
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_issue_links_insert after insert on public.issue_links
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_issue_links();
create trigger issue_backlink_mark_issue_links_update after update on public.issue_links
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_issue_links();
create trigger issue_backlink_mark_issue_links_delete after delete on public.issue_links
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_issue_links();
create trigger issue_backlink_mark_issue_links_truncate before truncate on public.issue_links
  for each statement execute function public.issue_backlink_mark_truncate();
