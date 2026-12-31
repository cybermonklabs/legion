-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:cf455945ff8ff97f0ed93230ebbd5a13be5055f4690eeae9ce2db0cf621a0789
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:6a688229a2443f8832565a5e8cb9e929c498f1ac26983d7d37bc9a163c348de6
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`), and
-- rolling back past it is an image rollback alone; by hand,
-- 20261201131239_spec_check_run_reads.down.sql drops an empty table and refuses one that holds a
-- read, whose results stay.
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:1f4233749bef7e5315c12cf5758b37468c50032318fbb8d53a4fe7cdb63d01d1
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:5ac17bc73364f3e04f0adde8469f3d4328d152f352575a9fb961713cb942de27
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:c9dfddfbc11f215e6c91de9f1d0d28a332fb33fc752630fcef9bc5eb68938457
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:f84abad788eee3fb06f2b9cb45c7f09791ae0158996aa4df116a5c2504f737ee
-- On a nonempty table the down migration states why it refuses and changes nothing. The results
-- stay in `spec_check_results`; without the receipts, a release carrying this migration could read
-- each run again while GitHub still holds its report and write its results a second time. If the
-- table is empty, the down migration drops it and deletes the version row in the same transaction,
-- so the next boot of a release carrying this migration applies it again.
create table spec_check_run_reads (
    repository text not null check (repository = lower(repository)),
    run_id bigint not null check (run_id > 0),
    attempt integer not null check (attempt > 0),
    project_key text not null,
    workflow_path text not null,
    event text not null,
    head_sha text not null check (head_sha ~ '^[0-9a-f]{40}$'),
    outcome text not null check (outcome in ('recorded', 'refused')),
    reason_code text,
    reason text,
    results integer not null check (results >= 0),
    read_at timestamptz not null default now(),
    primary key (repository, run_id, attempt),
    -- Each null test is spelled out: a check whose expression is null passes.
    constraint spec_check_run_reads_reason check (
        (outcome = 'recorded' and reason_code is null and reason is null)
        or (outcome = 'refused' and reason_code is not null and reason_code ~ '^[A-Z][A-Z0-9_]*$'
            and reason is not null and reason <> '' and results = 0)
    )
);
