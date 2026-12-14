-- Durable proofs of one closing generation. This adds a new table only; older
-- builds neither read nor write it. Class P uses the project's existing rule.
-- No existing row is rewritten; the new table's census is zero.
create table project_closing_confirmations (
    project_key text not null references projects(key) on delete cascade,
    stopper text not null check (stopper in ('broker','daemon','session-watch','store-fence')),
    closing_since timestamptz not null,
    confirmed_at timestamptz not null default statement_timestamp(),
    confirmed_by text not null,
    primary key (project_key, stopper)
);
alter table project_closing_confirmations enable row level security;
create policy viewer on project_closing_confirmations for all to public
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
        grant select, insert, update, delete on public.project_closing_confirmations to dispatch_app;
    end if;
end
$$;
