-- 20261231053255_check_ins.up.sql: the check-in of each issue that has one, and one row for each
-- reminder that Dispatch recorded.
--
-- A check-in names one comment thread of its issue, the agent session that gets its prompt there,
-- the prompt and the interval. Only a person's request makes a row. check_ins_one_per_issue holds
-- one check-in for each issue among the rows that are not removed. A removed check-in keeps its row
-- with state 'removed', so its reminders stay in its thread: a removal and a move to another thread
-- leave such a row, and a move inserts the row of the new thread in the same transaction. anchor_at
-- is the time from which the next due time counts: the start, the move, the end of the last pause,
-- the last reopen or the last reminder. session_since is the database's clock at the start of the
-- session's assignment: the start, the owner's change of the session or a takeover of the issue's
-- claim. Only a reminder inserted at or after it counts toward the session's silence, so a change of
-- the session ends the former session's silence, also when the check-in comes back to it.
--
-- A reminder is a record, not a comment. unique (check_in_id, due_at) holds Dispatch to one reminder
-- for each due time. A reminder's thread is the thread of its check-in row, which a move does not
-- change. due_at and recorded_at are times of Dispatch's check-in clock; inserted_at is the
-- database's own, which compares with comments.created_at and check_ins.session_since, so a reader
-- orders a reminder against the thread's posts and the session's assignment by it. text is the
-- check-in's prompt at the time of the record, and event_id the check_in.reminded event that the
-- record wrote. check_in_reminders_since serves the read of a session's first reminder after its
-- last post, and check_ins_issue the read of an issue's reminders, removed check-ins' too.
--
-- Locks: the foreign keys take SHARE ROW EXCLUSIVE on issues and comments, so a write of either waits
-- for this short transaction, under the runner's lock_timeout (pgmigrate.LockTimeout). The tables are
-- new, so their indexes read no row. A release before this one neither reads nor names them.
create table public.check_ins (
  id uuid primary key default gen_random_uuid(),
  issue_key text not null references public.issues(key) on delete cascade,
  thread_id uuid not null references public.comments(id) on delete cascade,
  owner_login text not null,
  session_id text not null check (session_id <> ''),
  session_since timestamptz not null default clock_timestamp(),
  prompt text not null check (length(prompt) between 1 and 4000),
  -- The check allows five values of at most 24, so the column never nears the limit of int.
  -- squawk-ignore prefer-bigint-over-int
  interval_hours int not null check (interval_hours in (1, 2, 4, 12, 24)),
  state text not null check (state in ('active', 'paused', 'removed')),
  anchor_at timestamptz not null,
  created_at timestamptz not null,
  updated_at timestamptz not null
);

create unique index check_ins_one_per_issue on public.check_ins (issue_key) where state <> 'removed';
create index check_ins_issue on public.check_ins (issue_key);
create index check_ins_session on public.check_ins (session_id) where state <> 'removed';

create table public.check_in_reminders (
  id uuid primary key default gen_random_uuid(),
  check_in_id uuid not null references public.check_ins(id) on delete cascade,
  session_id text not null,
  due_at timestamptz not null,
  recorded_at timestamptz not null,
  inserted_at timestamptz not null default clock_timestamp(),
  text text not null,
  event_id bigint not null,
  unique (check_in_id, due_at)
);

create index check_in_reminders_since on public.check_in_reminders (check_in_id, session_id, inserted_at);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, issue_key, thread_id, owner_login, session_id, session_since, prompt, interval_hours, state, anchor_at,
      created_at, updated_at)
      on public.check_ins to dispatch_reader;
    grant select (id, check_in_id, session_id, due_at, recorded_at, inserted_at, text, event_id)
      on public.check_in_reminders to dispatch_reader;
  end if;
end
$$;
