-- 20261224125609_artifact_version_task_starts.up.sql — the run starts of each document version's
-- plan tasks, kept once a read of task identities computes them (docs.AddVersionTaskIdentities).
--
-- A plan task's identity is its block's address and the first version of its uninterrupted run up
-- to the version read. Before this table, each read found that first version by parsing every
-- earlier version, newest first, until no task's run went on, and kept nothing: a plan whose task
-- stood since its first version parsed all of its versions on each read (INFRA-9925: 287 parses
-- and 19.6 s at version 288 of BET-2724's plan). A row here holds, for one version, each plan
-- task's id and the first version of its run up to that version. A version's starts follow from
-- the starts of the version numbered one below it and from its own text alone, so a read parses
-- only the versions above the newest one whose row is stored, and stores their rows: each version
-- is parsed for task identities at most once.
--
-- A version's text never changes once it is written (a later write that turns it into a delta of
-- the version after it keeps its text), and neither does the text of any version below it, so a
-- row never goes stale. It is keyed by artifact_versions.id with no foreign key, as
-- artifact_version_forms is (20261222010748): a foreign key takes SHARE ROW EXCLUSIVE on
-- artifact_versions. The statement that deletes a document's versions deletes these rows with them
-- (versions.DeleteVersionsOf).
--
-- The release before this one never names this table. Rolled back past this release, it leaves the
-- rows as they stand, and its deletes of a document's versions leave theirs behind; a version id is
-- never given again, so nothing reads such a row.
--
-- The statement creates an empty table and takes no lock on any existing relation.
create table artifact_version_task_starts (
  version_id uuid primary key,  -- artifact_versions.id of the version row; no foreign key
  starts jsonb not null          -- each plan task's id and the first version of its run, {"<id>": <version>}; {} where the version holds none
);
