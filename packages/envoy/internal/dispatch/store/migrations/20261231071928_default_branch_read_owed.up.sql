-- Store when a repository owes a read of its default branch sooner than its daily read, and whether
-- GitHub refused the repository at its last failed read.
--
-- The listener copies each workflow run on the branch that GitHub names as the repository's default
-- to the repository's default_branch subject. Where that branch is not the recorded default branch,
-- the repository owes a read from the time of the run. A pull request that merges into the recorded
-- branch more than an hour after its last read owes one from an hour before the merge. The refresh
-- reads an owed repository once its last read is an hour old and an hour has passed since the retry
-- time of its last failed read (about 70 minutes after a failed read, 2 hours after a refused one),
-- and so does a verified close that counts such a merge. A read that starts after read_owed_at
-- clears it.
--
-- github_refused is true where GitHub answered the last failed read 404 or 403. A verified close then
-- counts the merge on the stored record of the branch, and says that it could not confirm the branch.
--
-- The release before neither reads nor writes either column. It reads each repository every hour, and
-- an owed read that its reads leave in place costs one more read an hour after the last. A retry row
-- that it writes keeps github_refused false.
alter table repository_default_branches add column read_owed_at timestamptz;
grant select (read_owed_at) on repository_default_branches to dispatch_reader;
alter table repository_default_branch_read_retries add column github_refused boolean not null default false;
grant select (github_refused) on repository_default_branch_read_retries to dispatch_reader;
