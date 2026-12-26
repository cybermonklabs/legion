-- 20261214100012_artifacts_history.up.sql
--
-- The typed history of the artifacts shadow: one row for each event that asof's artifactsShadow
-- reads, which it reads in place of the events' payloads. Migration 20261214100112's trigger on
-- events writes the row of each event appended from its commit on, in the event's own transaction,
-- and the background fill, store.RunHistoryFills, writes the rows of the events stored before it,
-- with its progress row in 20261218191521.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is a column of its own because the shadow
--       answers it (last_seq) and orders a document's retirements by it.
--   issue_key, artifact_id  the event's owner as the event names it: a project document's events
--       name the document in artifact_id, an issue's document's events name the issue.
--   document_id  the document the payload names, whatever the event's owner: an artifact.renamed's
--       artifact.id, a document.retired's artifact_id; null for every other type.
--   previous_name  an artifact.renamed's previous_name, the name the rename replaced.
--   role  a document.retired's role, the role the document held when it was retired.
--
-- The indexes serve the shadow's three reads, as the indexes of events served them: the first
-- rename of a document after the cut (events_artifact_renamed), the newest event of a project
-- document at the cut and its first retirement (events_artifact_id_seq_key), and the first
-- retirement of an issue's document on its issue (events_issue_key_seq_key).
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100112's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.artifacts_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text,
    artifact_id uuid,
    document_id uuid,
    previous_name text,
    role text,
    constraint artifacts_history_event_id_key unique (event_id)
);

create index artifacts_history_renamed on public.artifacts_history (document_id, event_id) include (created_at)
    where kind = 'artifact.renamed';

create index artifacts_history_artifact_seq on public.artifacts_history (artifact_id, event_seq) include (created_at)
    where artifact_id is not null;

create index artifacts_history_issue_seq on public.artifacts_history (issue_key, event_seq)
    where issue_key is not null;
