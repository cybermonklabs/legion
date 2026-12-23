-- 20261216210824_check_states_owed_notify_later.up.sql
--
-- Each mark of check_states_owed inserted due later than its transaction's start notifies
-- dispatch_check_states_owed at commit, so the check states settler of every process
-- (api.Background.RunCheckStates) reads the new earliest due time and holds its one timer for it,
-- in place of the pass each second it ran for a mark no notification announced. Only the settler
-- inserts such a mark: the one it leaves to read a CI record again after a failed read, and the
-- one it leaves for when a record leaves the CI bucket. The process that inserts one can stop
-- before the mark falls due, and no other process read it before.
--
-- A trigger rather than a notify in Go, so the marks the release before this one leaves during a
-- deploy notify this release's settlers too. A mark check_states_owe inserts is due at its
-- transaction's start (the column's default, now()), and check_states_owe notifies for it itself,
-- so the condition leaves it out. Postgres folds the repeats of one transaction into one
-- notification.
--
-- The release before this one runs its pass each second beside this one, and one more pass on
-- each notification costs it a read. Its own migration, so the transaction holds
-- check_states_owed's SHARE ROW EXCLUSIVE alone, for its catalog write. While the create waits
-- for that lock behind a writer, a mark's insert queues behind the create, for at most the
-- runner's lock timeout of each attempt (pgmigrate.LockTimeout, whose value the operating-limits
-- reference gives: https://cybermonklabs.github.io/legion/dispatch/reference/limits/), after
-- which the attempt gives the lock up and the inserts go on.
-- replaces: 20261216210824_check_states_owed_notify_later.up.sql sha256:5861401311ccbe5c5f2f1bfb4c4e6a0828656d58e379bed37fca9c522806cbe4
create function check_states_owed_notify_later() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_check_states_owed', '');
  return null;
end $$;
create trigger check_states_owed_notify_later after insert on check_states_owed
  for each row when (new.due_at > now())
  execute function check_states_owed_notify_later();
