-- Store whether a repository waits because the write of GitHub's answer failed.
--
-- Another process can record a repository's default branch while the repository waits for its next
-- read. After a refused read that record ends the wait: the App sees the repository, so its GitHub id
-- can be read too. After a failed write it does not end it: the id can still be missing, and the
-- repository would otherwise go first in each pass and keep the others out.
--
-- The release before does not know the column. A wait that it adds counts as that of a refused read, one
-- that it changes keeps the mark it has, and it ends every wait at such a record.
alter table repository_default_branch_read_retries add column write_failed boolean not null default false;
grant select (write_failed) on repository_default_branch_read_retries to dispatch_reader;
