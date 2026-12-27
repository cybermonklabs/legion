-- A replay of an accepted plan cancellation observes every event its write committed: event_ids
-- holds them all, and event_id stays the plan event of that write. A row an earlier image wrote
-- has no event_ids, and its replay names its event_id alone.
alter table workflow_plan_cancellation_answers add column event_ids bigint[] not null default '{}';
