-- 20261214100003_issue_external_links_history.up.sql
--
-- The typed history of the issue_external_links shadow: one row for each whole-issue event
-- (issue.created, issue.updated, issue.closed), which asof's issueExternalLinksShadow reads in
-- place of the events' payloads. Migration 20261214100103's trigger on events writes the row of
-- each event appended from its commit on, in the event's own transaction, and the background fill,
-- store.RunHistoryFills, writes the rows of the events stored before it, with its progress row in
-- 20261218191512.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is a column of its own because the shadow
--       finds an issue's newest whole-issue event by it.
--   issue_key  the issue that owns the event.
--   urls, kinds  the url and the kind of each element of the payload's external_links, in its
--       order, as `->>` reads them: null for an element that is no object or names none. One row of
--       the event stands for every link it names, and the shadow expands the two lists together,
--       leaving out an element with no url and reading an empty kind as url. An event that clears
--       the links holds two empty lists.
--
-- The index serves the shadow's read of the issue's newest whole-issue event at the cut, as
-- events_issue_state served it. It includes the event's id, so the read takes that event's row by
-- the unique key on event_id, an index narrower than this one, as the payload derivation takes the
-- event by events_issue_key_seq_key.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100103's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.issue_external_links_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text not null,
    urls text[] not null,
    kinds text[] not null,
    constraint issue_external_links_history_event_id_key unique (event_id),
    constraint issue_external_links_history_pairs check (cardinality(urls) = cardinality(kinds))
);

create index issue_external_links_history_state on public.issue_external_links_history (issue_key, event_seq desc) include (created_at, event_id)
    where kind in ('issue.created', 'issue.updated', 'issue.closed');
