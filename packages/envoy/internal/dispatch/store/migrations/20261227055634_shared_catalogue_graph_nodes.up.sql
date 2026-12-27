-- Limited members reach the shared catalogue through graph_nodes; this locks no other existing table.
set local lock_timeout = '500ms';
lock table only "public"."graph_nodes" in access exclusive mode nowait;
create policy dispatch_shared_catalogue on "public"."graph_nodes" for SELECT to dispatch_app using (not (select public.dispatch_viewer_open()) and (select public.dispatch_viewer_person()) is not null and "kind" in ('lens_kind', 'constraint') and ("kind" || '/' || "id") = any((select public.dispatch_shared_catalogue())::text[]));
