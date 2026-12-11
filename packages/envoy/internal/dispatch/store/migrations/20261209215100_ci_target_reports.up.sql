-- Observations from verified CI runs are append-only, independently of a
-- Verification document or a YAML spec check. Headers and all their target
-- rows commit atomically. Duplicate identical deliveries may append another
-- report; the writer refuses contradictory immutable invocation identities.
--
-- Every repository column holds the name GitHub gave the verified run, never
-- renamed, since a run under a former name is a run of another repository.
-- The writers hold two stored bounds under an advisory lock of that name, in
-- lower case, and the commit: at most 64 target rows for one (repository,
-- commit, target) and at most 128 selection reports for one (repository,
-- commit), each counted by that exact name without case
-- (citarget.MaxTargetRows and citarget.MaxSelectionReports). A batch past
-- either bound is refused whole, and the same transaction commits a permanent
-- overflow mark: one for each target the refused target batch carried, or one
-- for the commit of a refused selection report. A selection report's check
-- run, which orders selection reports at one head, is header->>'check_run_id'.
--
-- These are new empty report and overflow-mark tables, with their indexes and
-- append-only triggers; no existing application row is read, rewritten, refused
-- or removed, and no retention deletion is installed.
-- The indexes are built before any report can be written. No existing request
-- waits for an index build or data rewrite. Roll back the image alone, leaving
-- all five tables and their rows, overflow marks included, intact; the previous
-- image neither reads nor writes them.
create table ci_target_reports (
    id uuid primary key default gen_random_uuid(),
    project_key text not null,
    repository text not null,
    commit_sha text not null,
    job text not null,
    unit text not null,
    bazel_configuration text not null,
    run_id bigint not null,
    run_attempt bigint not null,
    check_run_id bigint not null,
    invocation text not null,
    header jsonb not null,
    recorded_at timestamptz not null default now()
);
create index ci_target_reports_head on ci_target_reports(commit_sha);
create index ci_target_reports_invocation on ci_target_reports
    (repository,run_id,run_attempt,check_run_id,unit,bazel_configuration,invocation);
create table ci_target_rows (
    report_id uuid not null references ci_target_reports(id),
    target text not null,
    records jsonb not null,
    summaries jsonb not null,
    primary key(report_id,target)
);
create index ci_target_rows_target on ci_target_rows(target,report_id);

create table ci_selection_reports (
    id uuid primary key default gen_random_uuid(),
    project_key text not null,
    repository text not null,
    commit_sha text not null,
    base_sha text not null,
    bazel_configuration text not null,
    header jsonb not null,
    recorded_at timestamptz not null default now()
);
create index ci_selection_reports_head on ci_selection_reports(commit_sha,bazel_configuration);
create table ci_selection_rows (
    report_id uuid not null references ci_selection_reports(id),
    target text not null,
    selected boolean not null,
    tags jsonb not null,
    primary key(report_id,target)
);
create index ci_selection_rows_target on ci_selection_rows(target,report_id);

-- A mark is written once (on conflict do nothing) and never removed. A target
-- mark names its target; a selection mark names the commit alone (target '').
create table ci_report_overflow (
    kind text not null check (kind in ('target','selection')),
    repository text not null,
    commit_sha text not null,
    target text not null,
    recorded_at timestamptz not null default now(),
    primary key(commit_sha,kind,target,repository),
    check ((kind = 'selection') = (target = ''))
);

create function ci_report_is_immutable() returns trigger language plpgsql as $$
begin
    raise exception 'CI target and selection reports are immutable: append a new report';
end
$$;
create trigger ci_target_reports_immutable before update or delete on ci_target_reports
    for each row execute function ci_report_is_immutable();
create trigger ci_target_rows_immutable before update or delete on ci_target_rows
    for each row execute function ci_report_is_immutable();
create trigger ci_selection_reports_immutable before update or delete on ci_selection_reports
    for each row execute function ci_report_is_immutable();
create trigger ci_selection_rows_immutable before update or delete on ci_selection_rows
    for each row execute function ci_report_is_immutable();
create trigger ci_report_overflow_immutable before update or delete on ci_report_overflow
    for each row execute function ci_report_is_immutable();
