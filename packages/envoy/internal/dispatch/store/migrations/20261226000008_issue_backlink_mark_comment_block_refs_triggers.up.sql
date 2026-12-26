-- replaces: 20261226000008_issue_backlink_mark_comment_block_refs_triggers.up.sql sha256:31976604083bbef78425642522d600711e6c5544bd3713f564b2213fb6a257cf
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_comment_block_refs_insert after insert on public.comment_block_refs
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_comment_block_refs();
create trigger issue_backlink_mark_comment_block_refs_update after update on public.comment_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_comment_block_refs();
create trigger issue_backlink_mark_comment_block_refs_delete after delete on public.comment_block_refs
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_comment_block_refs();
create trigger issue_backlink_mark_comment_block_refs_truncate before truncate on public.comment_block_refs
  for each statement execute function public.issue_backlink_mark_truncate();
