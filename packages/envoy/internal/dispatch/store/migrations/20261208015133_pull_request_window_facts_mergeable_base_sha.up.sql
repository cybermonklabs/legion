-- pgmigrate:census 20261208015133_pull_request_window_facts_mergeable_base_sha.census.sql
--
-- An affirmative mergeability answer belongs to a head and a base commit, not only a base
-- branch. WindowReconcile reads baseRefOid with headRefOid and mergeable in one GraphQL answer
-- and writes mergeable_base_sha with mergeable_head and mergeable_base_ref under the event fence.
-- UNKNOWN or an absent mergeable clears all three affirmative columns. The separate conflicting
-- pair retains the window's known conflict while GitHub computes its next answer.
-- ReadWindow accepts MERGEABLE only while this commit is the repository's recorded default
-- branch head, or the selected lower layer's head for a stacked pull request. A base move makes
-- an earlier answer UNKNOWN until GitHub answers against that base.
--
-- Nullable, with no default or check: this ALTER changes the catalog and rewrites no rows.
-- Existing answers have no recorded base commit, so none proves affirmative mergeability until
-- a reconcile of this build reads it. There is no backfill: the branch's current head cannot
-- establish which commit GitHub computed an earlier answer against.
-- The runner's lock_timeout bounds the table lock wait. The old build names its own columns in
-- every read and write, so it remains schema-compatible, and an image rollback needs no DDL.
alter table pull_request_window_facts
    add column mergeable_base_sha text;
