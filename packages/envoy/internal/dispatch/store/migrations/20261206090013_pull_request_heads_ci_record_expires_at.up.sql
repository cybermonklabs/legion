-- 20261206090013_pull_request_heads_ci_record_expires_at.up.sql
--
-- Gives each pull request's head row when the listener's CI record of its head expires, and the
-- head the CI reconcile gave up reading from GitHub for good, beside ci_read_sha
-- (20261130021129_pull_request_heads_ci_read):
--
--   ci_record_expires_at  when the CI record of the row's current head leaves the CI bucket: the
--                         record's creation plus the bucket's age limit, 'infinity' where the
--                         bucket keeps records for ever. A head whose record has expired is read
--                         again by the CI reconcile (cireconcile.Pass), and a head whose record
--                         expires withdraws a state the settler computed from it. Null on every
--                         row this migration finds, which the reconcile reads as due.
--   ci_gave_up_sha        the head_sha the CI reconcile gave up reading from GitHub for good (a
--                         permanent refusal of its read): the reconcile reads that head no more,
--                         while every other stamped head stays recoverable. It is apart from
--                         ci_record_expires_at = 'infinity', which says only that the bucket keeps
--                         records for ever. Null on every row this migration finds.
--
-- pull_request_heads_ci_expiry holds exactly the rows the reconcile reads for an expired or
-- unread record: the open rows it has not given up on that hold a deadline or a stamp of their
-- current head, by deadline. A row leaves it when its pull request closes or merges, or when the
-- reconcile gives its head up.
--
-- No owe trigger watches either column (20261206090020_check_states_owe_pull_request_heads), so
-- the writes of the reconcile and of the settler that set them mark no issue.
--
-- Two added nullable columns and an index: the release before this one neither reads nor writes
-- the columns and serves beside this one unchanged (cmd/dispatch/README.md, "Database
-- migrations"). The columns take no default, so the alter writes no row; the index is built in
-- the runner's one transaction over the open rows alone, under the ACCESS EXCLUSIVE lock the alter
-- holds to the commit, as 20261130021129 builds pull_request_heads_ci_unread. The census answers
-- 0: the migration refuses no row.
alter table pull_request_heads
  add column ci_record_expires_at timestamptz,
  add column ci_gave_up_sha text;

create index pull_request_heads_ci_expiry on pull_request_heads (ci_record_expires_at, repo, number)
    where state = 'open' and ci_gave_up_sha is distinct from head_sha
      and (ci_record_expires_at is not null or ci_read_sha = head_sha);
