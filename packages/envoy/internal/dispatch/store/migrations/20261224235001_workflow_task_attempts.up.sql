-- replaces: 20261224235001_workflow_task_attempts.up.sql sha256:fe9f52650a0d5b124e1632a8096097493bc535a2215de85846317ac89d0ed083
-- Keep task custody, immutable attempt inputs and release proofs under the workflow's issue lock.
create table workflow_task_slots (
    issue_key text not null references issues(key) on delete cascade,
    task_key text not null,
    task_id text not null,
    attempt uuid,
    readiness_revision bigint not null default 1,
    release_id uuid,
    closed_at timestamptz,
    cancelled boolean not null default false,
    archive jsonb,
    primary key (issue_key, task_key)
);

create table workflow_task_attempts (
    issue_key text not null,
    id uuid not null default gen_random_uuid(),
    task_key text not null,
    task_id text not null,
    team_run uuid not null,
    team_project text not null,
    plan_id text not null,
    plan_version bigint not null,
    task jsonb not null,
    previous_attempt uuid,
    started_at timestamptz not null default clock_timestamp(),
    fix_check text,
    failure_round uuid,
    primary key (issue_key, id),
    foreign key (issue_key, task_key) references workflow_task_slots(issue_key, task_key) on delete cascade
);
create index workflow_task_attempts_task on workflow_task_attempts (issue_key, task_key, started_at desc, id desc);

create table workflow_task_attempt_inputs (
    issue_key text not null,
    attempt uuid not null,
    input_attempt uuid not null,
    attests boolean not null,
    primary key (issue_key, attempt, input_attempt),
    foreign key (issue_key, attempt) references workflow_task_attempts(issue_key, id) on delete cascade,
    foreign key (issue_key, input_attempt) references workflow_task_attempts(issue_key, id) on delete cascade
);
create index workflow_task_attempt_inputs_source on workflow_task_attempt_inputs (issue_key, input_attempt);

create table workflow_task_take_requests (
    issue_key text not null,
    request_id uuid not null,
    task_key text not null,
    team_run uuid not null,
    team_project text not null,
    readiness_revision bigint not null,
    attempt uuid not null,
    primary key (issue_key, request_id),
    foreign key (issue_key, attempt) references workflow_task_attempts(issue_key, id) on delete cascade
);

create table workflow_task_failure_rounds (
    issue_key text not null references issues(key) on delete cascade,
    id uuid not null default gen_random_uuid(),
    inputs uuid[] not null,
    members uuid[] not null,
    failed uuid[] not null,
    reports uuid[] not null,
    released uuid[] not null default '{}',
    finished_at timestamptz,
    merged_into uuid,
    primary key (issue_key, id)
);

create table workflow_task_ci_failures (
    issue_key text not null,
    source uuid not null,
    fix uuid not null,
    round uuid not null,
    repo text not null,
    head text not null,
    check_id text not null,
    serial bigint not null,
    primary key (issue_key, source, repo, head, check_id),
    foreign key (issue_key, source) references workflow_task_attempts(issue_key, id) on delete cascade,
    foreign key (issue_key, fix) references workflow_task_attempts(issue_key, id) on delete cascade,
    foreign key (issue_key, round) references workflow_task_failure_rounds(issue_key, id) on delete cascade
);

create table workflow_task_defects (
    issue_key text not null,
    attempt uuid not null,
    receipt uuid not null references workflow_run_reports(id) on delete cascade,
    primary key (issue_key, attempt, receipt),
    foreign key (issue_key, attempt) references workflow_task_attempts(issue_key, id) on delete cascade
);

alter table workflow_run_launches
    add column placement jsonb,
    add column agent_key text not null default '',
    -- A task launch is written before its worker's session is known, and the session is filled in
    -- when it arrives (workflowstore.ConfirmTaskLaunch), so session can be empty; agent_key names
    -- the launch until then.
    -- squawk-ignore ban-drop-constraint
    drop constraint workflow_run_launches_session_check;

alter table workflow_run_reports
    add column historical_body text,
    add column check_serial bigint,
    add column task_decision text,
    -- The same statement puts the check back with 'historical' added, so no row escapes it.
    -- squawk-ignore ban-drop-constraint
    drop constraint workflow_run_reports_state_check,
    add constraint workflow_run_reports_state_check
        check (state in ('accepted', 'returned', 'applied', 'historical')) not valid;

-- Historical receipts must neither block a later launch nor occupy its active result.
-- Retiring the old uniqueness rule and putting the current and the historical one in force stay
-- in the transaction that widens the state check, so no writer meets the state between them.
-- CONCURRENTLY is refused there, and a marked non-transactional migration carries one concurrent
-- statement alone (README.md, "An index on a large table can be built concurrently"). The alter
-- table above already holds workflow_run_reports ACCESS EXCLUSIVE to the commit, so these three
-- exclude no access it does not; what they add is how long the lock is held, the scans of the two
-- builds.
-- squawk-ignore require-concurrent-index-deletion
drop index workflow_run_reports_standing;
-- squawk-ignore require-concurrent-index-creation
create unique index workflow_run_reports_standing on workflow_run_reports (issue_key, run_id) where state in ('accepted', 'applied');
-- squawk-ignore require-concurrent-index-creation
create unique index workflow_run_reports_historical on workflow_run_reports (issue_key, run_id, launch) where state = 'historical';
