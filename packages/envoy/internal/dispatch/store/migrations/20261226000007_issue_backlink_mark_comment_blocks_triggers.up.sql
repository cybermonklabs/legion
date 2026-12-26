-- replaces: 20261226000007_issue_backlink_mark_comment_blocks_triggers.up.sql sha256:a633d422e262c1b080a3eb9dd4f31abf2f2bf697ed84cfe48550e9202b729883
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_comment_blocks_insert after insert on public.comment_blocks
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_comment_blocks();
create trigger issue_backlink_mark_comment_blocks_update after update on public.comment_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_comment_blocks();
create trigger issue_backlink_mark_comment_blocks_delete after delete on public.comment_blocks
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_comment_blocks();
create trigger issue_backlink_mark_comment_blocks_truncate before truncate on public.comment_blocks
  for each statement execute function public.issue_backlink_mark_truncate();
