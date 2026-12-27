-- 20261214100107_ask_followers_history_trigger.up.sql
--
-- Writes 20261214100007's ask_followers_history row of each event the ask_followers shadow reads,
-- in the event's own transaction. A trigger rather than a write in events.Broker.Append, because
-- the release before still serves while this one starts, and it appends the same events through its
-- own Append, which writes no history row. On events rather than on ask_followers, because the row
-- is an event's (its id, its seq, its created_at), and the shadow reads no row of ask_followers:
-- the comment route queues a reply's comment.created before the follower row it writes. The events
-- stored before this migration commits are the background fill's (store.RunHistoryFills, its
-- progress row in 20261218191516).
--
-- The selection rule, which the fill writes word for word: the when list is ask.opened, whose
-- author follows the ask, the two types of a follow and an unfollow, and the two types that create
-- a comment, whose author follows the ask of the reply's thread. The shadow reads the ask's state
-- events through one list of the seven state types but tests ask.opened alone, so the other six
-- decide no follower and are left out. The function's guard selects an event whose payload names
-- an id or an ask_id, the names the shadow reads an event by: the opening and a reply by the id,
-- for an event of any owner, and a follow or an unfollow by the ask's id. Which replies are the
-- ask's thread is the present comments.ask_id, which the shadow reads at the cut. It reads `is not
-- true`, as every history's guard does, the negation of the fill's `where` (`is true`), so the two
-- select the same events.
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

create or replace function public.ask_followers_history_capture() returns trigger language plpgsql as $$
begin
  if (new.payload->>'id' is not null or new.payload->>'ask_id' is not null) is not true then return null; end if;
  insert into public.ask_followers_history (event_id, event_seq, created_at, kind, item_id, author_kind, author_id, ask_id, session_id)
  values (new.id, new.seq, new.created_at, new.type,
          case when new.type not in ('ask.follower_added', 'ask.follower_removed') then new.payload->>'id' end,
          case when new.type not in ('ask.follower_added', 'ask.follower_removed') then new.payload->'author'->>'kind' end,
          case when new.type not in ('ask.follower_added', 'ask.follower_removed') then new.payload->'author'->>'id' end,
          case when new.type in ('ask.follower_added', 'ask.follower_removed') then new.payload->>'ask_id' end,
          case when new.type in ('ask.follower_added', 'ask.follower_removed') then new.payload->>'session_id' end);
  return null;
end;
$$;
create trigger ask_followers_history_capture after insert on public.events for each row
  when (new.type in ('ask.opened', 'ask.follower_added', 'ask.follower_removed', 'comment.created', 'comment.answered'))
  execute function public.ask_followers_history_capture();
