-- 20261130131130_pull_request_reads_owed_refusal.up.sql
--
-- Two columns meant to record how GitHub refuses a read that a pull request is owed, and since
-- when; and two indexes. No Go code outside tests reads or writes pull_request_reads_owed or
-- pull_request_texts. Only the triggers of pull_request_heads write owed rows (20261130131123).
--
--   pull_request_reads_owed.refused_as     meant to hold the word of the last refusal of an owed
--                                          read: 'app_not_installed', 'repository_unreadable' or
--                                          'pull_request_not_found'. The column is text with no
--                                          check, and no statement writes it, so it is null on
--                                          every row.
--   pull_request_reads_owed.refused_since  meant to hold the time of the first refusal of this
--                                          owed read: set where the row becomes a refusal, kept
--                                          while it stays one, and cleared where it becomes a
--                                          failure. No statement sets, keeps or clears it: the
--                                          triggers' upsert, the one statement that makes a row a
--                                          failure, leaves it as it was. It is null on every row.
--
--   pull_request_reads_owed_repo_number    the owed row of one pull request, or of every pull
--                                          request of one repository, by its name in any letter
--                                          case (lower(repo), number). Its predicate keeps a name
--                                          over 1,024 bytes out of it, so no stored name can fail
--                                          the build of an entry. A query must name the same
--                                          condition for Postgres to use the index; no statement
--                                          selects from the table.
--   pull_request_texts_messages_not_read   the texts rows of one repository, by its name in any
--                                          letter case, whose commit messages a read did not read
--                                          (commit_messages null). No statement inserts into
--                                          pull_request_texts, so it holds no row.
--
-- No stored row can fail a statement here. Each column added is nullable with no default, so its
-- statement writes the catalog alone. lower(repo) of a name of at most 1,024 bytes is at most
-- 1,536 bytes in any database the guard of 20261130131125 admits, below the btree's limit of
-- 2,704. pull_request_texts holds no row that the release before this migration wrote, since that
-- release names the table nowhere.
--
-- Locks: the two alter table statements come first, so no statement takes ACCESS EXCLUSIVE on a
-- table after a build took SHARE on it. pull_request_reads_owed_repo_number reads its table once
-- under the ACCESS EXCLUSIVE lock that the alter table statements took and the transaction holds
-- to the commit. pull_request_texts_messages_not_read reads pull_request_texts once under the
-- SHARE lock its own build takes.
-- The release before this migration names
-- neither column, so it serves beside this one unchanged. Rolling back past this migration is an
-- image rollback alone.
-- replaces: 20261130131130_pull_request_reads_owed_refusal.up.sql sha256:a39e371fedfb6609daa6ed8a9d15a64c2f5ee1b25332ed6e8c4ed932295f497b
-- replaces: 20261130131130_pull_request_reads_owed_refusal.up.sql sha256:8e5952b701297ac9b5eef096fd742fc235fd9d0d0819932537a34233f2a46c21
alter table pull_request_reads_owed add column refused_as text;
alter table pull_request_reads_owed add column refused_since timestamptz;

create index pull_request_reads_owed_repo_number on pull_request_reads_owed (lower(repo), number)
  where octet_length(repo) <= 1024;
create index pull_request_texts_messages_not_read on pull_request_texts (lower(repo))
  where commit_messages is null;
