set local lock_timeout = '3s';

create table legion_state_read_requests (
    project text primary key references projects(key) on delete cascade,
    request_id uuid not null,
    lease text not null,
    generation bigint not null,
    grant_by timestamptz not null,
    epoch bigint,
    upload_by timestamptz,
    uploading boolean not null default false,
    snapshot bytea check (octet_length(snapshot) <= 67108864)
);
grant select, insert, update, delete on legion_state_read_requests to dispatch_app;
grant select (project, request_id, lease, generation, grant_by, epoch, upload_by, uploading)
    on legion_state_read_requests to dispatch_reader;

alter table only "public"."legion_state_read_requests" enable row level security;
create policy dispatch_row_security on "public"."legion_state_read_requests" to dispatch_app
    using ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)))
        or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[]))
        or ("project" is null and ((select public.dispatch_viewer_open())))))
    with check ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)))
        or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[]))
        or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_state_read_requests" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."legion_state_read_requests" to dispatch_open using (true) with check (true);
