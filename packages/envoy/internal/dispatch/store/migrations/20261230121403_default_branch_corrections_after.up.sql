-- Store how far a changed default branch has corrected the finished pull requests of its repository.
--
-- A new default branch changes which merged pull requests count as delivered, so Dispatch writes a
-- new pull_request.finalized event for each one whose answer changes. All of them in one transaction
-- do not fit into its 15 seconds once a repository has several thousand. They are written in batches,
-- in the order of the pull requests' numbers, and corrections_after is the number that the last batch
-- ended at: 0 where the branch has just changed, and null where nothing is left. A later pass goes on
-- there, also after a restart.
--
-- The release before neither reads nor writes the column. It corrects every pull request in the
-- transaction that changes the branch, and a later batch finds nothing to correct among those.
alter table repository_default_branches add column corrections_after integer;
grant select (corrections_after) on repository_default_branches to dispatch_reader;
