-- 20261202100000_text_tree_rebuild_done_at.up.sql
-- Record when a display tree fill finishes so retention can wait a day before deleting older
-- versions. The release before does not write done_at; a done cursor with no timestamp is treated
-- as having finished long ago.
--
-- The next migration retires the trees already written by fills that have not finished. A fill
-- walks newest first, so resuming at its old cursor would leave those trees missing. Delete its
-- cursor so the next pass starts over. Finished cursors stay: a release whose fill was done does
-- not fill again during the rollout or after a rollback.
alter table text_tree_rebuild add column done_at timestamptz;
delete from text_tree_rebuild where not done;
