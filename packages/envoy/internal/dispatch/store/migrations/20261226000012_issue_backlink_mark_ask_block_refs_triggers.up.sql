-- replaces: 20261226000012_issue_backlink_mark_ask_block_refs_triggers.up.sql sha256:b65eecea2b823c06b8e760ffdb081f925b936d6f7943dd6bb1428ea243b423b4
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_ask_block_refs_insert after insert on public.ask_block_refs
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_ask_block_refs();
create trigger issue_backlink_mark_ask_block_refs_update after update on public.ask_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_ask_block_refs();
create trigger issue_backlink_mark_ask_block_refs_delete after delete on public.ask_block_refs
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_ask_block_refs();
create trigger issue_backlink_mark_ask_block_refs_truncate before truncate on public.ask_block_refs
  for each statement execute function public.issue_backlink_mark_truncate();
