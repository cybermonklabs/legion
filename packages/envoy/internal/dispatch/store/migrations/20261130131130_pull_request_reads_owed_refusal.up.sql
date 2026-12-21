-- 20261130131130_pull_request_reads_owed_refusal.up.sql
--
-- How GitHub refuses a read that a pull request is owed, and since when; and two indexes.
--
--   pull_request_reads_owed.refused_as     the word of the last refusal of an owed read:
--                                          'app_not_installed', 'repository_unreadable' or
--                                          'pull_request_not_found'. Null where the read is owed
--                                          for a failure, and on every row stored before this
--                                          migration.
--   pull_request_reads_owed.refused_since  the time of the first refusal of this owed read: set
--                                          where the row becomes a refusal, kept while it stays
--                                          one, and cleared where it becomes a failure. Null on a
--                                          refusal stored before this migration.
--
--   pull_request_reads_owed_repo_number    the owed row of one pull request, or of every pull
--                                          request of one repository, by its name in any letter
--                                          case (lower(repo), number). Its predicate keeps a name
--                                          over 1,024 bytes out of it, so no stored name can fail
--                                          the build of an entry; a reader by it names the same
--                                          condition.
--   pull_request_texts_messages_not_read   the texts rows of one repository, by its name in any
--                                          letter case, whose commit messages a read did not read.
--
-- No stored row can fail a statement here. Each column added is nullable with no default, so its
-- statement writes the catalog alone. lower(repo) of a name of at most 1,024 bytes is at most
-- 1,536 bytes in any database the guard of 20261130131125 admits, below the btree's limit of
-- 2,704. pull_request_texts holds no row that the release before this migration wrote, since that
-- release names the table nowhere.
--
-- Locks: the two alter table statements come first, so no statement takes ACCESS EXCLUSIVE on a
-- table after a build took SHARE on it. Each index reads its table once under that lock.
-- The release before this migration names
-- neither column, so it serves beside this one unchanged. Rolling back past this migration is an
-- image rollback alone.
-- replaces: 20261130131130_pull_request_reads_owed_refusal.up.sql sha256:a39e371fedfb6609daa6ed8a9d15a64c2f5ee1b25332ed6e8c4ed932295f497b
alter table pull_request_reads_owed add column refused_as text;
alter table pull_request_reads_owed add column refused_since timestamptz;

create index pull_request_reads_owed_repo_number on pull_request_reads_owed (lower(repo), number)
  where octet_length(repo) <= 1024;
create index pull_request_texts_messages_not_read on pull_request_texts (lower(repo))
  where commit_messages is null;
