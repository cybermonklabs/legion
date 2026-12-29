-- Keep each resumed older launch separate from the immutable first workflow import.
create table workflow_task_import_continuations (
    issue_key text not null references workflow_task_imports(issue_key) on delete cascade,
    run_id uuid not null,
    contents jsonb not null,
    primary key (issue_key, run_id)
);
