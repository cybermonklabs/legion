-- 20261117100015_events_session_titles.up.sql
-- replaces: 20261117100015_events_session_titles.up.sql sha256:2e049917ee6abab0b105b224dfe7ececd3eba2b8e64b21d475e1f331abb95bff
--
-- Keeps 20261117100008's session_titles in step with events (dispatch://INFRA-2916, R13): every
-- event a session writes stamping a title records that title as the session's own, unless the
-- row already holds a title the session stamped at the same instant or later.
-- delivery.ResolveSessionTitles reads that row by primary key where it used to resolve the title
-- out of events on every page read.
--
-- A trigger rather than a write in events.Broker.Append or QueueAppend, which queue the server's
-- one insert of an event: the eventinsert analyzer (internal/lint/eventinsert), which replaced
-- api.TestOnlyTheBrokerInsertsEvents, holds that no other server code inserts one. Other writers
-- insert events, and a write in the broker would reach none of them. A process of an earlier
-- release that runs over this schema, as the two-build test runs one beside this build, appends
-- events through its own broker, which writes no title; and the tests that seed events with a bare
-- insert (api's delivery_session_groups_test.go and legion_board_test.go among them) would each
-- have to write the title row themselves. The trigger runs in Postgres, so it covers every insert
-- from the commit of this migration on, whichever build sends it. The events stored before that
-- are 20261117100016's fill.
--
-- The rule is the read it replaces, the newest title a session stamped: an event of a session
-- actor whose origin carries a non-empty session_title (an event that carries none, as a
-- delivery reply does, takes no title away), the newest created_at winning. `where
-- excluded.titled_at > session_titles.titled_at` is that order: an event whose transaction
-- opened before the stored one's and committed after it leaves the newer title in place. It is
-- `>` and not `>=` because of the tie, two titled events of one session at one created_at, which
-- one transaction's events all are (created_at defaults to now(), the transaction's start). The
-- read this replaces stated no order for it and took the first of them in
-- events_session_actor_created_at_idx, whose rows of equal key lie in heap order: the order they
-- were inserted in, on a heap they were appended to. The trigger fires in insert order, so `>`
-- keeps the first event of the instant, and the fill names the same tie outright, the lower event
-- id. An actor with no id is no session a reader can ask about, and the primary key would refuse
-- it, so the guard leaves it out.
--
-- It is a constraint trigger deferred to the commit, as 0120's is, for its row lock. The upsert
-- locks the session's row until the transaction ends. Taken at the insert, that lock would be
-- held through everything the transaction does after it, and a write that appends one event and
-- then locks another owner's row could deadlock with a second write of the same session that
-- holds that owner and waits for the title row: two parallel writes of one agent, which is
-- ordinary. At the commit every statement of the transaction has taken the locks it takes, so
-- the title row is locked after all of them. The row is still written in the event's own
-- transaction: a reader on another connection sees the new title exactly when it sees the event.
-- A read later in the same transaction does not, and no caller of ResolveSessionTitles reads a
-- title after appending an event in its own transaction.
--
-- A function and a trigger alone; neither statement reads a row of events.
-- Its own migration holds that table's lock alone: CREATE TRIGGER takes SHARE ROW EXCLUSIVE,
-- which waits for transactions
-- that have inserted an event and holds back new inserts for as long as it waits, under
-- pgmigrate.LockTimeout.
--
-- `events_session_title` is both the function and the constraint trigger `after insert on events`,
-- `deferrable initially deferred`. It writes a session's titled event under `on conflict
-- (session_id) do update … where excluded.titled_at > session_titles.titled_at`. If separate
-- transactions have the same start microsecond, the first to commit a title keeps it, where the
-- previous read could choose the other. A later titled event replaces either.
-- The trigger fires only on inserts made after this migration. Creating it rewrites no stored row,
-- but each firing can update the session's row of session_titles.
-- replaces: 20261117100015_events_session_titles.up.sql sha256:9a7c51bd7cecb0abd1482711aee21af1f12838c25497788885a328fa362ac75c
-- replaces: 20261117100015_events_session_titles.up.sql sha256:b3ac2437214f3b5a90ac27eba9db97a388d0341938ea08051488d1ae4684cc8e
create function events_session_title() returns trigger language plpgsql as $$
begin
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
create constraint trigger events_session_title after insert on events
  deferrable initially deferred
  for each row when (new.actor->>'kind' = 'session' and new.actor->>'id' is not null
                     and nullif(new.actor->'origin'->>'session_title', '') is not null)
  execute function events_session_title();
