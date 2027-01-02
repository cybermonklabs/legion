-- 20270101144900_merge_bot_operator_stops.up.sql: the stops that an operator sets on the merge bot's
-- landings in a repository (mergebot.OperatorStop), with PATCH /api/v2/settings and its member
-- merge_bot (`dispatch merge-bot-stop`), and GET /api/v2/settings?include=merge_bot reads them.
--
-- While a row with no cleared_at stands for a repository, the bot sends no merge call and posts no
-- merge-bot success there. It reads the row before each of them, so a stop that is set while a landing
-- is under way stops that landing before its next merge call. A cleared row stays, as the record of who
-- stopped and resumed the landings, when and why.
--   repo            the repository, owner/name in lower case, as the merge window names it.
--   stopped_by      who set the stop: the caller as the write records an actor (model.Actor).
--   reason          why, in the caller's words.
--   stopped_at      the database's clock when the stop was set.
--   cleared_by      who cleared the stop, as stopped_by names them, cleared_at when, and cleared_reason
--                   why: all three are null while the stop stands.
--   last_change     the number of the repository's change that made the row what it is, its stop or
--                   its clearing, from merge_bot_operator_stop_fences.changes.
--   removed_unanswered, removed_gone
--                   how many send records a stop's confirmation reported and removed while the row
--                   was the repository's latest change: records of sends that their context cut off
--                   before an answer, and records of sends whose process left the registry. Each such
--                   send may have reached GitHub. removed_at is the time of the last removal, null
--                   where none was removed. The removal and these counts commit together.
-- At most one stop stands for a repository (merge_bot_operator_stops_standing), and the row of a
-- repository's highest last_change is its state (merge_bot_operator_stops_last_change), whatever the
-- clock said at each change.
--
-- merge_bot_operator_stop_fences holds one row for each repository whose stop somebody changed. A
-- change of the stop holds the row FOR UPDATE before its first write, so two changes of one repository
-- take their turns. The fence counts real changes and records removals by a stop so a concurrent
-- stop can distinguish them from senders settling their own records.
--
-- merge_bot_operator_stop_sends holds one row for each merge call or merge-bot post that the bot may be
-- sending, under an id that the sender makes, so a save whose reply was lost saves the same row. The
-- bot records its process instance, which every row holds, reads the stop, and sends only where no
-- stop stands; it reads the stop once more right before the call goes out, and deletes the row where
-- that read refuses the call.
-- A sender deletes its record if it sent nothing, if the call returned before its context ended,
-- or if GitHub answered the call. A call that its context cut off before an answer is unanswered.
-- A stop reads the records after its
-- commit, waits for its senders to settle them, and reports any remaining, unanswered or gone
-- senders; an unanswered row counts as unanswered only. It removes only the unanswered or gone
-- records it reported, under the repositories' fences, and counts them on the repository's latest
-- stop row. No send row holds a time. A process records a
-- send only while the process registry holds its instance.
--
-- server_process_merge_bot_stop_protocols records which server builds follow this protocol. A
-- registered process without a sufficient protocol prevents confirmation. The release before
-- this one reads and writes none of these tables and can still land while a stop stands.
-- The new tables take no locks on existing tables. The read role may read their columns.
create table public.merge_bot_operator_stops (
  id uuid primary key default gen_random_uuid(),
  repo text not null check (repo <> '' and repo = lower(repo)),
  stopped_by jsonb not null,
  reason text not null check (reason <> ''),
  stopped_at timestamptz not null,
  cleared_by jsonb,
  cleared_at timestamptz,
  cleared_reason text check (cleared_reason <> ''),
  last_change bigint not null check (last_change > 0),
  removed_unanswered bigint not null default 0 check (removed_unanswered >= 0),
  removed_gone bigint not null default 0 check (removed_gone >= 0),
  removed_at timestamptz,
  check ((cleared_by is null) = (cleared_at is null) and (cleared_at is null) = (cleared_reason is null)),
  check ((removed_at is null) = (removed_unanswered = 0 and removed_gone = 0))
);
create unique index merge_bot_operator_stops_standing on public.merge_bot_operator_stops (repo) where cleared_at is null;
create unique index merge_bot_operator_stops_last_change on public.merge_bot_operator_stops (repo, last_change);
create index merge_bot_operator_stops_newest on public.merge_bot_operator_stops (repo, stopped_at desc);

create table public.merge_bot_operator_stop_fences (
  repo text primary key check (repo <> '' and repo = lower(repo)),
  changes bigint not null default 0 check (changes >= 0),
  discarded_sends bigint not null default 0 check (discarded_sends >= 0)
);

create table public.merge_bot_operator_stop_sends (
  id uuid primary key default gen_random_uuid(),
  repo text not null check (repo <> '' and repo = lower(repo)),
  instance uuid not null,
  unanswered boolean not null default false
);
create index merge_bot_operator_stop_sends_repo on public.merge_bot_operator_stop_sends (repo);

create table public.server_process_merge_bot_stop_protocols (
  instance uuid primary key,
  -- squawk-ignore prefer-bigint-over-int
  stop_protocol integer not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, repo, stopped_by, reason, stopped_at, cleared_by, cleared_at, cleared_reason, last_change,
      removed_unanswered, removed_gone, removed_at)
      on public.merge_bot_operator_stops to dispatch_reader;
    grant select (repo, changes, discarded_sends) on public.merge_bot_operator_stop_fences to dispatch_reader;
    grant select (id, repo, instance, unanswered) on public.merge_bot_operator_stop_sends to dispatch_reader;
    grant select (instance, stop_protocol) on public.server_process_merge_bot_stop_protocols to dispatch_reader;
  end if;
end
$$;
