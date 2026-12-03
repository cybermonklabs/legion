-- 20261203101021_events_agent_activity.up.sql
--
-- Keeps 20261203100856's agent_activity in step with events (dispatch://INFRA-7293): each event
-- a session writes, each update of an event's created_at or actor, each delete and a truncate.
-- Triggers rather than writes in events.Broker.Append for 20261117100015's reason: a process of
-- the release before this one appends events through its own Append over this schema while a
-- release rolls, the end-to-end seed dates and deletes events with bare statements
-- (packages/dispatch/e2e/seed.ts), and tests seed events with a bare insert; a trigger covers
-- every one of them, whichever build sends it.
--
-- Each row trigger is a constraint trigger deferred to the commit, as 20261117100015's is, for
-- its row lock: the session's agent_activity row is locked from the moment it is written until
-- the transaction ends, and taken at the commit it is locked after every lock the transaction's
-- statements took, so a transaction that appends one event and then locks another owner cannot
-- deadlock with a second write of the same session over it. The row is still written in the
-- event's own transaction: a reader on another connection sees the new activity exactly when it
-- sees the event.
--
-- A new event moves its session's newest activity to the later of the two, and changes no count,
-- so its trigger sets the row it finds to the event's created_at in one statement where that is
-- later than the row's (or the row has none), which an update applies to the row's latest
-- version once a writer holding it has committed: no change is lost and none is counted. Where
-- it finds the row already as late, as every event after the first of a transaction does, since
-- an event's created_at is the transaction's start, it writes no new version of the row: it takes
-- the row `for update`, the lock a written row would hold to the commit, and looks again once it
-- holds it, since a writer that held the row may have moved it earlier. A session with no row is
-- counted whole (agent_activity_refresh), since the row it lacks may be one the fill owes. An
-- update that moves an event's created_at or actor, and a delete, can move a newest event earlier
-- or away, so those count the old and the new actor again. A truncate fires no row trigger: its
-- statement trigger counts again every session whose row names an activity, from what is left.
--
-- Functions and triggers alone, so the pre-deploy census exempts the migration from its
-- table-size limit (internal/pgmigrate/exempt.go): no statement reads a row of events, the
-- largest table a deployment holds. Its own migration, so its transaction holds that table's lock
-- alone: create trigger takes SHARE ROW EXCLUSIVE on events, which waits for the transactions
-- that have written an event and holds back new ones while it waits, under the runner's
-- five-second bound.
create function agent_activity_events() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    update agent_activity set last_activity = new.created_at
     where session_id = new.actor->>'id' and (last_activity is null or last_activity < new.created_at);
    if not found then
      perform 1 from agent_activity where session_id = new.actor->>'id' for update;
      if found then
        update agent_activity set last_activity = new.created_at
         where session_id = new.actor->>'id' and (last_activity is null or last_activity < new.created_at);
      else
        perform agent_activity_refresh(array[new.actor->>'id']);
      end if;
    end if;
  elsif tg_op = 'DELETE' then
    perform agent_activity_refresh(array[old.actor->>'id']);
  else
    perform agent_activity_refresh(array[
      case when old.actor->>'kind' = 'session' then old.actor->>'id' end,
      case when new.actor->>'kind' = 'session' then new.actor->>'id' end]);
  end if;
  return null;
end;
$$;

create function agent_activity_events_truncated() returns trigger language plpgsql as $$
begin
  perform agent_activity_refresh(array(select session_id from agent_activity where last_activity is not null));
  return null;
end;
$$;

create constraint trigger agent_activity_event_written after insert on events
  deferrable initially deferred
  for each row when (new.actor->>'kind' = 'session')
  execute function agent_activity_events();

create constraint trigger agent_activity_event_moved after update of created_at, actor on events
  deferrable initially deferred
  for each row when ((old.actor->>'kind' = 'session' or new.actor->>'kind' = 'session')
                     and (old.created_at, old.actor) is distinct from (new.created_at, new.actor))
  execute function agent_activity_events();

create constraint trigger agent_activity_event_deleted after delete on events
  deferrable initially deferred
  for each row when (old.actor->>'kind' = 'session')
  execute function agent_activity_events();

create trigger agent_activity_events_truncated after truncate on events
  for each statement execute function agent_activity_events_truncated();
