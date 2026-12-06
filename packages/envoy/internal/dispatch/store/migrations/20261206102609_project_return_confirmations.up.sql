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
grant select, insert, update, delete on project_return_confirmations to dispatch_app;
