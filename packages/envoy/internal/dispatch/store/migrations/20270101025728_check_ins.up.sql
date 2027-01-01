-- 20270101025728_check_ins.up.sql: the check-in of each issue that has one.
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
-- The reminders stay in the event log. The check-in's row lock and anchor_at serialize reminders
-- for one due time. The database clock after the lock dates a reminder against posts and assignments.
-- The event log's high ID at creation lets a read skip the older events while the index is building.
--
-- Locks: the foreign keys take SHARE ROW EXCLUSIVE on issues and comments, so a write of either waits
-- for this short transaction, under the runner's lock_timeout (pgmigrate.LockTimeout). The check-ins
-- table is new, so its indexes read no row. A release before this one does not name it.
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
  event_id_before_creation bigint not null default 0,
  created_at timestamptz not null,
  updated_at timestamptz not null
);

create unique index check_ins_one_per_issue on public.check_ins (issue_key) where state <> 'removed';
create index check_ins_issue on public.check_ins (issue_key);
create index check_ins_session on public.check_ins (session_id) where state <> 'removed';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, issue_key, thread_id, owner_login, session_id, session_since, prompt, interval_hours, state, anchor_at,
      event_id_before_creation, created_at, updated_at)
      on public.check_ins to dispatch_reader;
  end if;
end
$$;
