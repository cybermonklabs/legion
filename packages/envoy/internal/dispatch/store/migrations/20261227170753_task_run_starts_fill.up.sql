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
-- search for plan documents before the walk has read, null before its first page, and plans_done
-- says it has read the last one. artifact_id and number are the last version the fill's walk over
-- every version has covered, null before its first batch, and recalculated_starts the run starts
-- it carries past an unreadable version of that document (versions.TaskRunStartsCursor). swept
-- says the walk has passed the last version; from then on the same three columns hold the position
-- of the refill of the one document in progress, or null. read_size is how many versions one read
-- takes, halved when a read cannot finish within a pass and doubled, up to 16, after a batch whose
-- reads were quick. None of them says the fill has ended: store.TaskRunStartsOwed does, reading
-- whether any version is owed.
--
-- task_run_starts_fill_documents holds each document a search for plan documents has read,
-- whether it holds a plan task, and in searched the number of the last version a search of it
-- read. The walk leaves a document missing from it to the refill, which searches that one document
-- first; the refill searches again the versions after searched of a document recorded with no
-- plan task. The refill's search of one document records it after every batch, with no plan task
-- until it finds one, so that a later pass goes on from searched.
-- task_run_starts_fill_unreadable holds each version whose text or tasks the fill could not read,
-- with the class of the error, so that the fill does not count it as owed and logs it once.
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
    swept boolean not null default false,
    -- squawk-ignore prefer-bigint-over-int
    read_size integer not null default 16 check (read_size between 1 and 128)
);
insert into task_run_starts_fill default values;

create table task_run_starts_fill_documents (
    artifact_id uuid primary key,
    plan boolean not null,
    -- squawk-ignore prefer-bigint-over-int
    searched integer not null default 0
);

create table task_run_starts_fill_unreadable (
    version_id uuid primary key,
    artifact_id uuid not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    error text not null,
    recorded_at timestamptz not null default now()
);
