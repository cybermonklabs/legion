-- Decision-pass proofs name repository-wide inputs and are read only through the server's projection.
set local lock_timeout = '500ms';
lock table public.merge_window_decision_passes, public.merge_window_pass_decisions in access exclusive mode nowait;

revoke all on public.merge_window_decision_passes from public, dispatch_app, dispatch_row_limited;
revoke all on public.merge_window_pass_decisions from public, dispatch_app, dispatch_row_limited;
revoke all on sequence public.merge_window_decision_passes_pass_id_seq from public, dispatch_app, dispatch_row_limited;

alter table public.merge_window_decision_passes enable row level security;
create policy dispatch_row_security on public.merge_window_decision_passes to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_window_decision_passes using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));

alter table public.merge_window_pass_decisions enable row level security;
create policy dispatch_row_security on public.merge_window_pass_decisions to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_window_pass_decisions using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
