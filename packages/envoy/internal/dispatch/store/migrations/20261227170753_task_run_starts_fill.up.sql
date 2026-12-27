-- 20261227170753_task_run_starts_fill.up.sql
--
-- The stored state of the background fill of artifact_version_forms.task_run_starts
-- (store.FillTaskRunStartsBatches, the boot repair fill-task-run-starts), which replaces the
-- release pass task-run-starts-fill so that neither `envoy-dispatch migrate` nor readiness waits
-- for it. Each committed batch of the fill writes its values and its position together, so a
-- process killed in the middle of a batch loses that batch alone and the next pass goes on from
-- the position, reading no document version before it.
--
-- task_run_starts_fill is one row. plans_artifact_id and plans_number are the last version the
-- search for plan documents has read, null before its first page, and plans_done says it has read
-- the last one. artifact_id and number are the last version the fill's walk over every version
-- has covered, null before its first batch, and recalculated_starts the run starts it carries past
-- an unreadable version of that document (versions.TaskRunStartsCursor). swept says the walk has
-- passed the last version. None of them says the fill has ended: store.TaskRunStartsOwed does,
-- reading whether any version is owed.
--
-- task_run_starts_fill_plans holds each document the search found to hold a plan task.
-- task_run_starts_fill_unreadable holds each version whose text or tasks the fill could not read,
-- with the error, so that the fill reports it once, never reads it again, and does not count it as
-- owed.
--
-- The migration creates three tables of its own and reads, locks and alters no existing table; no
-- foreign key reaches artifact_versions, since one would take SHARE ROW EXCLUSIVE on it. A build
-- before this one neither reads nor writes these tables.
create table task_run_starts_fill (
    singleton boolean primary key default true check (singleton),
    plans_artifact_id uuid,
    -- Version numbers already use integer in artifact_versions.number.
    -- squawk-ignore prefer-bigint-over-int
    plans_number integer,
    plans_done boolean not null default false,
    artifact_id uuid,
    -- squawk-ignore prefer-bigint-over-int
    number integer,
    recalculated_starts jsonb,
    swept boolean not null default false
);
insert into task_run_starts_fill default values;

create table task_run_starts_fill_plans (
    artifact_id uuid primary key
);

create table task_run_starts_fill_unreadable (
    version_id uuid primary key,
    artifact_id uuid not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    error text not null,
    recorded_at timestamptz not null default now()
);
