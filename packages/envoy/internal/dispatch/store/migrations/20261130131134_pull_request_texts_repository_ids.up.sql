-- 20261130131134_pull_request_texts_repository_ids.up.sql
--
-- GitHub's ids of the two repositories of a pull request. A repository keeps its id through every
-- rename, and a new one has an id of its own, so the ids tell a fork created under a renamed
-- repository's old name from the repository itself, which the names cannot.
--
--   pull_request_texts.head_repo_id  GitHub's id of the repository the head branch is in
--                                    (head.repo.id over REST, headRepository.databaseId over
--                                    GraphQL), to be taken from the same read as head_repo. Null
--                                    where GitHub's answer gave none, a deleted fork's null head
--                                    among them, and on every row stored before this migration.
--   pull_request_texts.base_repo_id  GitHub's id of the pull request's own repository
--                                    (base.repo.id, baseRepository.databaseId), from the same
--                                    read. Null where the answer gave none, and on every row
--                                    stored before this migration.
--
-- No statement in Dispatch's Go code writes pull_request_texts, so no read fills either id, and
-- both columns are null on every row.
--
-- No stored row can fail a statement here: both columns are nullable with no default, so each
-- statement writes the catalog alone. The release before this migration
-- names pull_request_texts in none of its statements. Rolling back past this migration is an image
-- rollback alone.
-- replaces: 20261130131134_pull_request_texts_repository_ids.up.sql sha256:e55e621af83795095241382e571cce513d2f66c80de66bbb8702db842ac9897a
-- replaces: 20261130131134_pull_request_texts_repository_ids.up.sql sha256:4fcb97956083b1283f42078af661d6c42b87c7b560decb8734223bcc587ad2e1
alter table pull_request_texts
  add column head_repo_id bigint,
  add column base_repo_id bigint;
