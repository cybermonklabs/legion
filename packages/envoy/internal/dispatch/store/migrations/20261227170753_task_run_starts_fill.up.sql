-- 20261227170753_task_run_starts_fill.up.sql
--
-- The one record of the background fill of artifact_version_forms.task_run_starts
-- (store.TaskRunStartsFiller, the boot repair fill-task-run-starts), which replaces the release
-- pass task-run-starts-fill so that neither `envoy-dispatch migrate` nor readiness waits for it.
-- The fill keeps no position: the stored values are its position. Each pass selects the versions
-- that still owe a value (store.TaskRunStartsOwed), and each committed batch writes its values and
-- its records together, so a process killed in the middle of a batch loses that batch alone.
--
-- task_run_starts_fill_unreadable holds each version whose text the fill could not reconstruct or
-- whose tasks it could not parse, with the class of the error, so that the fill does not count it
-- as owed, reads it once and logs it once, and the version after it starts its runs again.
--
-- The migration creates one table of its own and reads, locks and alters no existing table; no
-- foreign key reaches artifact_versions, since one would take SHARE ROW EXCLUSIVE on it. A build
-- before this one neither reads nor writes the table.
create table task_run_starts_fill_unreadable (
    version_id uuid primary key,
    artifact_id uuid not null,
    -- Version numbers already use integer in artifact_versions.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    error text not null,
    recorded_at timestamptz not null default now()
);
