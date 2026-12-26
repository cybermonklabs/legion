-- replaces: 20261226000010_issue_backlink_mark_message_block_refs_triggers.up.sql sha256:9796ee46bc474a99a1d0b8e832831d15d9859d325a9c1c5c1866b499f677cd11
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_message_block_refs_insert after insert on public.message_block_refs
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_message_block_refs();
create trigger issue_backlink_mark_message_block_refs_update after update on public.message_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_message_block_refs();
create trigger issue_backlink_mark_message_block_refs_delete after delete on public.message_block_refs
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_message_block_refs();
create trigger issue_backlink_mark_message_block_refs_truncate before truncate on public.message_block_refs
  for each statement execute function public.issue_backlink_mark_truncate();
