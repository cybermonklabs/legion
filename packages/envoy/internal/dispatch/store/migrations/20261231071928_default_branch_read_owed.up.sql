-- Store when a run on a repository's default branch named another branch than the recorded one.
--
-- The listener copies each workflow run on the branch that GitHub names as the repository's default
-- to the repository's default_branch subject. Where that branch is not the recorded default branch,
-- the repository owes a read: the refresh reads it once its last read is an hour old, and otherwise
-- a day after that read. A read that starts after read_owed_at clears it.
--
-- The release before neither reads nor writes the column. It reads each repository every hour, and an
-- owed read that its reads leave in place costs one more read an hour after the last.
alter table repository_default_branches add column read_owed_at timestamptz;
grant select (read_owed_at) on repository_default_branches to dispatch_reader;
