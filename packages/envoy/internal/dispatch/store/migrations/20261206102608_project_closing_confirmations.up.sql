-- Durable proofs of one closing generation. This adds a new table only; older
-- builds neither read nor write it. Class P uses the project's existing rule.
-- No existing row is rewritten; the new table's census is zero.
create table project_closing_confirmations (
    project_key text not null references projects(key) on delete cascade,
    stopper text not null check (stopper ~ '^[a-z0-9-]+$'),
    closing_since timestamptz not null,
    confirmed_at timestamptz not null default statement_timestamp(),
    confirmed_by text not null,
    repositories text[],
    resources integer check (resources >= 0),
    primary key (project_key, stopper),
    check ((stopper in ('daemon','broker','session-watch','store-fence','ci-exchange')) = (resources is null))
);
alter table project_closing_confirmations enable row level security;
create policy viewer on project_closing_confirmations for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_sees_project(project_key))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_sees_project(project_key));
grant select, insert, update, delete on project_closing_confirmations to dispatch_app;
