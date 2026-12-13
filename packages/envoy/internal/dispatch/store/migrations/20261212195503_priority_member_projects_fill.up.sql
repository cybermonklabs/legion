-- A separate transaction stamps a horizon after every source and member trigger is installed.
create table public.priority_member_projects_fill (
    singleton boolean primary key default true check (singleton),
    migration_xid xid8 not null,
    done boolean not null default false,
    completed_at timestamptz
);
alter table public.priority_member_projects_fill enable row level security;
create policy viewer on public.priority_member_projects_fill for all to public
    using ((select not dispatch_request_role()))
    with check ((select not dispatch_request_role()));
insert into public.priority_member_projects_fill (migration_xid) values (pg_current_xact_id());
