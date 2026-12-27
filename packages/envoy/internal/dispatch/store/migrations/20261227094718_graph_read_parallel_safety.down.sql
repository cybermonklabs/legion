alter function public.dispatch_graph_node_recorded(text, text) parallel unsafe;
alter function public.dispatch_issue_priorities_at(text[], timestamptz) parallel unsafe;
alter function public.dispatch_priority_members_for_viewer(text[]) parallel unsafe;
alter function public.dispatch_viewer_sees_every_project() parallel unsafe;
alter function public.dispatch_viewer_graph_node_recorded(text, text) parallel unsafe;

insert into public.backlink_pending (kind, key) values ('everything', '');

