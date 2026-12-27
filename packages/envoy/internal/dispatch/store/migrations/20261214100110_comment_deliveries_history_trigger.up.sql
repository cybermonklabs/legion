-- 20261214100110_comment_deliveries_history_trigger.up.sql
--
-- Writes 20261214100010's comment_deliveries_history row of each event the comment_deliveries
-- shadow reads, in the event's own transaction. A trigger rather than a write in
-- events.Broker.Append, because the release before still serves while this one starts, and it
-- appends the same events through its own Append, which writes no history row. The events stored
-- before this migration commits are the background fill's (store.RunHistoryFills, its progress row
-- in 20261218191519).
--
-- The selection rule, which the fill writes word for word: the when list is the receipt and the
-- types that create a comment (asof's commentCreatedTypes), and the function's guard keeps the
-- events the shadow's two reads take: a receipt of a comment's owner, an issue or a document
-- (ownedBy), and a reply's creating event by its id in the payload, whatever owns it. It reads `is
-- not true`, as every history guard does, so a null leaves the event out as the fill's `where`
-- does.
--
-- A payload value that is no value of its column's type is stored as null and never raises, so no
-- payload refuses the writer's event: each cast is of a case that answers the text only where
-- pg_input_is_valid takes it, which the planner cannot fold before the case runs. The comment's id
-- and the attempt, which the shadow compared as text with the row's (`payload->>'comment_id' =
-- d.comment_id::text`, `payload->>'attempt' = d.attempt::text`, and a reply's `payload->>'id'`),
-- are a uuid and an integer only where each is that type's own text: lower-case hex in hyphenated
-- groups, and a decimal with no sign but a minus, no leading zero and no space. A key that
-- comparison matched with no row names none here either.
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

create or replace function public.comment_deliveries_history_capture() returns trigger language plpgsql as $$
begin
  if (new.issue_key is not null or new.artifact_id is not null or new.payload->>'id' is not null) is not true then return null; end if;
  insert into public.comment_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, comment_id, target,
      attempt, delivery, session_id, state, error, reply_id, duplicate)
  select new.id, new.seq, new.created_at, new.type, new.issue_key, new.artifact_id,
         (case when named.comment ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then named.comment end)::uuid,
         named.receipt->>'target',
         (case when named.receipt->>'attempt' ~ '^(0|-?[1-9][0-9]*)$' and pg_input_is_valid(named.receipt->>'attempt', 'integer')
               then named.receipt->>'attempt' end)::integer,
         named.receipt->>'delivery', named.receipt->>'session_id', named.receipt->>'state', named.receipt->>'error',
         (case when pg_input_is_valid(named.receipt->>'reply_id', 'uuid') then named.receipt->>'reply_id' end)::uuid,
         (case when pg_input_is_valid(named.receipt->>'duplicate', 'boolean') then named.receipt->>'duplicate' end)::boolean
  from (select case when new.type = 'comment.delivery' then new.payload->>'comment_id' else new.payload->>'id' end as comment,
               case when new.type = 'comment.delivery' then new.payload end as receipt) named;
  return null;
end;
$$;
create trigger comment_deliveries_history_capture after insert on public.events for each row
  when (new.type in ('comment.delivery', 'comment.created', 'comment.answered'))
  execute function public.comment_deliveries_history_capture();
