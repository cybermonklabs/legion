-- replaces: 20261226000009_issue_backlink_mark_message_blocks_triggers.up.sql sha256:7129b96af8fbe9a68d6346553e46d4745b782bb5af01ec87838e1479e355872c
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_message_blocks_insert after insert on public.message_blocks
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_message_blocks();
create trigger issue_backlink_mark_message_blocks_update after update on public.message_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_message_blocks();
create trigger issue_backlink_mark_message_blocks_delete after delete on public.message_blocks
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_message_blocks();
create trigger issue_backlink_mark_message_blocks_truncate before truncate on public.message_blocks
  for each statement execute function public.issue_backlink_mark_truncate();
