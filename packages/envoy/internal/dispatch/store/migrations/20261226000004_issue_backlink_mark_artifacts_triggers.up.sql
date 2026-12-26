-- replaces: 20261226000004_issue_backlink_mark_artifacts_triggers.up.sql sha256:cccf19430a4db2e1fd894fd48f936c44f11fec1408b29e841d64a8f4fc026856
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_artifacts_insert after insert on public.artifacts
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_artifacts();
create trigger issue_backlink_mark_artifacts_update after update on public.artifacts
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_artifacts();
create trigger issue_backlink_mark_artifacts_delete after delete on public.artifacts
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_artifacts();
create trigger issue_backlink_mark_artifacts_truncate before truncate on public.artifacts
  for each statement execute function public.issue_backlink_mark_truncate();
