-- replaces: 20261226000014_issue_backlink_mark_graph_tuples_triggers.up.sql sha256:ffc377ffb928fee029bc550885c529f1872e67c75953c6483c764d25be303245
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_graph_tuples_insert after insert on public.graph_tuples
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_graph_tuples();
create trigger issue_backlink_mark_graph_tuples_update after update on public.graph_tuples
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_graph_tuples();
create trigger issue_backlink_mark_graph_tuples_delete after delete on public.graph_tuples
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_graph_tuples();
create trigger issue_backlink_mark_graph_tuples_truncate before truncate on public.graph_tuples
  for each statement execute function public.issue_backlink_mark_truncate();
