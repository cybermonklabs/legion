-- Durable handover proofs of one returned-public generation. Expand-only;
-- the preceding release does not use this table. Class P, no existing rows.
create table project_return_confirmations (
    project_key text not null references projects(key) on delete cascade,
    stopper text not null check (stopper in ('daemon','store-fence')),
    public_since timestamptz not null,
    confirmed_at timestamptz not null default statement_timestamp(),
    confirmed_by text not null,
    primary key (project_key, stopper)
);
alter table project_return_confirmations enable row level security;
create policy viewer on project_return_confirmations for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_sees_project(project_key))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_sees_project(project_key));
-- On a fresh database 20261211150005 creates dispatch_app and grants every public table;
-- on an upgraded database that already ran 20261211150005, grant the new table explicitly.
do $$
begin
    if exists (select 1 from pg_roles where rolname = 'dispatch_app') then
        grant select, insert, update, delete on public.project_return_confirmations to dispatch_app;
    end if;
end
$$;
