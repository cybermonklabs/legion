-- 20261231053255_check_ins.up.sql: the check-ins of comment threads, the one prompt and the one
-- interval of each issue that has check-ins, and one row for each reminder that Dispatch recorded.
--
-- A check-in names the agent session that gets the issue's prompt on the issue's schedule in one
-- comment thread of the issue. Only a person's request makes a row. A removed check-in keeps its row
-- with state 'removed', so its reminders stay in the thread; check_ins_one_per_thread holds one
-- check-in for each thread among the rows that are not removed, so a person can turn on a new one
-- after a removal. anchor_at is the time from which the next due time counts: the start, the end of
-- the last pause, the last reopen or the last reminder. session_since is the database's clock at the
-- start of the session's assignment: the create, the owner's change of the session or a takeover of
-- the issue's claim. Only a reminder inserted at or after it counts toward the session's silence, so
-- a change of the session ends the former session's silence, also when the check-in comes back to it.
--
-- A reminder is a record, not a comment. unique (check_in_id, due_at) holds Dispatch to one reminder
-- for each due time. due_at and recorded_at are times of Dispatch's check-in clock; inserted_at is the
-- database's own, which compares with comments.created_at and check_ins.session_since, so a reader
-- orders a reminder against the thread's posts and the session's assignment by it. text is the
-- issue's prompt at the time of the record, and event_id the check_in.reminded event that the record
-- wrote. check_in_reminders_since serves the read of a session's first reminder after its last post.
--
-- Locks: the foreign keys take SHARE ROW EXCLUSIVE on issues and comments, so a write of either waits
-- for this short transaction, under the runner's lock_timeout (pgmigrate.LockTimeout). The tables are
-- new, so their indexes read no row. A release before this one neither reads nor names them.
create table public.issue_check_in_settings (
  issue_key text primary key references public.issues(key) on delete cascade,
  prompt text not null check (length(prompt) between 1 and 4000),
  -- The check allows five values of at most 24, so the column never nears the limit of int.
  -- squawk-ignore prefer-bigint-over-int
  interval_hours int not null check (interval_hours in (1, 2, 4, 12, 24)),
  updated_at timestamptz not null,
  updated_by text not null
);

create table public.check_ins (
  id uuid primary key default gen_random_uuid(),
  issue_key text not null references public.issues(key) on delete cascade,
  thread_id uuid not null references public.comments(id) on delete cascade,
  owner_login text not null,
  session_id text not null check (session_id <> ''),
  session_since timestamptz not null default clock_timestamp(),
  state text not null check (state in ('active', 'paused', 'removed')),
  anchor_at timestamptz not null,
  created_at timestamptz not null,
  updated_at timestamptz not null
);

create unique index check_ins_one_per_thread on public.check_ins (thread_id) where state <> 'removed';
create index check_ins_session on public.check_ins (session_id) where state <> 'removed';
create index check_ins_issue on public.check_ins (issue_key) where state <> 'removed';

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
    grant select (issue_key, prompt, interval_hours, updated_at, updated_by)
      on public.issue_check_in_settings to dispatch_reader;
    grant select (id, issue_key, thread_id, owner_login, session_id, session_since, state, anchor_at, created_at, updated_at)
      on public.check_ins to dispatch_reader;
    grant select (id, check_in_id, session_id, due_at, recorded_at, inserted_at, text, event_id)
      on public.check_in_reminders to dispatch_reader;
  end if;
end
$$;
