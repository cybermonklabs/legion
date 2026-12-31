-- Keep each CI test report and its bindings to checks. Both tables are new, empty and append-only;
-- the release before this one does not read them.
create table test_reports (
    id bigint generated always as identity primary key,
    project text not null,
    repository text not null,
    repository_id bigint not null check (repository_id > 0),
    repository_owner_id bigint not null check (repository_owner_id > 0),
    commit_sha text not null,
    tested_sha text not null,
    workflow text not null,
    publisher text not null,
    event text not null,
    ref text not null,
    check_run_id bigint not null check (check_run_id > 0),
    run_id bigint not null check (run_id > 0),
    run_attempt bigint not null check (run_attempt > 0),
    run_kind text not null check (run_kind in ('pull_request', 'group', 'main')),
    dispatch_mode text check (dispatch_mode in ('full', 'labels')),
    branch text not null,
    payload_sha256 text not null,
    payload jsonb not null,
    receipt jsonb not null,
    received_at timestamptz not null default now()
);

create unique index test_reports_payload on test_reports
    (project, lower(repository), repository_id, repository_owner_id, workflow, run_id, run_attempt, payload_sha256);
create index test_reports_commit on test_reports (lower(repository), commit_sha);

create table test_report_bindings (
    report_id bigint not null references test_reports(id),
    issue_key text not null,
    block_id text not null,
    revision bigint not null check (revision > 0),
    test_id text not null,
    outcome text not null check (outcome in ('pass', 'fail', 'not_run')),
    branch text not null,
    primary key (report_id, issue_key, block_id, test_id, revision, branch)
);

create index test_report_bindings_check on test_report_bindings (issue_key, block_id);

create function refuse_test_report_change() returns trigger language plpgsql as $$
begin
    raise exception 'CI test reports and bindings are immutable';
end
$$;

create trigger test_reports_immutable before update or delete on test_reports
    for each row execute function refuse_test_report_change();
create trigger test_report_bindings_immutable before update or delete on test_report_bindings
    for each row execute function refuse_test_report_change();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, project, repository, repository_id, repository_owner_id, commit_sha, tested_sha, workflow, publisher,
      event, ref, check_run_id, run_id, run_attempt, run_kind, dispatch_mode, branch, payload_sha256, payload, receipt, received_at)
      on test_reports to dispatch_reader;
    grant select (report_id, issue_key, block_id, revision, test_id, outcome, branch) on test_report_bindings to dispatch_reader;
  end if;
end
$$;
