-- Whether a deliberate delivery intent to a session keeps the wait of a message to the controller (INFRA-9487 R2):
-- true when its session held a controller role at the write, or when nobody read the role claims for it. This release
-- reads them once at each deliberate write and names the column in every insert; every session intent it writes false
-- keeps the limits of the release before this one. A role intent ignores the column: its target says whether it names
-- a project's controller role.
-- The default is true: a row stored before this migration, and each row the release before this one stores beside it
-- (its insert names its columns, and none is this one), was written without a read, so it keeps the controller's wait.
--
-- Locks: ACCESS EXCLUSIVE on delivery_intents, for a write of the catalog alone: a constant default rewrites and reads
-- no row. The lock_timeout is short, so a write that queues behind the lock request waits little; where it runs out,
-- the attempt rolls back and the runner tries the migration again after a pause (pgmigrate.LockTimeoutRetryBudget).
-- Rollback: an image rollback alone; this file's .down.sql drops the column.
set local lock_timeout = '500ms';
alter table public.delivery_intents add column controller_bound boolean not null default true;
grant select (controller_bound) on public.delivery_intents to dispatch_reader;
