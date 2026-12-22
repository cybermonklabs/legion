-- These tables are new and empty when indexed. Rolling back the binary leaves the evidence intact.
create table test_reports (
    id bigint generated always as identity primary key,
    project text not null,
    repository text not null,
    repository_id bigint not null,
    repository_owner_id bigint not null check (repository_owner_id > 0),
    commit_sha text not null,
    run_id bigint not null,
    run_attempt integer not null,
    run_kind text not null check (run_kind in ('pull_request', 'group', 'main')),
    dispatch_mode text check (dispatch_mode in ('full', 'labels')),
    branch text not null default '',
    payload_sha256 text not null,
    receipt jsonb not null default '{}'::jsonb,
    received_at timestamptz not null default now()
);

create unique index test_reports_payload on test_reports
    (project, lower(repository), repository_id, repository_owner_id, run_id, run_attempt, payload_sha256);
create index test_reports_commit on test_reports (lower(repository), commit_sha);

create table test_report_bindings (
    report_id bigint not null references test_reports(id),
    issue_key text not null,
    block_id text not null,
    revision integer not null,
    test_id text not null,
    outcome text not null check (outcome in ('pass', 'fail', 'not_run')),
    branch text not null default '',
    primary key (report_id, issue_key, block_id, test_id, revision, branch)
);

create index test_report_bindings_check on test_report_bindings (issue_key, block_id);

create function test_report_is_immutable() returns trigger language plpgsql as $$
begin
    raise exception 'CI test reports and bindings are immutable: append a new report';
end
$$;

create trigger test_reports_immutable before update or delete on test_reports
    for each row execute function test_report_is_immutable();
create trigger test_report_bindings_immutable before update or delete on test_report_bindings
    for each row execute function test_report_is_immutable();

-- Keep confirmed names across project changes, and record when an automatic read disagrees.
create table project_default_repo_ids (
    project text not null,
    repo text not null check (repo = lower(repo)),
    repo_id bigint check (repo_id > 0),
    owner_id bigint check (owner_id > 0),
    refusal text check (refusal <> ''),
    primary key (project, repo),
    check ((repo_id is not null and owner_id is not null and refusal is null)
        or (repo_id is null and owner_id is null and refusal is not null))
);

-- A numeric identity change can affect the same checks without changing projects.default_repo.
create function check_states_owe_project(p_project text) returns void language plpgsql as $$
begin
  perform check_states_owe(held.issue_key)
  from (
    select h.issue_key from pull_request_heads h join issues i on i.key = h.issue_key
    where i.project_key = p_project and h.state = 'open'
    union
    select l.issue_key from issue_external_links l join issues i on i.key = l.issue_key
    where i.project_key = p_project
      and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$'
  ) held;
end $$;

create or replace function check_states_owe_project() returns trigger language plpgsql as $$
begin
  perform check_states_owe_project(new.key);
  return null;
end $$;

-- The same public test_not_run state covers both waiting for a report and a terminal report.
alter table check_states add column awaiting_test_report boolean not null default false;
