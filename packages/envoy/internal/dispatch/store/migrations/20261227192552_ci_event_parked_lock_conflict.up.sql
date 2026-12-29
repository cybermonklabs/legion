-- 20261227192552_ci_event_parked_lock_conflict.up.sql — a CI-lane message whose apply alone a lock
-- conflict ends, once the stream has held it an hour, is parked lock_conflict, and the replayer
-- applies it again as it applies a no_handler row.
--
-- The reason check is replaced in one statement, as 20261222194902_agent_token_scopes_settings.up.sql
-- replaces its: drop without cascade and add check not valid are catalog-only, and the check it
-- replaces is narrower than the new one, so every stored row satisfies the new one and no later
-- validation is needed.
--
-- The replayer's two partial indexes are built again over both reasons it reads, so its probes
-- (cievents.Replayer.Due and dueRows) stay index-only. The release before this one probes
-- reason = 'no_handler', which implies the new predicates, so the planner can still take these
-- indexes for it, and an index decides a plan, never an answer.
--
-- The alter table takes ACCESS EXCLUSIVE on ci_event_parked, and the runner's one transaction holds
-- it until the commit, so the plain drop index and create index below hold off no read or write
-- that lock does not; create index concurrently and drop index concurrently cannot run in that
-- transaction. ci_event_parked holds only parked CI-lane messages, so each build reads few rows.
alter table ci_event_parked
    -- squawk-ignore ban-drop-constraint
    drop constraint ci_event_parked_reason_check,
    add constraint ci_event_parked_reason_check
        check (reason in ('undecodable', 'no_handler', 'poison', 'lock_conflict')) not valid;
-- squawk-ignore require-concurrent-index-deletion
drop index ci_event_parked_due;
-- squawk-ignore require-concurrent-index-deletion
drop index ci_event_parked_retried;
-- squawk-ignore require-concurrent-index-creation
create index ci_event_parked_due on ci_event_parked (kind, not_before, stream_epoch, stream_seq)
    where reason in ('no_handler', 'lock_conflict');
-- squawk-ignore require-concurrent-index-creation
create index ci_event_parked_retried on ci_event_parked (kind, attempts)
    where reason in ('no_handler', 'lock_conflict') and attempts > 0;
