-- 20261214100004_issue_components_history.up.sql
--
-- The typed history of the issue_components shadow: one row for each whole-issue event
-- (issue.created, issue.updated, issue.closed), which asof's issueComponentsShadow reads in place
-- of the events' payloads. Migration 20261214100104's trigger on events writes the row of each
-- event appended from its commit on, in the event's own transaction, and the background fill,
-- store.RunHistoryFills, writes the rows of the events stored before it, with its progress row in
-- 20261218191513.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is a column of its own because the shadow
--       finds an issue's newest whole-issue event by it.
--   issue_key  the issue that owns the event.
--   mode, reason, inherited_from  the mode, the reason and the inherited_from of the payload's
--       components, the issue's effective attachment, as `->>` reads them: null where components
--       is no object or names none. The shadow holds a row only for an attachment of the issue's
--       own, mode explicit or none with no inherited_from. The attachment's members are not here:
--       no shadow reads issue_component_members, and the component split is left out at a cut.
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
-- 20261214100104's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.issue_components_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text not null,
    mode text,
    reason text,
    inherited_from text,
    constraint issue_components_history_event_id_key unique (event_id)
);

create index issue_components_history_state on public.issue_components_history (issue_key, event_seq desc) include (created_at, event_id)
    where kind in ('issue.created', 'issue.updated', 'issue.closed');
