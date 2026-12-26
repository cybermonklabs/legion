-- replaces: 20261226000005_issue_backlink_mark_document_blocks_triggers.up.sql sha256:251e623b923a09f908747589972f2818f9c06d911414a67476e4bd58dd80eed0
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_document_blocks_insert after insert on public.document_blocks
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_document_blocks();
create trigger issue_backlink_mark_document_blocks_update after update on public.document_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_document_blocks();
create trigger issue_backlink_mark_document_blocks_delete after delete on public.document_blocks
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_document_blocks();
create trigger issue_backlink_mark_document_blocks_truncate before truncate on public.document_blocks
  for each statement execute function public.issue_backlink_mark_truncate();
