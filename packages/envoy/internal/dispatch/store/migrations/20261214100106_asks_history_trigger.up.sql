-- 20261214100106_asks_history_trigger.up.sql
--
-- Writes 20261214100006's asks_history row of each event the asks shadow reads, in the event's own
-- transaction. A trigger rather than a write in events.Broker.Append, because the release before
-- still serves while this one starts, and it appends the same events through its own Append, which
-- writes no history row. On events rather than on asks, because the row is an event's (its id, its
-- seq, its created_at), and a reply in an ask's thread writes no asks row. The events stored before
-- this migration commits are the background fill's (store.RunHistoryFills, its progress row in
-- 20261218191515).
--
-- The selection rule, which the fill writes word for word: the when list is the seven ask state
-- types, which the ask's state and its hand-back read, and the two types that create a comment,
-- whose first event of a reply in the ask's thread the hand-back's reply reads. The function's
-- guard selects an event whose payload names an id, the one name the shadow reads either by, for
-- an event of any owner: which replies are the thread's is the present comments.ask_id, which the
-- shadow reads at the cut. It reads `is not true`, as every history's guard does, the negation of
-- the fill's `where` (`is true`), so the two select the same events.
--
-- No payload makes the insert raise: each typed column the shadow casts from payload text casts a
-- CASE that yields the text only where pg_input_is_valid passes, else null, so it casts only text
-- the test passes, under a custom plan and the generic plan alike. A time that names now, today,
-- tomorrow or yesterday is left null too: its cast reads the clock, which here would be the
-- insert's and in the shadow was the read's. item_id stays text, as the shadow compares it.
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

create or replace function public.asks_history_capture() returns trigger language plpgsql as $$
begin
  if (new.payload->>'id' is not null) is not true then return null; end if;
  insert into public.asks_history (event_id, event_seq, created_at, kind, item_id, question, options, multiple, urgency, anchor,
                                   state, answer, resolution, edited_at, approval, block_id, block_artifact_id, asked_of,
                                   asked_of_by, asked_of_at)
  select new.id, new.seq, new.created_at, new.type, new.payload->>'id', s.payload->>'question', s.payload->'options',
         (case when pg_input_is_valid(s.payload->>'multiple', 'boolean') then s.payload->>'multiple' end)::boolean,
         s.payload->>'urgency', s.payload->'anchor', s.payload->>'state', s.payload->'answer', s.payload->'resolution',
         (case when pg_input_is_valid(s.payload->>'edited_at', 'timestamptz')
                    and s.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
               then s.payload->>'edited_at' end)::timestamptz,
         s.payload->'approval', s.payload->>'block_id',
         (case when pg_input_is_valid(s.payload->'block_artifact'->>'id', 'uuid') then s.payload->'block_artifact'->>'id' end)::uuid,
         s.payload->>'asked_of', s.payload->>'asked_of_by',
         (case when pg_input_is_valid(s.payload->>'asked_of_at', 'timestamptz')
                    and s.payload->>'asked_of_at' !~* '(now|today|tomorrow|yesterday)'
               then s.payload->>'asked_of_at' end)::timestamptz
  from (select case when new.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back',
                                      'ask.asked_of', 'ask.anchor_refreshed')
                    then new.payload end as payload) s;
  return null;
end;
$$;
create trigger asks_history_capture after insert on public.events for each row
  when (new.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of',
                     'ask.anchor_refreshed', 'comment.created', 'comment.answered'))
  execute function public.asks_history_capture();
