-- 20261224055601_commit_pull_reads_whole_answer.up.sql
--
-- The first of three migrations that mark which stored rows a whole read of a pull request's
-- commits wrote: this one commit_pull_reads, 20261224055602 pull_request_heads and
-- 20261224055603 delivery_pull_requests. It adds:
--
--   commit_pull_reads.answered_whole_at
--                        the marker of a recorded answer, which this build writes on each record.
--
-- The release before this one keeps writing during the roll and names no marker, so a trigger,
-- commit_pull_reads_whole_answer, clears the pair's marker on any update that leaves it as it
-- was, such as the release before's upsert.
--
-- Each of the three changes one of these tables in a transaction of its own, so none holds two of
-- them: the release before's writers take these tables, and a pull request's advisory lock, in
-- orders that would close a cycle with a migration that held two, and Postgres ends such a cycle
-- with 40P01 after deadlock_timeout, before the runner's lock_timeout. A trigger that fires in
-- one of them may take a weaker lock on another table (20261224055602 says which). The column is
-- nullable with no default, a change to the catalog alone; the alter table takes ACCESS EXCLUSIVE
-- on commit_pull_reads, which the runner's transaction holds to the commit.
--
-- An image rollback leaves the column and the trigger, and the release before reads neither. The
-- .down.sql restores the schema before this migration; an operator runs it on a lasting rollback,
-- after the down files of 20261224055605, 20261224055604, 20261224055603 and 20261224055602.
alter table commit_pull_reads add column answered_whole_at timestamptz;

create function commit_pull_reads_whole_answer() returns trigger language plpgsql as $$
begin
  if new.answered_whole_at is not distinct from old.answered_whole_at then
    new.answered_whole_at := null;
  end if;
  return new;
end $$;

create trigger commit_pull_reads_whole_answer before update on commit_pull_reads
  for each row execute function commit_pull_reads_whole_answer();
