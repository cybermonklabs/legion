-- 20261227170753_task_run_starts_fill.up.sql
--
-- The one record of the background fill of artifact_version_forms.task_run_starts
-- (store.TaskRunStartsFiller, the boot repair fill-task-run-starts).
--
-- task_run_starts_fill_unreadable holds each version whose text the fill could not reconstruct or
-- whose tasks it could not parse, with the class of the error (the SQLSTATE of a read, the class
-- of a parse error, or `unclassified`), so that the fill does not count it as owed. The version
-- after it continues from its stored value, or starts its runs
-- again where it has none.
--
-- The migration creates one table of its own and reads, locks and alters no existing table; no
-- foreign key reaches artifact_versions, since one would take SHARE ROW EXCLUSIVE on it. A build
-- before this one neither reads nor writes the table.
--
-- dispatch_reader gets select on every column of the table by name, since none holds a
-- credential; the grant is skipped where the role does not stand, as it stands only where
-- 20261224052013 ran.
create table task_run_starts_fill_unreadable (
    version_id uuid primary key,
    artifact_id uuid not null,
    -- Version numbers already use integer in artifact_versions.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    error text not null,
    recorded_at timestamptz not null default now()
);

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (version_id, artifact_id, number, error, recorded_at)
    on public.task_run_starts_fill_unreadable to dispatch_reader;
end
$$;
