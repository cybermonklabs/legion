-- 20261212230738_read_state_deletes_owed.up.sql
--
-- The marks of this release that a build of the release before deletes:
--   read_state_deletes_owed   deletes that leave an asserted mark in the store, for
--                             graphcensus.CatchUpOwedRows to retract.
--
-- The release before deletes a projection row without retracting its tuple. Unlike an update,
-- a delete leaves no row for the unmarked-row backfill to state. Capture the newest asserted
-- tuple's seq so the catch-up cannot retract or excuse a later mark at the same key. A same-value
-- re-snooze or backfill can repeat the value, moment and event, but not graph_tuples.seq.
-- Do not require old.tuples_stored_at: 20261116170000 clears it on an older build's update,
-- which can precede a delete of that same row.
--
-- This release's pool sets dispatch.store_marker_writer to 'on', so its own deletes pay only
-- the WHEN test. Keep the test in the function too, for a caller without that WHEN. Read the
-- newest tuple through graph_tuples_current as graphstore.CurrentRelationRead does; write only
-- the queue. The catch-up alone locks queue rows, so capture adds no writer-lock dependency
-- and writes no tuple.
--
-- CREATE TRIGGER takes SHARE ROW EXCLUSIVE, not ACCESS EXCLUSIVE, on each of the three existing
-- tables until commit. A serving writer can visit these tables in another order and form a
-- deadlock with the migration. A 500 ms lock_timeout, below the default 1 s deadlock_timeout,
-- makes the migration give up first with 55P03, having applied nothing; the writer can finish
-- before pgmigrate.LockTimeoutAttempts retries. The table is new; no statement locks another
-- existing table. An image rollback leaves capture active and the queue accumulating until
-- this release serves again and drains it.
set local lock_timeout = '500ms';

-- kept for one release: inbox-roll-catch-up
create table read_state_deletes_owed (
  id bigserial primary key,
  mark_table text not null,
  person_id text not null,
  relation text not null,
  target_kind text not null,
  target_id text not null,
  mark_seq bigint not null,
  deleted_at timestamptz not null default now()
);

-- kept for one release: inbox-roll-catch-up
create function read_state_deletes_owed_by_older_writer() returns trigger language plpgsql as $$
declare
  person text;
  target text;
  newest_seq bigint;
  newest_asserted boolean;
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    person := public.user_threads_login(old.login);
    target := to_jsonb(old) ->> tg_argv[2];
    select t.seq, t.asserted into newest_seq, newest_asserted
    from public.graph_tuples t
    where t.from_kind = 'person'
      and (t.from_id, t.kind, t.to_kind, t.to_id) >= (person, tg_argv[0], tg_argv[1], target)
      and (t.from_id, t.kind, t.to_kind, t.to_id) <= (person, tg_argv[0], tg_argv[1], target)
      and t.to_kind <> 'value' and t.kind <> 'delivered_to'
    order by t.from_id, t.kind, t.to_kind, t.to_id, t.seq desc
    limit 1;
    if newest_asserted then
      insert into public.read_state_deletes_owed (mark_table, person_id, relation, target_kind, target_id, mark_seq)
      values (tg_table_name, person, tg_argv[0], tg_argv[1], target, newest_seq);
    end if;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create trigger user_ask_snooze_deletes_owed after delete on user_ask_snooze
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function read_state_deletes_owed_by_older_writer('snoozed', 'ask', 'ask_id');

-- kept for one release: inbox-roll-catch-up
create trigger user_agent_thread_dismissed_deletes_owed after delete on user_agent_thread_dismissed
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function read_state_deletes_owed_by_older_writer('dismissed', 'message', 'message_id');

-- kept for one release: inbox-roll-catch-up
create trigger user_agent_reply_read_deletes_owed after delete on user_agent_reply_read
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function read_state_deletes_owed_by_older_writer('reply_read', 'message', 'reply_id');
