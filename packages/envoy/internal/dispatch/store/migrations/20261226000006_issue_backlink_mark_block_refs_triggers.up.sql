-- replaces: 20261226000006_issue_backlink_mark_block_refs_triggers.up.sql sha256:56269951ca4f7fb826311e50724b9be5b32299b5e598ce14392c89cd7e87abb5
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_block_refs_insert after insert on public.block_refs
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_block_refs();
create trigger issue_backlink_mark_block_refs_update after update on public.block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_block_refs();
create trigger issue_backlink_mark_block_refs_delete after delete on public.block_refs
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_block_refs();
create trigger issue_backlink_mark_block_refs_truncate before truncate on public.block_refs
  for each statement execute function public.issue_backlink_mark_truncate();
