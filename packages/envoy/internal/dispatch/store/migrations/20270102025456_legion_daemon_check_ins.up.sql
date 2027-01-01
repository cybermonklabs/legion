-- Store each project's authenticated daemon metadata and lease.
set local lock_timeout = '3s';

create table legion_daemon_check_ins (
    project text primary key references projects(key) on delete cascade,
    last_check_in_at timestamptz not null,
    lease_until timestamptz not null,
    epoch bigint not null,
    build text not null,
    pod_uid text not null,
    state_contract bigint not null,
    state_id text not null,
    state_run text not null,
    state_seq bigint not null
);
grant select, insert, update, delete on legion_daemon_check_ins to dispatch_app;
grant select on legion_daemon_check_ins to dispatch_reader;

alter table only "public"."legion_daemon_check_ins" enable row level security;
create policy dispatch_row_security on "public"."legion_daemon_check_ins" to dispatch_app
    using ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)))
        or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[]))
        or ("project" is null and ((select public.dispatch_viewer_open())))))
    with check ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)))
        or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[]))
        or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_daemon_check_ins" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."legion_daemon_check_ins" to dispatch_open using (true) with check (true);
