-- The GitHub repository id each head row's pull request is held by where the write held it to its
-- head repository rather than its own: a parent's pull request read through the fork its head is
-- in, whose own repository id is the parent's, which the fork's project does not record. The head
-- upsert (UpsertPullRequestHead, PullRequestHead.HeldRepositoryID) writes the head repository's id
-- GitHub named for such a row, and null for every other row and where GitHub named no id of the
-- head. The pass over stored rows holds an issue for a pull request by this id where it is stored,
-- and by the row's own pull_repository_id where it is not (attributionRowColumns, attributionHeld).
-- A nullable column with no default: a row the release before writes, and every row stored before
-- this migration, keeps null, so the pass reads it as it did.
alter table pull_request_heads
    add column held_repository_id bigint check (held_repository_id > 0);
