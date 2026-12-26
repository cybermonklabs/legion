-- replaces: 20261226000013_issue_backlink_mark_refs_triggers.up.sql sha256:22beec52663dc3ef3791d33e1efc8de7df41586ba5d1e1a2741b562b0a113ed8
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_refs_insert after insert on public.refs
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_refs();
create trigger issue_backlink_mark_refs_update after update on public.refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_refs();
create trigger issue_backlink_mark_refs_delete after delete on public.refs
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_refs();
create trigger issue_backlink_mark_refs_truncate before truncate on public.refs
  for each statement execute function public.issue_backlink_mark_truncate();
