-- replaces: 20261226000011_issue_backlink_mark_ask_blocks_triggers.up.sql sha256:11dbb399780f6ebc81ec39018080f307fd8e2e679fd1fcb3d29b524fb0a29e7b
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_ask_blocks_insert after insert on public.ask_blocks
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_ask_blocks();
create trigger issue_backlink_mark_ask_blocks_update after update on public.ask_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_ask_blocks();
create trigger issue_backlink_mark_ask_blocks_delete after delete on public.ask_blocks
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_ask_blocks();
create trigger issue_backlink_mark_ask_blocks_truncate before truncate on public.ask_blocks
  for each statement execute function public.issue_backlink_mark_truncate();
