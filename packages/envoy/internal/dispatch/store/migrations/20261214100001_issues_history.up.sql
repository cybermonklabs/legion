-- 20261214100001_issues_history.up.sql
--
-- The typed history of the issues shadow: one row for each event of an issue, which asof's
-- issuesShadow reads in place of the events' payloads. Migration 20261214100101's trigger on events
-- writes the row of each event appended from its commit on, in the event's own transaction, and the
-- background fill, store.RunHistoryFills, writes the rows of the events stored before it, with its
-- progress row in 20261218191510.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is a column of its own because the shadow
--       orders an issue's events by it and answers it (last_seq).
--   issue_key  the issue that owns the event.
--   title … due_date  the issue's columns as a whole-issue event (issue.created, issue.updated,
--       issue.closed) carries them, each in its column's type and collation on issues; null for
--       every other type, where the payload's value is no value of the column's type, which no
--       build writes and the payload shadow failed to read, and where it is a time or a date that a
--       cast resolves when it runs (now, today, tomorrow, yesterday). labels is the payload's labels
--       as the shadow reads them, an empty list where the payload holds none. updated_at is the
--       payload's own updated_at.
--   claimed_by, claimed_at  the claim's actor and time as a whole-issue event or a claim
--       (issue.claimed, issue.released) carries it; null for every other type, where the event
--       carries no claim, and, for claimed_at, where its time is no timestamptz or one a cast
--       resolves when it runs.
-- Every other event of the issue holds its id, seq, time, type and issue alone: the shadow reads
-- its seq and its time (last_seq, updated_at) and no field of its payload.
--
-- The indexes serve the shadow's reads, as the indexes of events served them: the issue's newest
-- whole-issue event at the cut (events_issue_state), its newest claim (events_issue_claim), and
-- its other events at the cut (events_issue_activity). Each predicate names the shadow's type list
-- in its order, so the planner can prove that the read's condition implies it. The state index
-- includes the event's id, so the read takes the newest state's row by the unique key on event_id,
-- an index narrower than the state index, as the payload derivation takes the event by
-- events_issue_key_seq_key.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100101's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.issues_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text not null,
    title text,
    status text,
    labels text[],
    parent_key text,
    route text,
    updated_at timestamptz,
    closed_at timestamptz,
    rank text collate "C",
    -- issues.priority, which this copies, is smallint.
    -- squawk-ignore prefer-bigint-over-smallint
    priority smallint,
    assignee text,
    claimed_by jsonb,
    claimed_at timestamptz,
    repo text,
    due_date date,
    constraint issues_history_event_id_key unique (event_id)
);

create index issues_history_state on public.issues_history (issue_key, event_seq desc) include (created_at, event_id)
    where kind in ('issue.created', 'issue.updated', 'issue.closed');

create index issues_history_claim on public.issues_history (issue_key, event_seq desc) include (created_at)
    where kind in ('issue.claimed', 'issue.released');

create index issues_history_activity on public.issues_history (issue_key, created_at) include (event_seq)
    where kind not in ('issue.created', 'issue.updated', 'issue.closed');
