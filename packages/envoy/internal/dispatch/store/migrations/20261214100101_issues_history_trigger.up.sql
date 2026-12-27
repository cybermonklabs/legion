-- 20261214100101_issues_history_trigger.up.sql
--
-- Writes 20261214100001's issues_history row of each event the issues shadow reads, in the event's
-- own transaction. A trigger rather than a write in events.Broker.Append, because the release
-- before still serves while this one starts, and it appends the same events through its own Append,
-- which writes no history row. The events stored before this migration commits are the background
-- fill's (store.RunHistoryFills, its progress row in 20261218191510).
--
-- The selection rule, which the fill writes word for word: the function's guard selects the events
-- of an issue. It holds no list of types, because the shadow's updated_at and last_seq read each
-- event of the issue whatever its type, so a type added to the log later is recorded with no change
-- here. The guard reads `is not true`, the negation of the fill's `where` (`is true`), so the two
-- select the same events. The when clause holds the guard's condition alone, so an event of another
-- owner calls no function, and asof's TestAHistoryRowCommitsWithItsWrite holds the one to the
-- other.
--
-- A whole-issue event's columns are its payload's (state); a whole-issue event's and a claim's
-- claim columns are their payload's claim (claim); every other type holds null in both. A payload
-- value that its column's type cannot hold is held as null, so no payload makes the event's write
-- fail, and so is a time or a date that a cast resolves when it runs (now, today, tomorrow,
-- yesterday), which the payload shadow resolved at each read. Each cast is of the CASE that tests
-- the value with pg_input_is_valid, so it casts only a value the test passes, under a custom plan
-- and the generic plan alike.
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

create or replace function public.issues_history_capture() returns trigger language plpgsql as $$
begin
  if (new.issue_key is not null) is not true then return null; end if;
  insert into public.issues_history (event_id, event_seq, created_at, kind, issue_key, title, status, labels, parent_key, route,
                                     updated_at, closed_at, rank, priority, assignee, claimed_by, claimed_at, repo, due_date)
  select new.id, new.seq, new.created_at, new.type, new.issue_key,
         p.state->>'title', p.state->>'status',
         case when p.state is not null then array(select jsonb_array_elements_text(
           case jsonb_typeof(p.state->'labels') when 'array' then p.state->'labels' else '[]'::jsonb end)) end,
         p.state->>'parent', p.state->>'route',
         (case when pg_input_is_valid(p.state->>'updated_at', 'timestamptz')
                    and (p.state->>'updated_at') !~* '(now|today|tomorrow|yesterday)' then p.state->>'updated_at' end)::timestamptz,
         (case when pg_input_is_valid(p.state->>'closed_at', 'timestamptz')
                    and (p.state->>'closed_at') !~* '(now|today|tomorrow|yesterday)' then p.state->>'closed_at' end)::timestamptz,
         p.state->>'rank',
         (case when pg_input_is_valid(p.state->>'priority', 'smallint') then p.state->>'priority' end)::smallint,
         p.state->>'assignee', p.claim->'actor',
         (case when pg_input_is_valid(p.claim->>'at', 'timestamptz')
                    and (p.claim->>'at') !~* '(now|today|tomorrow|yesterday)' then p.claim->>'at' end)::timestamptz,
         p.state->>'repo',
         (case when pg_input_is_valid(p.state->>'due_date', 'date')
                    and (p.state->>'due_date') !~* '(now|today|tomorrow|yesterday)' then p.state->>'due_date' end)::date
  from (select case when new.type in ('issue.created', 'issue.updated', 'issue.closed') then new.payload end as state,
               case when new.type in ('issue.created', 'issue.updated', 'issue.closed', 'issue.claimed', 'issue.released')
                    then new.payload->'claim' end as claim) p;
  return null;
end;
$$;
create trigger issues_history_capture after insert on public.events for each row
  when (new.issue_key is not null)
  execute function public.issues_history_capture();
