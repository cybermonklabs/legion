-- 20261214100111_message_deliveries_history_trigger.up.sql
--
-- Writes 20261214100011's message_deliveries_history row of each receipt the message_deliveries
-- shadow reads, in the event's own transaction (dispatch://INFRA-7377, R4). A trigger rather than a
-- write in events.Broker.Append, because the release before still serves while this one starts,
-- and it appends the same events through its own Append, which writes no history row. The events
-- stored before this migration commits are 20261214100211's fill.
--
-- The selection rule, which the fill writes word for word: the when list is message.delivery, and
-- the function's guard keeps the receipts the shadow reads: an issue message's, its issue's event,
-- and a direct message's, an event of no owner, seq 0. It reads `is not true`, as every history
-- guard does, so a null leaves the event out as the fill's `where` does.
--
-- A payload value that is no value of its column's type is stored as null and never raises, so no
-- payload refuses the writer's event: each cast is of a case that answers the text only where
-- pg_input_is_valid takes it, which the planner cannot fold before the case runs.
--
-- A plain trigger after each insert, not a constraint trigger deferred to the commit as
-- 20261117100015's events_session_title is: that one defers for its row lock on session_titles,
-- and this one inserts the row of a new event's id, which no other writer waits on.
--
-- The function sets no lock_timeout, which would last for the rest of the writer's transaction.
-- Only a function and a trigger, so the migration holds the lock of events alone: create trigger
-- takes SHARE ROW EXCLUSIVE on events, which waits for the transactions that have inserted an event
-- and holds back new inserts for as long as it waits, under the runner's five-second bound.
create or replace function public.message_deliveries_history_capture() returns trigger language plpgsql as $$
begin
  if (new.issue_key is not null or (new.issue_key is null and new.seq = 0 and new.artifact_id is null and new.project_key is null)) is not true then return null; end if;
  insert into public.message_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, project_key, message_id,
      attempt, delivery, session_id, state, error, duplicate)
  values (new.id, new.seq, new.created_at, new.type, new.issue_key, new.artifact_id, new.project_key,
          (case when pg_input_is_valid(new.payload->>'message_id', 'uuid') then new.payload->>'message_id' end)::uuid,
          (case when pg_input_is_valid(new.payload->>'attempt', 'integer') then new.payload->>'attempt' end)::integer,
          new.payload->>'delivery', new.payload->>'session_id', new.payload->>'state', new.payload->>'error',
          (case when pg_input_is_valid(new.payload->>'duplicate', 'boolean') then new.payload->>'duplicate' end)::boolean);
  return null;
end;
$$;
create trigger message_deliveries_history_capture after insert on public.events for each row
  when (new.type in ('message.delivery'))
  execute function public.message_deliveries_history_capture();
