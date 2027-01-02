-- Keep the occurrence key out of the issue event. A legacy retry must not select that event.
set local lock_timeout = '500ms';

create table public.issue_role_failure_occurrences (
    event_id bigint primary key references public.events(id) on delete cascade,
    issue_key text not null,
    occurrence_id uuid not null
);
create index issue_role_failure_occurrences_by_issue_and_occurrence
    on public.issue_role_failure_occurrences (issue_key, occurrence_id);

alter table only public.issue_role_failure_occurrences enable row level security;
create policy dispatch_row_security on public.issue_role_failure_occurrences to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.issue_role_failure_occurrences using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.issue_role_failure_occurrences from public, dispatch_app, dispatch_open, dispatch_reader;
