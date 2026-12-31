-- Store when a repository owes a read of its default branch sooner than its daily read.
--
-- The listener copies each workflow run on the branch that GitHub names as the repository's default
-- to the repository's default_branch subject. Where that branch is not the recorded default branch,
-- the repository owes a read from the time of the run. A pull request that merges into the recorded
-- branch more than an hour after its last read owes one from an hour before the merge. The refresh
-- reads an owed repository once its last read and its last failed read are both an hour old. A read
-- that starts after read_owed_at clears it.
--
-- The release before neither reads nor writes the column. It reads each repository every hour, and an
-- owed read that its reads leave in place costs one more read an hour after the last.
alter table repository_default_branches add column read_owed_at timestamptz;
grant select (read_owed_at) on repository_default_branches to dispatch_reader;
