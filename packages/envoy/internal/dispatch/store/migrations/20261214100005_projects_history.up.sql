-- 20261214100005_projects_history.up.sql
--
-- The typed history of the projects shadow: one row for each event that asof's projectsShadow
-- reads, which it reads in place of the events' payloads. Migration 20261214100105's trigger on
-- events writes the row of each event appended from its commit on, in the event's own transaction,
-- and the background fill, store.RunHistoryFills, writes the rows of the events stored before it,
-- with its progress row in 20261218191514.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is a column of its own because the shadow
--       answers it (last_seq) and orders a project's settings by it.
--   project_key  the event's owner where the event is one of a project's own sequence.
--   numbered_project_key  an issue.created's payload project: the project whose next_number the
--       create numbered the issue from, whichever issue owns the event.
--   assignee  a settings.project_default_assignee.updated's assignee.
--   gated_steps, default_repo, proven_sessions  a project.created's or project.updated's gated
--       steps (empty where the payload holds no array), default_repo and proven_sessions (null
--       where the payload's is no boolean, so no payload makes the trigger or the fill raise).
-- Each typed column is null on an event of any other type.
--
-- The indexes serve the shadow's reads: the issues numbered in a project after the cut, the
-- newest event of a project at the cut (last_seq), and its newest setting at the cut and any after
-- it, as events_project_setting served them on events.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100105's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.projects_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    project_key text,
    numbered_project_key text,
    assignee text,
    gated_steps text[],
    default_repo text,
    proven_sessions boolean,
    constraint projects_history_event_id_key unique (event_id)
);

create index projects_history_numbered on public.projects_history (numbered_project_key, created_at)
    where numbered_project_key is not null;

create index projects_history_project_seq on public.projects_history (project_key, event_seq) include (created_at)
    where project_key is not null;

create index projects_history_setting on public.projects_history (project_key, event_seq) include (created_at)
    where kind in ('project.created', 'project.updated', 'settings.project_default_assignee.updated');
