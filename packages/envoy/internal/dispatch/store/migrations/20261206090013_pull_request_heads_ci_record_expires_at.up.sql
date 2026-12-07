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
-- The trigger pull_request_heads_ci_record_expiry clears ci_record_expires_at on each update that
-- moves head_sha to another commit, since the time is of a head the row no longer holds. Postgres
-- runs it for every writer, so a push the release before this one writes clears it too: that
-- release's head write names head_sha and never this column. An update that keeps the head keeps
-- the time. Every head writer names head_sha on each write, a write of the same head included, so
-- the trigger fires on `update of head_sha` only where its `when` finds the head moved. Postgres
-- fires the BEFORE UPDATE triggers of pull_request_heads in the order of their names, so this one
-- runs before pull_request_heads_older_read (20261130131126), which can skip the update: a skipped
-- update writes nothing, the clear included.
--
-- No owe trigger watches either column (20261206090020_check_states_owe_pull_request_heads), so
-- the writes of the reconcile and of the settler that set them mark no issue, and the trigger's
-- clear adds no mark to the one the head's move itself makes.
--
-- Two added nullable columns, an index, a function and a trigger: the release before this one
-- neither reads nor writes the columns, and a push it writes clears the time through the trigger,
-- so it serves beside this one unchanged (cmd/dispatch/README.md, "Database migrations"). The
-- columns take no default, so the alter writes no row; the index is built in the runner's one
-- transaction over the open rows alone, under the ACCESS EXCLUSIVE lock the alter holds to the
-- commit, as 20261130021129 builds pull_request_heads_ci_unread. `create function` locks no table,
-- and `create trigger` takes SHARE ROW EXCLUSIVE on pull_request_heads, a weaker lock than the
-- ACCESS EXCLUSIVE one the transaction already holds; neither reads a row. The census answers 0:
-- the migration refuses no row.
alter table pull_request_heads
  add column ci_record_expires_at timestamptz,
  add column ci_gave_up_sha text;

create index pull_request_heads_ci_expiry on pull_request_heads (ci_record_expires_at, repo, number)
    where state = 'open' and ci_gave_up_sha is distinct from head_sha
      and (ci_record_expires_at is not null or ci_read_sha = head_sha);

create function pull_request_heads_ci_record_expiry() returns trigger language plpgsql as $$
begin
  new.ci_record_expires_at := null;
  return new;
end $$;

create trigger pull_request_heads_ci_record_expiry before update of head_sha on pull_request_heads
  for each row when (new.head_sha is distinct from old.head_sha)
  execute function pull_request_heads_ci_record_expiry();
