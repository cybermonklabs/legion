-- Graph presence and inherited-value reads must not disable parallel plans.
alter function public.dispatch_graph_node_recorded(text, text) parallel safe;
alter function public.dispatch_issue_priorities_at(text[], timestamptz) parallel safe;
alter function public.dispatch_priority_members_for_viewer(text[]) parallel safe;
alter function public.dispatch_viewer_sees_every_project() parallel safe;
alter function public.dispatch_viewer_graph_node_recorded(text, text) parallel safe;

insert into public.backlink_pending (kind, key) values ('everything', '');
