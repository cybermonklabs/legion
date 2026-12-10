-- Observations from verified CI runs are append-only, independently of a
-- Verification document or a YAML spec check. Headers and all their target
-- rows commit atomically. Duplicate identical deliveries may append another
-- report; the writer refuses contradictory immutable invocation identities.
--
-- These are new empty tables; no existing application row is read or rewritten.
-- The indexes are built before any report can be written. No existing request
-- waits for an index build or data rewrite. Roll back the image alone, leaving
-- all tables and rows intact; the previous image neither reads nor writes them.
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
create index ci_target_reports_attempt on ci_target_reports
    (repository,commit_sha,job,unit,bazel_configuration,run_attempt,check_run_id);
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
create index ci_selection_reports_head on ci_selection_reports(repository,commit_sha);
create table ci_selection_rows (
    report_id uuid not null references ci_selection_reports(id),
    target text not null,
    selected boolean not null,
    tags jsonb not null,
    primary key(report_id,target)
);
create index ci_selection_rows_target on ci_selection_rows(target,report_id);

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
