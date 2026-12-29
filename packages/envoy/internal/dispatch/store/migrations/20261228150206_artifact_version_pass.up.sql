-- 20261228150206_artifact_version_pass.up.sql — the state of the version pass (versions.Pass),
-- which turns each older document version into a delta and so repacks the stored versions, in
-- tables of its own.
--
-- artifact_version_pass_owed holds one row for each document the pass owes a look: the insert
-- trigger of a document version stamps it (20261228150207_artifact_version_pass_marks), and so
-- does the sweep. owed_at is the time of the last stamp, and claimed_until the end of the claim of
-- the process that works the document, null while no process claims it. The pass deletes a mark
-- only where owed_at is the stamp it claimed, so a version written while the pass works the
-- document keeps its mark.
--
-- artifact_version_pass_sweep holds one row, the sweep that marks each stored document owed once:
-- after_artifact is the last document marked, in id order, and marked the count of documents it
-- has marked; finished_at is set once no document is left after the cursor. left_rows and left_at
-- are the count of rows the pass still owes (versions.Left) and when one process last counted it.
--
-- Neither table has a foreign key: one takes SHARE ROW EXCLUSIVE on the table it references, and
-- artifacts and artifact_versions are read and written by the previous release while this
-- migration runs. The statement that deletes a document's versions deletes its mark
-- (versions.DeleteVersionsOf). The statements create two empty tables with their index, write
-- the sweep's row and grant the read role both tables, and none locks an existing table of
-- Dispatch.
--
-- The read role reads every column of both, where the cluster has the role: a database restored into
-- another cluster records 20261224052013 and lacks it.
create table artifact_version_pass_owed (
  artifact_id uuid primary key,
  owed_at timestamptz not null,
  claimed_until timestamptz
);

-- The pass claims the oldest stamps first, and the sweep marks every stored document once.
create index artifact_version_pass_owed_owed_at on artifact_version_pass_owed (owed_at);

create table artifact_version_pass_sweep (
  singleton boolean primary key default true check (singleton),
  after_artifact uuid,
  marked bigint not null default 0,
  finished_at timestamptz,
  left_rows bigint,
  left_at timestamptz
);

insert into artifact_version_pass_sweep (singleton) values (true);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, owed_at, claimed_until)
      on public.artifact_version_pass_owed to dispatch_reader;
    grant select (singleton, after_artifact, marked, finished_at, left_rows, left_at)
      on public.artifact_version_pass_sweep to dispatch_reader;
  end if;
end
$$;
