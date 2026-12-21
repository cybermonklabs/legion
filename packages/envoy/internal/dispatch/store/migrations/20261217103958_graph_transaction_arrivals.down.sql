-- An image rollback leaves this additive schema in place. This destructive operator-only script
-- is for a database on which no process uses the graph transaction protocol.
drop trigger server_processes_z_graph_legacy_arrival on public.server_processes;
drop trigger dashboard_builds_z_graph_legacy_arrival on public.dashboard_builds;
drop function public.graph_legacy_process_arrival();
drop function public.graph_legacy_build_arrival();
alter table public.server_processes drop column graph_transaction_protocol;
alter table public.dashboard_builds drop column graph_transaction_protocol;
