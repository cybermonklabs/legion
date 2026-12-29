-- Run only after private-project serving has stopped; restoring raw access exposes complete decision-pass proofs.
set local lock_timeout = '500ms';
lock table public.merge_window_decision_passes, public.merge_window_pass_decisions in access exclusive mode nowait;

drop policy dispatch_row_security on public.merge_window_decision_passes;
drop policy dispatch_other_roles on public.merge_window_decision_passes;
alter table public.merge_window_decision_passes disable row level security;

drop policy dispatch_row_security on public.merge_window_pass_decisions;
drop policy dispatch_other_roles on public.merge_window_pass_decisions;
alter table public.merge_window_pass_decisions disable row level security;

grant select, insert, update, delete on public.merge_window_decision_passes to dispatch_app, dispatch_open;
grant select, insert, update, delete on public.merge_window_pass_decisions to dispatch_app, dispatch_open;
grant usage, select, update on sequence public.merge_window_decision_passes_pass_id_seq to dispatch_app, dispatch_open;
