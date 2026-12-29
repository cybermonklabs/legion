-- The issue's import identity and input recover the original answer after a lost reply.
create table workflow_task_imports (
    issue_key text primary key references issues(key) on delete cascade,
    import_id uuid not null unique,
    plan_id uuid,
    contents jsonb not null,
    imported_at timestamptz not null default clock_timestamp()
);
