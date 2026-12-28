-- These trigger functions run as the tables' owner, because a caller that may write a row need not be able to write the
-- rows that follow from it.
alter function public.merge_window_event_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_design_gate_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_workflow_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_group_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.pull_request_moves_owe() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.ci_check_map_heads_owe() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.merge_window_event_rows(), public.merge_window_design_gate_rows(),
    public.merge_window_workflow_rows(), public.merge_window_group_rows(), public.pull_request_moves_owe(),
    public.ci_check_map_heads_owe() from public;
