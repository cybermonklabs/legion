-- The issue keys the commit messages of a pull request name, as the last head write that read
-- those messages found them (delivery's storeCommitKeys): commit_keys_head and commit_keys_base
-- are the head commit and the base branch they were read at, since GitHub lists a pull request's
-- commits against its base; commit_keys are the keys the messages name, and commit_trailer_keys
-- the keys their `Dispatch:` trailer lines below each subject name. An event of the pull request
-- at the same head and base is attributed from them, so it reads no commit list of GitHub
-- (storedCommitKeys); a row that holds none, or the keys of another head or base, has its commits
-- read where they can decide its issue. A head write that moves the row's head leaves them as they
-- are, since they name the head they were read at.
alter table pull_request_heads
  add column commit_keys_head text,
  add column commit_keys_base text,
  add column commit_keys text[],
  add column commit_trailer_keys text[];
