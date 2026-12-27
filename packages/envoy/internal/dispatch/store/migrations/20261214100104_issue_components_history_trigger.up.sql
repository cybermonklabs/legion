-- 20261214100104_issue_components_history_trigger.up.sql
--
-- Writes 20261214100004's issue_components_history row of each whole-issue event, in the event's
-- own transaction. A trigger rather than a write in events.Broker.Append, because the release
-- before still serves while this one starts, and it appends the same events through its own Append,
-- which writes no history row. The events stored before this migration commits are the background
-- fill's (store.RunHistoryFills, its progress row in 20261218191513).
--
-- The selection rule, which the fill writes word for word: the when list is the three whole-issue
-- types, the one type list the issue_components shadow reads, and the function's guard selects the
-- events of an issue. It reads `is not true`, the negation of the fill's `where` (`is true`), so
-- the two select the same events.
--
-- A plain trigger after each insert, not a constraint trigger deferred to the commit as
-- 20261117100015's events_session_title is: that one defers for its row lock on session_titles,
-- which a second write of the same session waits on, and this one inserts the row of a new event's
-- id, which no other writer waits on. At the insert it also reads each event as that event left it.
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

create or replace function public.issue_components_history_capture() returns trigger language plpgsql as $$
begin
  if (new.issue_key is not null) is not true then return null; end if;
  insert into public.issue_components_history (event_id, event_seq, created_at, kind, issue_key, mode, reason, inherited_from)
  values (new.id, new.seq, new.created_at, new.type, new.issue_key, new.payload->'components'->>'mode',
          new.payload->'components'->>'reason', new.payload->'components'->>'inherited_from');
  return null;
end;
$$;
create trigger issue_components_history_capture after insert on public.events for each row
  when (new.type in ('issue.created', 'issue.updated', 'issue.closed'))
  execute function public.issue_components_history_capture();
