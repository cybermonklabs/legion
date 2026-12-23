-- 20261223132002_events_agent_activity.up.sql
--
-- Keeps 20261223132001's agent_activity in step with events (dispatch://INFRA-7293): each event
-- a session writes, each update of an event's created_at or actor, each delete and a truncate.
-- Triggers rather than writes in events.Broker.Append for 20261117100015's reason: a process of
-- the release before this one appends events through its own Append over this schema while a
-- release rolls, the end-to-end seed dates and deletes events with bare statements
-- (packages/dispatch/e2e/seed.ts), and tests seed events with a bare insert; a trigger covers
-- every one of them, whichever build sends it.
--
-- Each row write fires two triggers with one `when` condition (20261223132001 says why two): an
-- immediate one records what the row owes (agent_activity_owe), and a constraint trigger deferred
-- to the commit, as 20261117100015's is, settles it (kept_values_settle). The session's
-- agent_activity row is so locked from the moment it is written until the transaction ends, and
-- taken at the commit it is locked after every lock the transaction's statements took, so a
-- transaction that appends one event and then locks another owner cannot deadlock with a second
-- write of the same session over it. The row is still written in the event's own transaction: a
-- reader on another connection sees the new activity exactly when it sees the event.
--
-- A new event moves its session's newest activity to the later of the two, and changes no count,
-- so it owes its session a read of its newest event, which the settle writes without a count. An
-- update that moves an event's created_at or actor, and a delete, can move a newest event earlier
-- or away, so those owe the old and the new actor a count. A truncate fires no row trigger: its
-- statement trigger counts again every session whose row names an activity, from what is left,
-- after it takes priority_members_lock, as kept_values_settle does before its first kept row
-- (20261223132001).
--
-- Functions and triggers alone: no statement reads a row of events, the largest table a
-- deployment holds. Its own migration, so its transaction holds that table's lock alone: create
-- trigger takes SHARE ROW EXCLUSIVE on events, which waits for the transactions that have written
-- an event and holds back new ones while it waits, under the runner's five-second bound
-- (pgmigrate.LockTimeout).
create function agent_activity_events_owed() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform agent_activity_owe(new.actor->>'id', false);
  elsif tg_op = 'DELETE' then
    perform agent_activity_owe(old.actor->>'id', true);
  else
    perform agent_activity_owe(case when old.actor->>'kind' = 'session' then old.actor->>'id' end, true);
    perform agent_activity_owe(case when new.actor->>'kind' = 'session' then new.actor->>'id' end, true);
  end if;
  return null;
end;
$$;

create function agent_activity_events_truncated() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  perform agent_activity_refresh(array(select session_id from agent_activity where last_activity is not null));
  return null;
end;
$$;

create trigger agent_activity_event_written_owed after insert on events
  for each row when (new.actor->>'kind' = 'session')
  execute function agent_activity_events_owed();

create constraint trigger agent_activity_event_written_settled after insert on events
  deferrable initially deferred
  for each row when (new.actor->>'kind' = 'session')
  execute function kept_values_settle();

create trigger agent_activity_event_moved_owed after update of created_at, actor on events
  for each row when ((old.actor->>'kind' = 'session' or new.actor->>'kind' = 'session')
                     and (old.created_at, old.actor) is distinct from (new.created_at, new.actor))
  execute function agent_activity_events_owed();

create constraint trigger agent_activity_event_moved_settled after update of created_at, actor on events
  deferrable initially deferred
  for each row when ((old.actor->>'kind' = 'session' or new.actor->>'kind' = 'session')
                     and (old.created_at, old.actor) is distinct from (new.created_at, new.actor))
  execute function kept_values_settle();

create trigger agent_activity_event_deleted_owed after delete on events
  for each row when (old.actor->>'kind' = 'session')
  execute function agent_activity_events_owed();

create constraint trigger agent_activity_event_deleted_settled after delete on events
  deferrable initially deferred
  for each row when (old.actor->>'kind' = 'session')
  execute function kept_values_settle();

create trigger agent_activity_events_truncated after truncate on events
  for each statement execute function agent_activity_events_truncated();
