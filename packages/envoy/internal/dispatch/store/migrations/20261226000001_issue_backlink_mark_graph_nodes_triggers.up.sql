-- replaces: 20261226000001_issue_backlink_mark_graph_nodes_triggers.up.sql sha256:eb5527856b255fa1febb41ab27be33f738ab75a007f5769cd06c0108769edd3f
-- Separate trigger migrations prevent opposite-order writers from forming a lock cycle.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_graph_nodes_insert after insert on public.graph_nodes
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_graph_nodes();
create trigger issue_backlink_mark_graph_nodes_update after update on public.graph_nodes
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_graph_nodes();
create trigger issue_backlink_mark_graph_nodes_delete after delete on public.graph_nodes
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_graph_nodes();
create trigger issue_backlink_mark_graph_nodes_truncate before truncate on public.graph_nodes
  for each statement execute function public.issue_backlink_mark_truncate();
