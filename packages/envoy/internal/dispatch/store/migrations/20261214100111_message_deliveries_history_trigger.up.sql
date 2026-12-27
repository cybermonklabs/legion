-- 20261214100111_message_deliveries_history_trigger.up.sql
--
-- Writes 20261214100011's message_deliveries_history row of each receipt the message_deliveries
-- shadow reads, in the event's own transaction. A trigger rather than a write in
-- events.Broker.Append, because the release before still serves while this one starts, and it
-- appends the same events through its own Append, which writes no history row. The events stored
-- before this migration commits are the background fill's (store.RunHistoryFills, its progress row
-- in 20261218191520).
--
-- The selection rule, which the fill writes word for word: the when list is message.delivery, and
-- the function's guard keeps the receipts the shadow reads: an issue message's, its issue's event,
-- and a direct message's, an event of no owner, seq 0. It reads `is not true`, as every history
-- guard does, so a null leaves the event out as the fill's `where` does.
--
-- A payload value that is no value of its column's type is stored as null and never raises, so no
-- payload refuses the writer's event: each cast is of a case that answers the text only where
-- pg_input_is_valid takes it, which the planner cannot fold before the case runs. The message's id
-- and the attempt, which the shadow compared as text with the row's (`payload->>'message_id' =
-- d.message_id::text`, `payload->>'attempt' = d.attempt::text`), are a uuid and an integer only
-- where each is that type's own text: lower-case hex in hyphenated groups, and a decimal with no
-- sign but a minus, no leading zero and no space. A key that comparison matched with no row names
-- none here either.
--
-- A plain trigger after each insert, not a constraint trigger deferred to the commit as
-- 20261117100015's events_session_title is: that one defers for its row lock on session_titles,
-- and this one inserts the row of a new event's id, which no other writer waits on.
--
-- The function sets no lock_timeout, which would last for the rest of the writer's transaction.
-- Only a function and a trigger, so the migration holds the lock of events alone: create trigger
-- takes SHARE ROW EXCLUSIVE on events, which waits for the transactions that have inserted an event
-- and holds back new inserts for as long as it waits. The migration gives up that wait after 500 ms,
-- and the runner then tries the whole migration again. A statement that runs past 1 s ends the
-- try as well, and the runner makes three tries of that kind in all, since the file asks for them.
--
-- A rollback to the release before leaves the function and the trigger in place: that release
-- reads no history, and each event it appends that the trigger selects still writes its row, while
-- a fill the rollback cut short waits at its cursor until a release that runs the fill boots again.

-- pgmigrate:repeat-after-statement-timeout
set local lock_timeout = '500ms';
set local statement_timeout = '1s';

create or replace function public.message_deliveries_history_capture() returns trigger language plpgsql as $$
begin
  if (new.issue_key is not null or (new.issue_key is null and new.seq = 0 and new.artifact_id is null and new.project_key is null)) is not true then return null; end if;
  insert into public.message_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, project_key, message_id,
      attempt, delivery, session_id, state, error, duplicate)
  values (new.id, new.seq, new.created_at, new.type, new.issue_key, new.artifact_id, new.project_key,
          (case when new.payload->>'message_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then new.payload->>'message_id' end)::uuid,
          (case when new.payload->>'attempt' ~ '^(0|-?[1-9][0-9]*)$' and pg_input_is_valid(new.payload->>'attempt', 'integer')
                then new.payload->>'attempt' end)::integer,
          new.payload->>'delivery', new.payload->>'session_id', new.payload->>'state', new.payload->>'error',
          (case when pg_input_is_valid(new.payload->>'duplicate', 'boolean') then new.payload->>'duplicate' end)::boolean);
  return null;
end;
$$;
create trigger message_deliveries_history_capture after insert on public.events for each row
  when (new.type in ('message.delivery'))
  execute function public.message_deliveries_history_capture();
