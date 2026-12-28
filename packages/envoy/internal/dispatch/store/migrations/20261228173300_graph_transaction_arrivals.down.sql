-- An image rollback leaves this additive schema in place. Run this destructive script only
-- after rolling every running build back to one that predates the graph protocol columns.
drop trigger server_processes_z_graph_legacy_arrival on public.server_processes;
drop trigger dashboard_builds_z_graph_legacy_arrival on public.dashboard_builds;
drop function public.graph_legacy_process_arrival();
drop function public.graph_legacy_build_arrival();
alter table public.server_processes drop column graph_transaction_protocol;
alter table public.dashboard_builds drop column graph_transaction_protocol;
