-- The text of a task for one launch, as the executing daemon wrote it, with the plan that it was
-- written from and the time of the worker's first read. It is saved in the transaction that
-- confirms the launch, and a saved text never changes.
-- dispatch_reader does not read the text: it holds the launch's binding_id.
create table workflow_launch_task_texts (
    issue_key text not null,
    run_id uuid not null,
    launch bigint not null,
    text text not null,
    plan_id text not null,
    plan_version bigint not null,
    bound_at timestamptz not null default now(),
    read_at timestamptz,
    primary key (issue_key, run_id, launch),
    foreign key (issue_key, run_id, launch) references workflow_run_launches (issue_key, run_id, launch) on delete cascade
);

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (issue_key, run_id, launch, plan_id, plan_version, bound_at, read_at)
            on public.workflow_launch_task_texts to dispatch_reader;
    end if;
end
$$;
