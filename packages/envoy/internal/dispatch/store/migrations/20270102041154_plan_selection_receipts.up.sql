-- The HTTP log can show selection evidence without adding it to an event that older readers copy.
-- The foreign key does not scan events. Bound the wait for writers that hold the table.
set local lock_timeout = '500ms';

create table public.plan_selection_receipts (
  event_id bigint primary key references public.events (id) on delete cascade,
  selector_session text not null
);

revoke all on public.plan_selection_receipts from public, dispatch_app;
alter table public.plan_selection_receipts enable row level security;
create policy dispatch_row_security on public.plan_selection_receipts to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.plan_selection_receipts using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
