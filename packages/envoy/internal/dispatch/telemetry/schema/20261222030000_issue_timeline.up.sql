-- Each issue's timeline of work, and the flow numbers read from it: the life and type of each
-- issue, its stage visits, the waits between them (on a person, on another issue, on a pull
-- request's code owner and merge queue), and the figures by issue type. REFERENCE.md says what
-- each view answers and what each column holds.
--
-- The per-issue views (issue_lives, issue_state_spans, issue_pull_requests, person_waits,
-- stage_visits, issue_intervals, issue_events) are plain views. A reader names the issues it wants
-- in its WHERE, by project and issue key (`WHERE project = 'ACME' AND issue_key = 'ACME-12'`), and
-- ClickHouse moves that filter into each source, which it then reads by its sort key,
-- (project, issue_key, ...). For that, each view combines its sources with UNION ALL and GROUP BY
-- project, issue_key, never with a FULL JOIN or a window function, which no filter passes; a LEFT
-- JOIN only adds a per-project value. A parameterized view analyses its own text again for each
-- read, about 0.8 s for one issue's visits, so the views that hold the rules are plain, and the
-- views of figures over a window (issues_finished, stage_stats, issue_type_summaries) are
-- parameterized views of a few lines over them.
--
-- ClickHouse reads whole granules and whole columns, so a read of a wide table reads far more than
-- the rows it keeps: one issue's rows sit in one or two granules of each part of
-- events.dispatch_events, 8,192 rows or 10 MB of payloads each, about 150,000 rows and 60 MB for
-- one issue on a store of 3 million events; the credit events of an issue's pull requests are spread
-- over the whole project's granules; and a join of an issue's pull requests to GitHub's deliveries
-- reads the key columns of every delivery, a column that grows by about a million rows a week. So
-- the views read narrow tables that ClickHouse fills from each insert, each a column per fact the
-- views read and keyed by what a read names: events.issue_facts (Dispatch's issue events, by
-- issue), events.pull_request_credit_events (the credit events, by pull request) and
-- events.pull_request_deliveries (GitHub's deliveries, one row per pull request). Each fact is
-- computed once, by a column's DEFAULT, from the payload the table is given and does not keep (an
-- EPHEMERAL column); events.pull_request_facts computes GitHub's and keeps nothing (ENGINE = Null).
-- A rule that needs another field comes in a later migration that changes a DEFAULT, and an agent
-- fills the table again; an applied migration's file does not change. This migration fills none of
-- the timeline's tables from rows already stored: one-time data work is an agent's task (REFERENCE.md
-- gives the statements). It copies one table's stored rows, events.project_visibility's into its
-- ranked copy, so that no reader's view of which projects are public changes at the migration.
--
-- A table is read with FINAL where it is read by its sort key, so each event counts once by its
-- owner's id; where a read takes every row of a kind (the credits, the project defaults, a pull
-- request's facts through its credit), it reads without FINAL and keeps one row per id itself, the
-- live row before the history row of the same event (the greatest source_rank).
-- A view that reads time to now reads now64(3, 'UTC') at the query, so an open visit and an open
-- issue age while nothing happens.
--
-- Each view runs as its definer and reads every project's rows: legion_dispatch_reader reads it, as
-- it reads the typed tables. Its twin <view>_public keeps only the rows of projects marked public
-- (events.public_projects), and legion_reader reads that twin alone.
--
-- Every statement can run again over what it made: CREATE ... IF NOT EXISTS, CREATE OR REPLACE
-- VIEW, ALTER ... IF NOT EXISTS, the copy into events.project_visibility_ranked (whose version folds
-- a row copied twice), and a GRANT. So a run that stopped part way runs the whole file again and
-- loses nothing.

-- Dispatch's events from Dispatch's own store, the history load's copy (AT-2, LINUX-2194): the 14
-- columns of events.dispatch_events, keyed by Dispatch's event id. The load writes here and never to
-- the live table, which the bus fills. The narrow tables below take each insert here too, through a
-- history twin of each live materialized view. An event is one event by its id, whatever project or
-- issue its two copies name (an issue can move between its publish and the load), and its live copy
-- wins: source_rank (1 live, 0 history) decides between the two, never the time a row was written.
-- So each twin skips an event the live table already gave its target, and where the live copy
-- arrives after the history copy and names another project or issue, a superseding view writes a
-- deleted row (is_deleted 1, ranked live) over the history row's key, which FINAL then leaves out.
CREATE TABLE IF NOT EXISTS events.dispatch_events_history AS events.dispatch_events
ENGINE = ReplicatedReplacingMergeTree
ORDER BY (event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- The history load's visibility events reach events.project_visibility as the live ones do
-- (events.project_visibility_mv), ranked below them (source_rank 0; a live or snapshot row has 1), so
-- a project made private by an event only the history holds is kept out of every view legion_reader
-- reads, and one made public stays in. The twin skips an event whose live stream row is already in
-- the table, which holds a few rows a project, so the check reads it whole.
ALTER TABLE events.project_visibility ADD COLUMN IF NOT EXISTS source_rank UInt8 DEFAULT 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.project_visibility_history_mv TO events.project_visibility
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    project_key,
    JSONExtractString(payload, 'visibility') AS visibility,
    event_id,
    written_at,
    0 AS source_rank
FROM events.dispatch_events_history
WHERE type IN ('project.created', 'project.access_changed')
    AND project_key != ''
    AND visibility IN ('public', 'private')
    AND event_id NOT IN (SELECT event_id FROM events.project_visibility
        WHERE source_rank = 1 AND is_snapshot = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events_history));

-- events.project_visibility has no version, so where a live and a history row of one key both reach
-- it (two inserts that overlap, which the twin's check cannot see), a merge keeps the later insert,
-- which can be the history row. So each row inserted into it, live, history or snapshot, is copied
-- here with its source_rank as the version: a merge keeps the live row of a key, whatever came
-- later, and two rows of one rank (two boots' snapshots at one event id) keep the later insert, as
-- events.project_visibility does. The copy reads no other table, so no race can skip a row. The
-- table holds a few rows a project.
CREATE TABLE IF NOT EXISTS events.project_visibility_ranked (
    project_key String,
    visibility LowCardinality(String),
    event_id UInt64,
    is_snapshot UInt8,
    written_at DateTime64(3, 'UTC'),
    source_rank UInt8
) ENGINE = ReplicatedReplacingMergeTree(source_rank)
ORDER BY (project_key, event_id, is_snapshot)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.project_visibility_ranked_mv TO events.project_visibility_ranked
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project_key, visibility, event_id, is_snapshot, written_at, source_rank
FROM events.project_visibility;

-- The rows stored before this migration, copied once as they stand (FINAL: of two rows of one key,
-- the later insert, as events.project_visibility keeps it), so events.public_projects keeps every
-- project's stored visibility from the start: until Dispatch's next boot snapshot, and also when a
-- later statement of this migration fails, so that boot stores none and retries every 5 minutes. A
-- row the view above copied meanwhile is a row of one key and one rank, which a merge folds; the
-- statement can run again.
INSERT INTO events.project_visibility_ranked (project_key, visibility, event_id, is_snapshot, written_at, source_rank)
SELECT project_key, visibility, event_id, is_snapshot, written_at, source_rank
FROM events.project_visibility FINAL;

-- The projects marked public, as 20261217065554_events_store's view of this name says, read from the
-- ranked copy: of two rows of one key, FINAL keeps the live one, and each history row of an event
-- that has a live stream row (of another project, too) is left out, before each project's newest
-- row decides. So a history row never outranks the live row of its event, whichever was written
-- later and whether or not a merge ran, and a history-only event still counts. Live rows are all
-- kept, whatever event ids they share.
CREATE OR REPLACE VIEW events.public_projects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project_key
FROM events.project_visibility_ranked FINAL
WHERE source_rank = 1
    OR event_id NOT IN (SELECT event_id FROM events.project_visibility_ranked FINAL WHERE is_snapshot = 0 AND source_rank = 1)
GROUP BY project_key
HAVING argMax(visibility, (event_id, is_snapshot, written_at)) = 'public';

-- The facts of each Dispatch event of an issue that the views below read, one row for each Dispatch
-- event id, filled by its materialized view from each insert into events.dispatch_events, and by its
-- history twin from each insert into events.dispatch_events_history: the
-- event's type, project, issue, actor and time, and a column for each fact of its payload the views
-- read, empty (or NULL, for a time) where the event's type does not carry it:
--   issue.created, issue.updated, issue.closed, issue.claimed, issue.released: whole (true where the
--     event carries the whole issue, which claimed and released do not), title, status, labels,
--     blocked_by, assignee, created_at, closed_at;
--   comment.created and comment.deleted: record_id, the comment's id; comment.created's body, the
--     whole body of a `Stage started:`, `Stage ended:` or `Return <n>:` comment and the first line of
--     any other, at most 200 characters;
--   handoff.recorded: record_id, the hand-off's id, and phase;
--   ask.*: record_id, the ask's id, ask_kind, ask_state (empty where the event carries no state)
--     and asked_of.
-- Its granules are 256 rows, so a read of one issue reads a few kilobytes of each part, and a read
-- of a fact reads that fact's column alone. Its version is (source_rank, is_deleted): 1 for a row
-- from the live table, 0 for one from the history load, so where both hold an event under one key,
-- the live row replaces the history row under FINAL, whichever arrived first; a deleted row
-- (is_deleted 1, written by events.issue_facts_superseded_mv) hides the history row of an event
-- whose live copy names another issue. The projection by_event_id finds an event's rows by its id,
-- for the history twin's check.
CREATE TABLE IF NOT EXISTS events.issue_facts (
    event_id UInt64,
    type LowCardinality(String),
    project LowCardinality(String),
    issue_key String,
    actor_kind LowCardinality(String),
    actor_id String,
    issued_at DateTime64(3, 'UTC'),
    payload String EPHEMERAL,
    whole Bool DEFAULT type IN ('issue.created', 'issue.updated', 'issue.closed') AND JSONHas(payload, 'labels'),
    title String DEFAULT if(whole, JSONExtractString(payload, 'title'), ''),
    status LowCardinality(String) DEFAULT if(type IN ('issue.created', 'issue.updated', 'issue.closed', 'issue.claimed', 'issue.released'),
        JSONExtractString(payload, 'status'), ''),
    labels Array(String) DEFAULT if(whole, JSONExtract(payload, 'labels', 'Array(String)'), []),
    blocked_by Array(String) DEFAULT if(whole, JSONExtract(payload, 'blocked_by', 'Array(String)'), []),
    assignee String DEFAULT if(whole, JSONExtractString(payload, 'assignee'), ''),
    created_at Nullable(DateTime64(3, 'UTC')) DEFAULT if(whole, parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'created_at'), 3, 'UTC'), NULL),
    closed_at Nullable(DateTime64(3, 'UTC')) DEFAULT if(whole, parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'closed_at'), 3, 'UTC'), NULL),
    record_id String DEFAULT multiIf(type = 'handoff.recorded', JSONExtractString(payload, 'handoff_id'),
        type IN ('comment.created', 'comment.deleted') OR startsWith(type, 'ask.'), JSONExtractString(payload, 'id'), ''),
    body String DEFAULT if(type = 'comment.created',
        if(match(JSONExtractString(payload, 'body'), '^(Stage (started|ended): |Return [0-9]+:)'), JSONExtractString(payload, 'body'),
            leftUTF8(splitByChar('\n', JSONExtractString(payload, 'body'))[1], 200)), ''),
    phase LowCardinality(String) DEFAULT if(type = 'handoff.recorded', JSONExtractString(payload, 'phase'), ''),
    ask_kind LowCardinality(String) DEFAULT if(startsWith(type, 'ask.'), JSONExtractString(payload, 'kind'), ''),
    ask_state LowCardinality(String) DEFAULT if(startsWith(type, 'ask.'), JSONExtractString(payload, 'state'), ''),
    asked_of String DEFAULT if(startsWith(type, 'ask.'), JSONExtractString(payload, 'asked_of'), ''),
    written_at DateTime64(3, 'UTC'),
    source_rank UInt8 DEFAULT 1,
    is_deleted UInt8 DEFAULT 0,
    PROJECTION by_event_id (SELECT event_id, source_rank, is_deleted ORDER BY event_id)
) ENGINE = ReplicatedReplacingMergeTree(source_rank, is_deleted)
ORDER BY (project, issue_key, event_id)
SETTINGS index_granularity = 256, deduplicate_merge_projection_mode = 'rebuild',
    fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_facts_mv TO events.issue_facts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
FROM events.dispatch_events
WHERE issue_key != '';

-- The history twin skips an event whose live copy the store holds: a live row of the event in this
-- table, or a live row of it with no issue in events.dispatch_events, which this table does not
-- take (the inner references to events.dispatch_events_history are the inserted block, so the
-- checks read those events' ids alone: through by_event_id here, and through the live table's
-- sort key, which starts (project, issue_key), for its rows of no issue).
CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_facts_history_mv TO events.issue_facts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0 AS source_rank
FROM events.dispatch_events_history
WHERE issue_key != ''
    AND event_id NOT IN (SELECT event_id FROM events.issue_facts
        WHERE source_rank = 1 AND is_deleted = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events_history))
    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events
        WHERE issue_key = '' AND event_id IN (SELECT event_id FROM events.dispatch_events_history));

-- Where a live event arrives after its history copy and does not give the history row's key
-- (another project or issue, or no issue), a deleted row over that key, ranked live, so FINAL leaves
-- the history row out. The history table is keyed by event id, so the lookup reads the inserted
-- events' ids alone (the inner reference to events.dispatch_events is the inserted block).
CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_facts_superseded_mv TO events.issue_facts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT h.event_id AS event_id, h.type AS type, h.project AS project, h.issue_key AS issue_key, h.actor_kind AS actor_kind,
    h.actor_id AS actor_id, h.issued_at AS issued_at, h.payload AS payload, h.written_at AS written_at,
    1 AS source_rank, 1 AS is_deleted
FROM events.dispatch_events AS l
INNER JOIN (
    SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
    FROM events.dispatch_events_history
    WHERE event_id IN (SELECT event_id FROM events.dispatch_events)
) AS h ON h.event_id = l.event_id
WHERE h.issue_key != '' AND NOT (l.issue_key != '' AND l.project = h.project AND l.issue_key = h.issue_key);

-- Each credit of a pull request to an issue (Dispatch's issue.pull_request_attribution_changed,
-- which Dispatch writes on both issues of a move), one row for each event id, filled by its
-- materialized view from each insert into events.dispatch_events, and by its history twin from each
-- insert into events.dispatch_events_history: the pull request's repository in
-- lower case, its number, and the issue it now reaches (to_issue, empty where it reaches none).
-- Keyed by (project, repo, number), so a read of a project's credits reads its credit events alone;
-- its projection by_pull_request keeps them by (repo, number) too, so the insert of a GitHub delivery
-- reads the credit events of the pull requests it names alone (events.timeline_changes_github_mv).
-- Its version is (source_rank, is_deleted), as in events.issue_facts: the live row of an event wins
-- under one key, and events.pull_request_credit_events_superseded_mv hides the history row of an
-- event whose live copy credits another pull request or names another project.
CREATE TABLE IF NOT EXISTS events.pull_request_credit_events (
    project LowCardinality(String),
    event_id UInt64,
    issued_at DateTime64(3, 'UTC'),
    payload String EPHEMERAL,
    repo LowCardinality(String) DEFAULT lower(JSONExtractString(payload, 'repo')),
    number UInt64 DEFAULT JSONExtractUInt(payload, 'number'),
    to_issue String DEFAULT JSONExtractString(payload, 'to'),
    written_at DateTime64(3, 'UTC'),
    source_rank UInt8 DEFAULT 1,
    is_deleted UInt8 DEFAULT 0,
    PROJECTION by_pull_request (SELECT * ORDER BY repo, number)
) ENGINE = ReplicatedReplacingMergeTree(source_rank, is_deleted)
ORDER BY (project, repo, number, event_id)
SETTINGS deduplicate_merge_projection_mode = 'rebuild', fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_credit_events_mv TO events.pull_request_credit_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, event_id, issued_at, payload, written_at
FROM events.dispatch_events
WHERE type = 'issue.pull_request_attribution_changed';

-- A credit event is an issue's event, so the twin finds an event's live copy as the issue facts'
-- twin does: a live row in events.issue_facts, through its projection by_event_id, or a live row of
-- no issue in events.dispatch_events; and skips it.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_credit_events_history_mv TO events.pull_request_credit_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, event_id, issued_at, payload, written_at, 0 AS source_rank
FROM events.dispatch_events_history
WHERE type = 'issue.pull_request_attribution_changed'
    AND event_id NOT IN (SELECT event_id FROM events.issue_facts
        WHERE source_rank = 1 AND is_deleted = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events_history))
    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events
        WHERE issue_key = '' AND event_id IN (SELECT event_id FROM events.dispatch_events_history));

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_credit_events_superseded_mv TO events.pull_request_credit_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT h.project AS project, h.event_id AS event_id, h.issued_at AS issued_at, h.payload AS payload, h.written_at AS written_at,
    1 AS source_rank, 1 AS is_deleted
FROM events.dispatch_events AS l
INNER JOIN (
    SELECT project, event_id, type, issued_at, payload, written_at
    FROM events.dispatch_events_history
    WHERE event_id IN (SELECT event_id FROM events.dispatch_events)
) AS h ON h.event_id = l.event_id
WHERE h.type = 'issue.pull_request_attribution_changed'
    AND NOT (l.type = 'issue.pull_request_attribution_changed' AND l.project = h.project
        AND lower(JSONExtractString(l.payload, 'repo')) = lower(JSONExtractString(h.payload, 'repo'))
        AND JSONExtractUInt(l.payload, 'number') = JSONExtractUInt(h.payload, 'number'));

-- Each change of a project's default assignee (Dispatch's settings.project_default_assignee.updated,
-- a project event, which events.issue_facts does not hold), one row for each event id, filled by its
-- materialized view from each insert into events.dispatch_events, and by its history twin from each
-- insert into events.dispatch_events_history: the new default (assignee, empty
-- where the project has none). A row per change, so events.person_waits reads every project's
-- defaults from a few rows, where a read of events.dispatch_events would read a granule of every
-- project's project events (384,736 rows on the test's store of 3 million events). Its version is
-- (source_rank, is_deleted), as in events.issue_facts, and
-- events.project_default_assignees_superseded_mv hides the history row of an event whose live copy
-- names another project.
CREATE TABLE IF NOT EXISTS events.project_default_assignees (
    project LowCardinality(String),
    event_id UInt64,
    issued_at DateTime64(3, 'UTC'),
    payload String EPHEMERAL,
    assignee String DEFAULT JSONExtractString(payload, 'assignee'),
    written_at DateTime64(3, 'UTC'),
    source_rank UInt8 DEFAULT 1,
    is_deleted UInt8 DEFAULT 0
) ENGINE = ReplicatedReplacingMergeTree(source_rank, is_deleted)
ORDER BY (project, event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.project_default_assignees_mv TO events.project_default_assignees
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, event_id, issued_at, payload, written_at
FROM events.dispatch_events
WHERE issue_key = '' AND type = 'settings.project_default_assignee.updated';

CREATE MATERIALIZED VIEW IF NOT EXISTS events.project_default_assignees_history_mv TO events.project_default_assignees
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, event_id, issued_at, payload, written_at, 0 AS source_rank
FROM events.dispatch_events_history
WHERE issue_key = '' AND type = 'settings.project_default_assignee.updated'
    AND event_id NOT IN (SELECT event_id FROM events.project_default_assignees
        WHERE source_rank = 1 AND is_deleted = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events_history));

CREATE MATERIALIZED VIEW IF NOT EXISTS events.project_default_assignees_superseded_mv TO events.project_default_assignees
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT h.project AS project, h.event_id AS event_id, h.issued_at AS issued_at, h.payload AS payload, h.written_at AS written_at,
    1 AS source_rank, 1 AS is_deleted
FROM events.dispatch_events AS l
INNER JOIN (
    SELECT project, event_id, issue_key, type, issued_at, payload, written_at
    FROM events.dispatch_events_history
    WHERE event_id IN (SELECT event_id FROM events.dispatch_events)
) AS h ON h.event_id = l.event_id
WHERE h.issue_key = '' AND h.type = 'settings.project_default_assignee.updated'
    AND NOT (l.issue_key = '' AND l.type = 'settings.project_default_assignee.updated' AND l.project = h.project);

-- The issue each pull request is credited to: the issue its project's newest credit event names
-- (to_issue), Dispatch's own credit. A pull request the newest event leaves with no issue of the
-- project (none, or one of another project after a move between projects) has no row of that
-- project. Read with no FINAL, which would leave the projection by_pull_request unused: each event's
-- rows are first one row, the live row before the history row (source_rank) and a deleted row
-- before both, and an event whose row is deleted counts for nothing; a copy of a credit event gives
-- the same answer.
CREATE OR REPLACE VIEW events.pull_request_credits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, repo, number, argMax(to_issue, (issued_at, event_id)) AS issue_key
FROM (
    SELECT project, repo, number, event_id,
        argMax(issued_at, (source_rank, is_deleted)) AS issued_at,
        argMax(to_issue, (source_rank, is_deleted)) AS to_issue,
        argMax(is_deleted, (source_rank, is_deleted)) AS deleted
    FROM events.pull_request_credit_events
    GROUP BY project, repo, number, event_id
)
WHERE deleted = 0
GROUP BY project, repo, number
HAVING startsWith(issue_key, concat(toString(project), '-'));

-- GitHub's deliveries that name a pull request, as the views read them, computed and kept nowhere
-- (ENGINE = Null): its materialized view passes each such insert into events.github_deliveries, and
-- events.pull_request_deliveries_mv keeps the result. Its facts, from the payload: event (opened,
-- reviewed, queued, dequeued, merged or closed, '' for any other), detail (a review's state, or
-- GitHub's reason for a queue move), at (a review's submitted_at, a merge's merged_at, else the
-- time it was delivered: GitHub does not move a pull request's updated_at when it enters or leaves
-- the merge queue, delivery/window_facts.go) and state (the payload's state).
CREATE TABLE IF NOT EXISTS events.pull_request_facts (
    fact_key String,
    repository String,
    number UInt64,
    kind LowCardinality(String),
    action LowCardinality(String),
    received_at DateTime64(3, 'UTC'),
    payload String EPHEMERAL,
    event LowCardinality(String) DEFAULT multiIf(
        kind = 'review' AND action = 'submitted', 'reviewed',
        kind = 'pr' AND action IN ('opened', 'reopened'), 'opened',
        kind = 'pr' AND action = 'enqueued', 'queued',
        kind = 'pr' AND action = 'dequeued', 'dequeued',
        kind = 'pr' AND action = 'closed' AND JSONExtractString(payload, 'merged') = 'true', 'merged',
        kind = 'pr' AND action = 'closed', 'closed',
        ''),
    detail String DEFAULT if(kind = 'review', lower(JSONExtractString(payload, 'state')), upper(JSONExtractString(payload, 'reason'))),
    at DateTime64(3, 'UTC') DEFAULT ifNull(multiIf(
        kind = 'review', parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC'),
        event = 'merged', parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC'),
        NULL), received_at),
    state String DEFAULT lower(JSONExtractString(payload, 'state'))
) ENGINE = Null;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_facts_mv TO events.pull_request_facts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT fact_key, repository, number, kind, action, received_at, payload
FROM events.github_deliveries
WHERE number != 0;

-- GitHub's deliveries of each pull request, one row per pull request once merged: each delivery's
-- fact key, kind, action, delivery time and the facts events.pull_request_facts computes, as a set
-- (groupUniqArray), so a copy of a delivery adds nothing. Its rows grow with pull requests, not
-- with deliveries, so a join of an issue's pull requests to it reads a few bytes a pull request.
CREATE TABLE IF NOT EXISTS events.pull_request_deliveries (
    repository LowCardinality(String),
    number UInt64,
    deliveries AggregateFunction(groupUniqArray, Tuple(fact_key String, kind String, action String, received_at DateTime64(3, 'UTC'),
        event String, detail String, at DateTime64(3, 'UTC'), state String))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (repository, number)
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_deliveries_mv TO events.pull_request_deliveries
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, number,
    groupUniqArrayState(CAST((fact_key, kind, action, received_at, event, detail, at, state),
        'Tuple(fact_key String, kind String, action String, received_at DateTime64(3, \'UTC\'), event String, detail String, at DateTime64(3, \'UTC\'), state String)')) AS deliveries
FROM events.pull_request_facts
GROUP BY repository, number;

-- The life of each issue, one row per issue whose events the store holds: its title, its type from
-- its one `type:` label (`unknown` with the reason where it has none or several), when it was
-- filed, each move of its status, its blocked_by set and its assignee with the time of each change,
-- its last move to done while it is done, and its newest event. Every issue.created, issue.updated
-- and issue.closed event carries the whole issue after its write, and issue.claimed and
-- issue.released carry its status, so the history is each value's changes across those events in
-- the order Dispatch wrote them (issued_at, then event_id). A reopen is an issue.updated that moves
-- the status out of done, so a reopened issue keeps each move and has a done_at only while it is
-- done again.
CREATE OR REPLACE VIEW events.issue_lives
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, last_title AS title,
    if(length(type_labels) = 1, substring(type_labels[1], 6), 'unknown') AS issue_type,
    multiIf(empty(type_labels), 'no type: label',
        length(type_labels) > 1, concat('several type: labels: ', arrayStringConcat(type_labels, ', ')),
        '') AS type_reason,
    last_labels AS labels, filed AS filed_at,
    status_to[-1] AS status, status_at, status_to, blocked_at, blocked_by_sets AS blocked_by, assignee_at, assignee_to,
    if(status_to[-1] = 'done', toNullable(status_at[-1]), NULL) AS done_at,
    toUInt16(countEqual(status_to, 'done')) AS done_count,
    last_closed AS closed_at, last_event_at
FROM (
    SELECT project, issue_key,
        argMaxIf(title, (issued_at, event_id), whole) AS last_title,
        argMaxIf(labels, (issued_at, event_id), whole) AS last_labels,
        arrayFilter(label -> startsWith(label, 'type:'), last_labels) AS type_labels,
        ifNull(minIf(created_at, created_at IS NOT NULL), min(issued_at)) AS filed,
        argMaxIf(closed_at, (issued_at, event_id), whole) AS last_closed,
        max(issued_at) AS last_event_at,
        arraySort(x -> (x.1, x.2), groupArrayIf((issued_at, event_id, status), status != '')) AS statuses,
        arrayFilter((x, i) -> i = 1 OR x.3 != statuses[i - 1].3, statuses, arrayEnumerate(statuses)) AS status_moves,
        arrayMap(x -> x.1, status_moves) AS status_at,
        arrayMap(x -> toString(x.3), status_moves) AS status_to,
        arraySort(x -> (x.1, x.2), groupArrayIf((issued_at, event_id, arraySort(blocked_by)), whole)) AS blocks,
        arrayFilter((x, i) -> i = 1 OR x.3 != blocks[i - 1].3, blocks, arrayEnumerate(blocks)) AS block_moves,
        arrayMap(x -> x.1, block_moves) AS blocked_at,
        arrayMap(x -> x.3, block_moves) AS blocked_by_sets,
        arraySort(x -> (x.1, x.2), groupArrayIf((issued_at, event_id, assignee), whole)) AS assignees,
        arrayFilter((x, i) -> i = 1 OR x.3 != assignees[i - 1].3, assignees, arrayEnumerate(assignees)) AS assignee_moves,
        arrayMap(x -> x.1, assignee_moves) AS assignee_at,
        arrayMap(x -> x.3, assignee_moves) AS assignee_to
    FROM events.issue_facts FINAL
    WHERE issue_key != ''
    GROUP BY project, issue_key
    HAVING notEmpty(status_moves)
);

-- Each span of a Legion daemon's state of an issue, from its state lane: the issue's phase with the
-- role that works it, whether it holds a slot, each role's claim state, each design gate's answer,
-- and the kind of a person's wait, one row per value from the change that set it to the next change
-- of the same field (and role, for a claim, and step, for a design gate), or to no end while it
-- stands. A phase's role is the daemon's: admitted's and accepting's the architect, planning's the
-- planner, implementing's and retro's the implementer, testing's the tester, reviewing's the
-- reviewer, merging's the merger, and step's the role its stepRole names. awaiting_person,
-- awaiting_children, verifying, held, done and unrecorded have none. Changes are in the order of
-- their transaction's commit time (at), then of the store and the sequence, which orders the events
-- of one transaction, then of their place in the event.
--
-- The view gathers each issue's changes into one array and works its spans out of it: a window
-- function over the changes would keep a reader's filter on project and issue_key from reaching
-- the table, which a GROUP BY on them lets through. The tuples hold, by position:
--   change  (at, store, sequence, place, field, role, step, new value as JSON, new value as text)
--   start   (field, role, step, value, at, the role the span's end is matched by, order key)
CREATE OR REPLACE VIEW events.issue_state_spans
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.1 AS field, s.2 AS role, s.3 AS step, s.4 AS value, s.5 AS started_at, s.6 AS ended_at
FROM (
    SELECT project, issue_key,
        arrayMap((x, i) -> (x.1, x.2, x.3, x.4, x.5,
                if(arrayExists((y, j) -> j > i AND y.1 = x.1 AND y.6 = x.6 AND y.3 = x.3, starts, arrayEnumerate(starts)),
                    toNullable(arrayFirst((y, j) -> j > i AND y.1 = x.1 AND y.6 = x.6 AND y.3 = x.3, starts, arrayEnumerate(starts)).5),
                    NULL)),
            starts, arrayEnumerate(starts)) AS spans
    FROM (
        SELECT project, issue_key,
            arraySort(x -> x.7, arrayConcat(
                arrayMap(k -> ('phase',
                        multiIf(phases[k].1 = 'step', phases[k].2, phases[k].1 IN ('admitted', 'accepting'), 'architect',
                            phases[k].1 = 'planning', 'planner', phases[k].1 IN ('implementing', 'retro'), 'implementer',
                            phases[k].1 = 'testing', 'tester', phases[k].1 = 'reviewing', 'reviewer', phases[k].1 = 'merging', 'merger', ''),
                        '', if(phases[k].1 = '', 'none', phases[k].1), moves[k].1, '', (moves[k].1, moves[k].2, moves[k].3, moves[k].4)),
                    arrayFilter(k -> k = 1 OR phases[k] != phases[k - 1], arrayEnumerate(moves))),
                arrayMap(c -> ('slot', '', '', if(c.8 = 'null', 'none', 'held'), c.1, '', (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'slot', changes)),
                arrayMap(c -> ('claim', c.6, '', if(c.9 = '', 'none', c.9), c.1, c.6, (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'claim', changes)),
                arrayMap(c -> ('designGate', '', c.7, if(c.9 = '', 'none', c.9), c.1, '', (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'designGate', changes)),
                arrayMap(c -> ('waitingOn', '', '', if(c.8 = 'null', 'none', JSONExtractString(c.8, 'kind')), c.1, '', (c.1, c.2, c.3, c.4)),
                    arrayFilter(c -> c.5 = 'waitingOn', changes)))) AS starts
        FROM (
            SELECT project, issue_key, changes, moves,
                -- The phase and its step's role after each phase or stepRole change.
                arrayMap(k -> (arrayLast(c -> c.5 = 'phase', arraySlice(moves, 1, k)).9,
                        if(arrayLast(c -> c.5 = 'phase', arraySlice(moves, 1, k)).9 = 'step',
                            arrayLast(c -> c.5 = 'stepRole', arraySlice(moves, 1, k)).9, '')),
                    arrayEnumerate(moves)) AS phases
            FROM (
                SELECT project, issue_key,
                    arraySort(c -> (c.1, c.2, c.3, c.4), groupArray(CAST((at, state_id, seq, place, field, role, step, new_raw, new_text)
                        AS Tuple(DateTime64(3, 'UTC'), String, UInt64, UInt32, String, String, String, String, String)))) AS changes,
                    arrayFilter(c -> c.5 IN ('phase', 'stepRole'), changes) AS moves
                FROM (
                    SELECT project, issue_key, at, state_id, seq, place,
                        JSONExtractString(change, 'field') AS field,
                        JSONExtractString(change, 'role') AS role,
                        JSONExtractString(change, 'step') AS step,
                        JSONExtractRaw(change, 'new') AS new_raw,
                        if(JSONType(change, 'new') = 'String', JSONExtractString(change, 'new'), '') AS new_text
                    FROM events.legion_state_events FINAL
                    ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change, arrayEnumerate(JSONExtractArrayRaw(event, 'changes')) AS place
                    WHERE kind = 'change' AND issue_key != ''
                )
                GROUP BY project, issue_key
            )
        )
    )
)
ARRAY JOIN spans AS s
WHERE s.4 != 'none' AND (s.6 IS NULL OR s.6 > s.5);

-- Each pull request credited to an issue (events.pull_request_credits), with its waits that no
-- agent controls. Its events are GitHub's deliveries of it (events.pull_request_facts): its
-- opening, each submitted review with its state, each entry into the merge queue (enqueued) and
-- exit (dequeued), and its close. A review is dated by its submitted_at, a merge by its merged_at,
-- and every other delivery by the time it was delivered, the earliest of its copies: GitHub leaves
-- the pull request's updated_at as it is when it enters or leaves the queue (delivery/window_facts.go
-- says the same of Dispatch's own reading), so updated_at would date a queue move at the last edit.
-- The code owner's wait runs from the last review before the approval that let it into the queue
-- (a review that neither approves nor is dismissed or pending: a reviewer agent posts its review as
-- commented) to that approval, and the queue's wait from the last entry before the merge to the
-- merge. While either still runs, its start is in awaiting_approval_since or in_queue_since. A
-- dequeued delivery with GitHub's reason MERGE, or delivered within a second before the merge, is
-- the merge leaving the queue, not a removal. queue_stays holds every stay in the queue, from an
-- entry to the next exit or merge, or to no end while it stays.
CREATE OR REPLACE VIEW events.issue_pull_requests
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number,
    if(oi > 0, toNullable(ev[oi].1), NULL) AS opened_at,
    if(ri > 0, toNullable(ev[ri].1), NULL) AS reviewed_at,
    if(ai > 0, toNullable(ev[ai].1), NULL) AS approved_at,
    if(qi > 0, toNullable(ev[qi].1), NULL) AS queued_at,
    if(mi > 0, toNullable(ev[mi].1), NULL) AS merged_at,
    if(ci > 0, toNullable(ev[ci].1), NULL) AS closed_at,
    if(ri > 0 AND ai > 0, dateDiff('millisecond', ev[ri].1, ev[ai].1) / 1000, NULL) AS code_owner_wait_s,
    if(qi > 0 AND mi > 0, dateDiff('millisecond', ev[qi].1, ev[mi].1) / 1000, NULL) AS queue_wait_s,
    if(ri > 0 AND ai = 0 AND mi = 0 AND ci = 0, toNullable(ev[ri].1), NULL) AS awaiting_approval_since,
    if(notEmpty(stays) AND stays[-1].2 IS NULL AND mi = 0 AND ci = 0, toNullable(stays[-1].1), NULL) AS in_queue_since,
    removals AS queue_removals,
    stays AS queue_stays
FROM (
    SELECT c.project AS project, c.issue_key AS issue_key, toString(d.repository) AS repo, d.number AS number,
        -- Each delivery once, at its earliest copy (a copy can carry another delivery time), and
        -- of those, the ones the rules read.
        arraySort(x -> (x.fact_key, x.at), groupUniqArrayMerge(d.deliveries)) AS copies,
        arrayFilter((x, i) -> x.event != '' AND (i = 1 OR x.fact_key != copies[i - 1].fact_key), copies, arrayEnumerate(copies)) AS kept,
        arraySort(x -> (x.1, x.2 != 'queued'), arrayMap(x -> (x.at, x.event, x.detail), kept)) AS ev,
        arrayFirstIndex(x -> x.2 = 'opened', ev) AS oi,
        arrayFirstIndex(x -> x.2 = 'merged', ev) AS mi,
        arrayFirstIndex(x -> x.2 = 'closed' AND mi = 0, ev) AS ci,
        toUInt32(length(arrayFilter(x -> x.2 = 'dequeued' AND x.3 != 'MERGE'
            AND NOT (mi > 0 AND x.1 <= ev[mi].1 AND dateDiff('millisecond', x.1, ev[mi].1) <= 1000), ev))) AS removals,
        arrayLastIndex(x -> x.2 = 'queued' AND (mi = 0 OR x.1 <= ev[mi].1), ev) AS qi,
        arrayLastIndex(x -> x.2 = 'reviewed' AND x.3 = 'approved' AND (qi = 0 OR x.1 <= ev[qi].1)
            AND (mi = 0 OR x.1 <= ev[mi].1), ev) AS ai,
        arrayLastIndex(x -> x.2 = 'reviewed' AND x.3 NOT IN ('approved', 'dismissed', 'pending')
            AND (ai = 0 OR x.1 <= ev[ai].1) AND (mi = 0 OR x.1 <= ev[mi].1), ev) AS ri,
        arrayMap(i -> (ev[i].1, if(arrayFirstIndex((y, j) -> j > i AND y.2 IN ('dequeued', 'merged', 'closed'), ev, arrayEnumerate(ev)) = 0,
                CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                toNullable(ev[arrayFirstIndex((y, j) -> j > i AND y.2 IN ('dequeued', 'merged', 'closed'), ev, arrayEnumerate(ev))].1))),
            arrayFilter(i -> ev[i].2 = 'queued', arrayEnumerate(ev))) AS stays
    FROM events.pull_request_deliveries AS d
    INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number
    GROUP BY project, issue_key, repo, number
    HAVING notEmpty(ev)
);

-- Each stretch of time an open ask of an issue waited on one person, a question or an approval
-- request alike. An ask is open from the event that leaves its state open (ask.opened, or a later
-- event that opens it again) to the next of its events whose state is not open (answered or
-- resolved), or to no end while it stays open. Every ask.* event carries the ask after its write,
-- with its explicit recipient, asked_of, empty where none is named. The person it waits on is that
-- recipient while one is named, else the issue's assignee at that moment, else the project's
-- default assignee at that moment (settings.project_default_assignee.updated), else `unknown`:
-- Dispatch resolves the person by the same three steps as each ask is read, and the events carry
-- each step's history, so each stretch is cut at every change of the recipient, of the assignee
-- while no recipient is named, and of the default while neither is. The project's defaults are
-- project events, which events.issue_facts does not hold: the view reads them from
-- events.project_default_assignees, one row per event id, every project's (a row per change), and
-- joins them to each issue of the project (a LEFT JOIN of a per-project array).
CREATE OR REPLACE VIEW events.person_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, ask_id, ask_kind, people[firsts[k]] AS person,
    cuts[firsts[k]] AS from_at,
    if(k < length(firsts), toNullable(cuts[firsts[k + 1]]), to_at) AS to_at,
    dateDiff('millisecond', cuts[firsts[k]], ifNull(to_at, as_of)) / 60000 AS minutes,
    to_at IS NULL AS open
FROM (
    SELECT project, issue_key, ask_id, ask_kind, to_at, cuts, people,
        arrayFilter(i -> i = 1 OR people[i] != people[i - 1], arrayEnumerate(cuts)) AS firsts
    FROM (
        SELECT project, issue_key, ask_id, ask_kind, to_at,
            arraySort(arrayDistinct(arrayConcat([from_at],
                arrayFilter(t -> t > from_at AND t < ifNull(to_at, as_of),
                    arrayConcat(arrayMap(x -> x.1, ev), arrayMap(x -> x.1, assignees), arrayMap(x -> x.1, defaults)))))) AS cuts,
            arrayMap(c -> multiIf(
                ev[arrayLastIndex(x -> x.1 <= c, ev)].4 != '', ev[arrayLastIndex(x -> x.1 <= c, ev)].4,
                arrayLastIndex(x -> x.1 <= c, assignees) > 0 AND assignees[arrayLastIndex(x -> x.1 <= c, assignees)].3 != '',
                    assignees[arrayLastIndex(x -> x.1 <= c, assignees)].3,
                arrayLastIndex(x -> x.1 <= c, defaults) > 0 AND defaults[arrayLastIndex(x -> x.1 <= c, defaults)].2 != '',
                    defaults[arrayLastIndex(x -> x.1 <= c, defaults)].2,
                'unknown'), cuts) AS people
        FROM (
            SELECT project, issue_key, ask_id, ask_kind, ev, assignees, defaults,
                arrayJoin(arrayFilter(i -> ev[i].3 = 'open' AND (i = 1 OR ev[i - 1].3 != 'open'), arrayEnumerate(ev))) AS opened,
                ev[opened].1 AS from_at,
                if(arrayFirstIndex((x, j) -> j > opened AND x.3 != 'open', ev, arrayEnumerate(ev)) = 0, NULL,
                    toNullable(ev[arrayFirstIndex((x, j) -> j > opened AND x.3 != 'open', ev, arrayEnumerate(ev))].1)) AS to_at
            FROM (
                SELECT i.project AS project, i.issue_key AS issue_key, i.assignees AS assignees, ifNull(d.defaults, []) AS defaults,
                    a.1 AS ask_id,
                    arrayFilter(x -> x.1 = a.1, i.asks)[-1].2 AS ask_kind,
                    arraySort(x -> (x.1, x.2), arrayMap(x -> (x.3, x.4, x.5, x.6), arrayFilter(x -> x.1 = a.1, i.asks))) AS ev
                FROM (
                    SELECT project, issue_key, groupArrayArray(asks) AS asks, arraySort(x -> (x.1, x.2), groupArrayArray(assignees)) AS assignees
                    FROM (
                        SELECT project, issue_key,
                            groupArray(CAST((record_id, toString(ask_kind), issued_at, event_id, toString(ask_state), asked_of)
                                AS Tuple(String, String, DateTime64(3, 'UTC'), UInt64, String, String))) AS asks,
                            CAST([] AS Array(Tuple(DateTime64(3, 'UTC'), UInt64, String))) AS assignees
                        FROM events.issue_facts FINAL
                        WHERE issue_key != '' AND startsWith(type, 'ask.') AND ask_state != '' AND record_id != ''
                        GROUP BY project, issue_key
                        UNION ALL
                        SELECT project, issue_key,
                            CAST([] AS Array(Tuple(String, String, DateTime64(3, 'UTC'), UInt64, String, String))),
                            groupArray(CAST((issued_at, event_id, assignee)
                                AS Tuple(DateTime64(3, 'UTC'), UInt64, String)))
                        FROM events.issue_facts FINAL
                        WHERE issue_key != '' AND whole
                        GROUP BY project, issue_key
                    )
                    GROUP BY project, issue_key
                ) AS i
                ARRAY JOIN arrayDistinct(arrayMap(x -> tuple(x.1), i.asks)) AS a
                LEFT JOIN (
                    SELECT project, arraySort(x -> x.1, groupArray((at, assignee))) AS defaults
                    FROM (
                        SELECT project, event_id, argMax(issued_at, (source_rank, is_deleted)) AS at,
                            argMax(assignee, (source_rank, is_deleted)) AS assignee, argMax(is_deleted, (source_rank, is_deleted)) AS deleted
                        FROM events.project_default_assignees
                        GROUP BY project, event_id
                    )
                    WHERE deleted = 0
                    GROUP BY project
                ) AS d ON d.project = i.project
            )
        )
    )
)
ARRAY JOIN arrayEnumerate(firsts) AS k;

-- Each stage visit of each issue, whoever launched it: one visit of one stage, from the issue's own
-- records, never from a transcript. Four kinds of record start a visit:
--   - a `Stage started: <stage> <launch>` comment, with its `Session:` and `Model:` lines, which the
--     first `Stage ended: <launch>, exit <code>` comment of the same launch ends (a later re-post
--     of it ends nothing), start_record stage_started;
--   - a Legion step run (step.recorded: the newest write of each record), from its start to its
--     end, a merge run being a visit of the merger and a retro run no visit, start_record step;
--   - a Legion phase (events.issue_state_spans) that a role works, from the moment it first holds a
--     slot in the phase (its entry, for an issue the state lane gives no slot of) to the next phase,
--     where no step record of the issue defines its steps: an issue with step records takes only its
--     admitted phase, the architect's design, from the phases, start_record phase;
--   - a worker's hand-off (handoff.recorded) that joins none of the visits above, below.
-- A hand-off joins the visit of its stage that runs when it is made, the newest such: one that has
-- started and that no record of its own has ended yet, of the hand-off's session where both name
-- one (a hand-off the daemon writes as itself names none). A visit ends at the last of the records
-- that end it, its own end or a hand-off that joined it, and stays open while none has. A hand-off
-- that joins no visit is a visit of its own, which it ends: a worker's later hand-off of the same
-- session is that worker resumed for a later visit. Such a visit starts at the evidence that starts
-- it: the session's first visit on the issue at the session's launch (the worker lane's launch),
-- else at the session's first record on the issue before the hand-off (start_record launch or
-- first_record), and a later visit at the session's first prompt that was not refused after its
-- previous visit ended (start_record prompt). With none, its start is missing (start_record
-- missing), and so are its length and its working time, never zero. A hand-off event names no wait
-- (its body, which may, is not on the bus), so every hand-off ends the visit it joins or makes.
-- A `Return <n>: <row>` comment ends no visit: it names the record of the visit it sends back
-- (`Record:`, a Stage ended comment or a hand-off by its id), else the newest visit ended before
-- it. A Legion step run that failed or stopped with a returned_to sends its visit back with the row
-- `step`, and a phase visit followed by an earlier phase of the daemon's order (planning,
-- implementing, testing, reviewing, accepting, retro, merging) with the row `phase`.
-- For a Legion-run visit, the role's claim states on the state lane split its time: working (a
-- turn or a compaction in flight), idle (registered, ready or idle: alive between turns) and
-- starting (queued, launch_uncertain, launching or shim_connected), and working_source is claim. A
-- visit no claim state reaches (a farm-run visit) has none of the three: working_source none, and
-- the three read NULL. A deployment that keeps transcripts joins its own per-session states on
-- `sessions`, within started_at and ended_at.
--
-- The view works each issue's visits out of its records in one pass, as arrays of named tuples,
-- each type written once in the WITH: ClickHouse plans a common table expression again at each
-- place that names it, and the rule written as joins of named subqueries took over 300 MiB to plan
-- for one issue of 71 events. A start_row is a visit as the record that starts it gives it, with
-- its own end; a visit_row is the visit with the hand-offs that joined it.
CREATE OR REPLACE VIEW events.stage_visits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64(0, 3, 'UTC') AS no_time,
    'Tuple(at DateTime64(3, \'UTC\'), id String, kind String, stage String, launch String, session String, model String, exit String, ret_number UInt16, ret_row String, record_comment String, record_handoff String, ret_reason String)' AS comment_row,
    'Tuple(at DateTime64(3, \'UTC\'), id String, phase String, stage String, session String)' AS handoff_row,
    'Tuple(id String, stage String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), session String, model String, attempt Nullable(UInt8), result String, returned_to Nullable(Int64))' AS step_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), phase String, role String)' AS phase_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS slot_row,
    'Tuple(role String, state String, started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS claim_row,
    'Tuple(session String, at DateTime64(3, \'UTC\'), model String)' AS launch_row,
    'Tuple(session String, at DateTime64(3, \'UTC\'))' AS session_at_row,
    'Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, \'UTC\')), own_end Nullable(DateTime64(3, \'UTC\')), own_end_record String, session String, model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64))' AS start_row,
    'Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), end_record String, session String, sessions Array(String), model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64), handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, \'UTC\')), handoff_ids Array(String))' AS visit_row,
    'Tuple(marked Bool, ret_number UInt16, ret_row String, ret_reason String, ret_at Nullable(DateTime64(3, \'UTC\')))' AS return_mark
SELECT * EXCEPT (claimed) FROM (
SELECT project, issue_key, issue_type, issue_done,
    v.stage AS stage, toUInt16(numbers[i]) AS visit, v.vid AS vid,
    v.started_at AS started_at, v.start_record AS start_record, v.ended_at AS ended_at, v.end_record AS end_record,
    v.ended_at IS NULL AS open,
    if(v.ended_at IS NULL OR v.started_at IS NULL, NULL, dateDiff('millisecond', v.started_at, v.ended_at) / 60000) AS minutes,
    if(v.ended_at IS NULL AND v.started_at IS NOT NULL, dateDiff('millisecond', v.started_at, as_of) / 60000, NULL) AS age_minutes,
    v.session AS session, v.sessions AS sessions, v.model AS model, v.attempt AS attempt, v.slug AS slug, v.exit_code AS exit_code,
    v.step_id AS step_id, v.result AS result, v.returned_to AS returned_to,
    v.handoff_id AS handoff_id, v.handoff_phase AS handoff_phase, v.handoff_at AS handoff_at,
    multiIf(r.marked, r.ret_row,
        v.result IN ('failed', 'stopped') AND v.returned_to IS NOT NULL, 'step',
        rank > 0 AND next_rank BETWEEN 1 AND rank - 1, 'phase',
        '') AS return_row,
    if(r.marked, toNullable(r.ret_number), NULL) AS return_number,
    r.ret_reason AS return_reason,
    r.ret_at AS return_at,
    if(return_row = '', '', next_stage) AS returned_to_stage,
    -- A visit's working time comes from the role's claim states where one of them overlaps it.
    if(v.started_at IS NULL OR NOT arrayExists(c -> c.role = v.stage
        AND c.started_at < ifNull(v.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(v.started_at), claims), 'none', 'claim') AS working_source,
    -- The minutes of the visit each of the role's claim states held, by state.
    arrayMap(states -> arraySum(arrayMap(c -> if(c.role = v.stage AND has(states, c.state)
            AND c.started_at < ifNull(v.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(v.started_at),
            dateDiff('millisecond', greatest(c.started_at, assumeNotNull(v.started_at)), least(ifNull(c.ended_at, as_of), ifNull(v.ended_at, as_of))), 0),
        claims)) / 60000,
        [['working'], ['registered', 'ready', 'idle'], ['queued', 'launch_uncertain', 'launching', 'shim_connected']]) AS claimed,
    if(working_source = 'none', NULL, toNullable(claimed[1])) AS working_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[2])) AS idle_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[3])) AS starting_minutes
FROM (
    SELECT project, issue_key, issue_type, issue_done, claims, visits,
        arrayMap((x, k) -> countEqual(arrayMap(y -> y.stage, arraySlice(visits, 1, k)), x.stage), visits, arrayEnumerate(visits)) AS numbers,
        -- The next visit's stage, '' after the last visit; each visit's place in the daemon's phase
        -- order where a phase starts it (planning 1 to merging 7, else 0), and the next visit's.
        arrayMap(k -> if(k < length(visits), visits[k + 1].stage, ''), arrayEnumerate(visits)) AS next_stages,
        arrayMap(y -> if(y.start_record = 'phase', indexOf(['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'],
            splitByChar('/', y.vid)[2]), 0), visits) AS ranks,
        arrayMap(k -> if(k < length(ranks), ranks[k + 1], 0), arrayEnumerate(ranks)) AS next_ranks,
        arrayFilter(c -> c.kind = 'return', comment_list) AS returns,
        -- The visit each return marks: the one whose record its Record line names, else the newest
        -- visit ended before it; 0 for none.
        arrayMap(x -> arrayFirstIndex(y -> (x.record_comment != '' AND has(y.comment_ids, x.record_comment))
            OR (x.record_handoff != '' AND has(y.handoff_ids, x.record_handoff)), visits), returns) AS named,
        arrayMap(x -> arrayMax(arrayConcat([no_time], arrayFilter(e -> e <= x.at, arrayMap(y -> ifNull(y.ended_at, no_time), visits)))), returns) AS last_ends,
        arrayMap((n, e) -> if(n > 0, n, if(e = no_time, 0, indexOf(arrayMap(y -> ifNull(y.ended_at, no_time), visits), e))), named, last_ends) AS return_targets,
        arrayMap(k -> if(has(return_targets, k),
                CAST((true, returns[indexOf(return_targets, k)].ret_number, returns[indexOf(return_targets, k)].ret_row,
                    returns[indexOf(return_targets, k)].ret_reason, returns[indexOf(return_targets, k)].at), return_mark),
                CAST((false, 0, '', '', NULL), return_mark)),
            arrayEnumerate(visits)) AS visit_returns
    FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
            arraySort(x -> (ifNull(x.started_at, x.ended_at), x.vid), arrayConcat(record_rows, loose_rows)) AS visits
        FROM (
            SELECT project, issue_key, issue_type, issue_done, claims, comment_list, record_list, handoffs, matches, launches, prompts, records,
                arrayMap(k -> arrayFilter((h, m) -> m = k, handoffs, matches), arrayEnumerate(record_list)) AS joined,
                arrayMap(j -> arrayMax(arrayConcat([no_time], arrayMap(h -> h.at, j))), joined) AS joined_ends,
                -- A visit ends at the last of its own end and the hand-offs that joined it.
                arrayMap((x, j, je) -> CAST((x.vid, x.stage, x.start_record, x.started_at,
                        if(je = no_time OR (x.own_end IS NOT NULL AND x.own_end >= je), x.own_end, toNullable(je)),
                        if(je = no_time OR (x.own_end IS NOT NULL AND x.own_end >= je), x.own_end_record, 'handoff'),
                        x.session, arrayDistinct(arrayFilter(s -> s != '', arrayConcat([x.session], arrayMap(h -> h.session, j)))),
                        x.model, x.attempt, x.slug, x.exit_code, x.comment_ids, x.step_id, x.result, x.returned_to,
                        if(empty(j), '', j[-1].id), if(empty(j), '', j[-1].phase), if(empty(j), NULL, toNullable(j[-1].at)), arrayMap(h -> h.id, j)),
                    visit_row),
                    record_list, joined, joined_ends) AS record_rows,
                arrayFilter((h, m) -> m = 0, handoffs, matches) AS loose,
                arrayConcat(
                    arrayMap(x -> CAST((x.session, assumeNotNull(x.ended_at)), session_at_row), arrayFilter(x -> x.session != '' AND x.ended_at IS NOT NULL, record_rows)),
                    arrayMap(x -> CAST((x.session, x.at), session_at_row), arrayFilter(x -> x.session != '', loose))) AS session_ends,
                arrayMap(h -> arrayMax(arrayConcat([no_time], arrayMap(e -> e.at, arrayFilter(e -> e.session = h.session AND e.at < h.at, session_ends)))),
                    loose) AS previous_ends,
                arrayMap(h -> arrayFirst(l -> l.session = h.session AND l.at <= h.at, launches), loose) AS launch_of,
                arrayMap(h -> arrayFirst(r -> r.session = h.session AND r.at < h.at, records), loose) AS record_of,
                arrayMap((h, pe) -> arrayFirst(p -> p.session = h.session AND p.at > pe AND p.at <= h.at, prompts), loose, previous_ends) AS prompt_of,
                -- A hand-off that joined no visit is a visit of its own, which it ends.
                arrayMap((h, pe, l, r, p) -> CAST((concat('handoff/', h.id), h.stage,
                        multiIf(h.session = '', 'missing', pe = no_time AND l.session != '', 'launch', pe = no_time AND r.session != '', 'first_record',
                            pe != no_time AND p.session != '', 'prompt', 'missing'),
                        multiIf(h.session = '', NULL, pe = no_time AND l.session != '', toNullable(l.at), pe = no_time AND r.session != '', toNullable(r.at),
                            pe != no_time AND p.session != '', toNullable(p.at), NULL),
                        toNullable(h.at), 'handoff', h.session, arrayFilter(s -> s != '', [h.session]),
                        arrayFirst(x -> x.session = h.session, launches).model, NULL, '', NULL, [], '', '', NULL, h.id, h.phase, toNullable(h.at), [h.id]),
                    visit_row),
                    loose, previous_ends, launch_of, record_of, prompt_of) AS loose_rows
            FROM (
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records,
                    arrayFilter(c -> c.kind = 'start', comment_list) AS starts,
                    arrayMap(s -> arrayFirst(e -> e.kind = 'end' AND e.launch = s.launch AND e.at >= s.at, comment_list), starts) AS start_ends,
                    arraySort(x -> (x.started_at, x.vid), arrayConcat(
                        arrayMap((s, e) -> CAST((concat('comment/', s.id), s.stage, 'stage_started', s.at,
                                if(e.id = '', NULL, toNullable(e.at)), if(e.id = '', '', 'stage_ended'),
                                s.session, s.model, toUInt8OrNull(extract(s.launch, '-r([0-9]+)$')), s.launch, toInt32OrNull(e.exit),
                                arrayFilter(c -> c != '', [s.id, e.id]), '', '', NULL),
                            start_row),
                            starts, start_ends),
                        arrayMap(s -> CAST((concat('step/', s.id), s.stage, 'step', s.started_at, s.ended_at, if(s.ended_at IS NULL, '', 'step'),
                                s.session, s.model, s.attempt, '', NULL, [], s.id, s.result, s.returned_to),
                            start_row),
                            steps),
                        -- A phase's visit starts when the issue first holds a slot in it.
                        arrayMap(p -> CAST((concat('phase/', p.phase, '/', toString(p.started_at)), p.role, 'phase',
                                if(empty(slots), p.started_at, arrayMin(arrayMap(s -> greatest(s.started_at, p.started_at),
                                    arrayFilter(s -> s.started_at < ifNull(p.ended_at, as_of) AND ifNull(s.ended_at, as_of) > p.started_at, slots)))),
                                p.ended_at, if(p.ended_at IS NULL, '', 'phase'), '', '', NULL, '', NULL, [], '', '', NULL),
                            start_row),
                            arrayFilter(p -> p.role != '' AND p.phase != 'retro' AND (p.phase = 'admitted' OR empty(steps))
                                AND (empty(slots) OR arrayExists(s -> s.started_at < ifNull(p.ended_at, as_of) AND ifNull(s.ended_at, as_of) > p.started_at, slots)),
                                phases)))) AS record_list,
                    -- The visit each hand-off joins: the newest of its stage that has started and no record of
                    -- its own has ended, of its session where both name one; 0 for none.
                    arrayMap(h -> arrayLastIndex(x -> x.stage = h.stage AND x.started_at <= h.at AND (x.own_end IS NULL OR h.at <= x.own_end)
                        AND (x.session = '' OR h.session = '' OR x.session = h.session), record_list), handoffs) AS matches
                FROM (
                    SELECT project, issue_key,
                        arraySort(x -> (x.at, x.id), arrayFilter(c -> NOT has(groupArrayArray(deleted), c.id), groupArrayArray(comments))) AS comment_list,
                        arraySort(x -> (x.at, x.id), groupArrayArray(handoffs)) AS handoffs,
                        groupArrayArray(steps) AS steps,
                        arraySort(x -> x.started_at, groupArrayArray(phases)) AS phases,
                        arraySort(x -> x.started_at, groupArrayArray(slots)) AS slots,
                        groupArrayArray(claims) AS claims,
                        arraySort(x -> x.at, groupArrayArray(launches)) AS launches,
                        arraySort(x -> x.at, groupArrayArray(prompts)) AS prompts,
                        groupArrayArray(records) AS records,
                        max(issue_type) AS issue_type,
                        max(issue_done) AS issue_done
                    FROM (
                        SELECT project, issue_key,
                            groupArrayIf(CAST((issued_at, id,
                                    multiIf(startsWith(head, 'Stage started: '), 'start', startsWith(head, 'Stage ended: '), 'end', 'return'),
                                    extract(head, '^Stage started: (\\S+)'),
                                    if(startsWith(head, 'Stage ended: '), extract(head, '^Stage ended: (.+), exit \\S+$'),
                                        extract(head, '^Stage started: \\S+ (\\S+)')),
                                    extract(body, '(?m)^Session: (\\S+)'), extract(body, '(?m)^Model: (\\S+)'),
                                    extract(head, ', exit (\\S+)$'),
                                    toUInt16OrZero(extract(head, '^Return ([0-9]+):')), trimBoth(extract(head, '^Return [0-9]+:(.*)$')),
                                    extract(body, '(?m)^Record: .*/comment/([0-9a-f-]+)'), extract(body, '(?m)^Record: .*\\(id ([0-9a-f-]+)\\)'),
                                    if(match(head, '^Return [0-9]+:'), trimBoth(arrayStringConcat(arraySlice(splitByString('\n\n', body), 3), '\n\n')), '')),
                                comment_row),
                                type = 'comment.created' AND (startsWith(head, 'Stage started: ') OR startsWith(head, 'Stage ended: ')
                                    OR match(head, '^Return [0-9]+:'))) AS comments,
                            groupArrayIf(id, type = 'comment.deleted') AS deleted,
                            groupArrayIf(CAST((issued_at, handoff_id, phase,
                                    multiIf(phase = 'plan', 'planner', phase = 'implement', 'implementer', phase = 'test', 'tester',
                                        phase = 'review', 'reviewer', phase = 'merge', 'merger', phase),
                                    if(actor_kind = 'session' AND NOT startsWith(actor_id, 'legion-daemon:'), actor_id, '')),
                                handoff_row), type = 'handoff.recorded') AS handoffs,
                            CAST([], concat('Array(', step_row, ')')) AS steps,
                            CAST([], concat('Array(', phase_row, ')')) AS phases,
                            CAST([], concat('Array(', slot_row, ')')) AS slots,
                            CAST([], concat('Array(', claim_row, ')')) AS claims,
                            CAST([], concat('Array(', launch_row, ')')) AS launches,
                            CAST([], concat('Array(', session_at_row, ')')) AS prompts,
                            CAST([], concat('Array(', session_at_row, ')')) AS records,
                            '' AS issue_type,
                            false AS issue_done
                        FROM (
                            SELECT project, issue_key, issued_at, type, actor_kind, actor_id,
                                record_id AS id, body, splitByChar('\n', body)[1] AS head, toString(phase) AS phase, record_id AS handoff_id
                            FROM events.issue_facts FINAL
                            WHERE issue_key != '' AND type IN ('comment.created', 'comment.deleted', 'handoff.recorded')
                        )
                        GROUP BY project, issue_key
                        UNION ALL
                        SELECT project, issue_key, [], [], [],
                            groupArray(CAST((step_id, if(kind = 'merge', 'merger', JSONExtractString(record, 'role')),
                                    parseDateTime64BestEffortOrNull(JSONExtractString(record, 'started_at'), 3, 'UTC'),
                                    parseDateTime64BestEffortOrNull(JSONExtractString(record, 'ended_at'), 3, 'UTC'),
                                    JSONExtractString(record, 'session'), JSONExtractString(record, 'model'),
                                    if(JSONHas(record, 'attempt'), toNullable(toUInt8(JSONExtractInt(record, 'attempt'))), NULL), JSONExtractString(record, 'result'),
                                    if(JSONType(record, 'returned_to') IN ('Int64', 'UInt64', 'Double'), toNullable(JSONExtractInt(record, 'returned_to')), NULL)),
                                step_row)),
                            [], [], [], [], [], [], '', false
                        FROM (
                            SELECT project, issue_key, step_id, record, JSONExtractString(record, 'kind') AS kind
                            FROM (
                                SELECT project, issue_key, JSONExtractString(payload, 'id') AS step_id, argMax(payload, event_id) AS record
                                FROM events.dispatch_records FINAL
                                WHERE issue_key != '' AND type = 'step.recorded'
                                GROUP BY project, issue_key, step_id
                            )
                            WHERE step_id != '' AND kind IN ('step', 'merge')
                        )
                        GROUP BY project, issue_key
                        UNION ALL
                        SELECT project, issue_key, [], [], [], [],
                            groupArrayIf(CAST((started_at, ended_at, value, role), phase_row), field = 'phase'),
                            groupArrayIf(CAST((started_at, ended_at), slot_row), field = 'slot'),
                            groupArrayIf(CAST((role, value, started_at, ended_at), claim_row), field = 'claim'),
                            [], [], [], '', false
                        FROM events.issue_state_spans
                        GROUP BY project, issue_key
                        UNION ALL
                        -- Each worker's launches, and the first prompt of each delivery that was not refused: a
                        -- delivery each of whose sends a refusal names, or whose result is an error other than
                        -- a timeout or a closed connection, was not delivered (the worker lane's contract).
                        SELECT project, issue_key, [], [], [], [], [], [], [],
                            groupArrayIf(CAST((session, first_at, model), launch_row), lane_kind = 'launch'),
                            groupArrayIf(CAST((session, first_at), session_at_row), lane_kind = 'prompt' AND refused_sends < sends),
                            [], '', false
                        FROM (
                            SELECT project, issue_key, session, lane_kind,
                                if(lane_kind = 'launch', min(at), minIf(at, kind = 'prompt')) AS first_at, any(model) AS model,
                                uniqExactIf(send, kind = 'prompt') AS sends,
                                uniqExactIf(send, kind = 'prompt_refused' OR (kind = 'prompt_result' AND outcome NOT IN ('sent', 'timeout', 'closed'))) AS refused_sends
                            FROM (
                                SELECT project, issue_key, session, at, kind,
                                    if(kind = 'launch', 'launch', 'prompt') AS lane_kind,
                                    if(kind = 'launch', toString(at), JSONExtractString(event, 'delivery')) AS delivery,
                                    JSONExtractString(event, 'send') AS send, JSONExtractString(event, 'outcome') AS outcome,
                                    JSONExtractString(event, 'model') AS model
                                FROM events.legion_worker_events FINAL
                                WHERE issue_key != '' AND session != '' AND kind IN ('launch', 'prompt', 'prompt_result', 'prompt_refused')
                            )
                            GROUP BY project, issue_key, session, lane_kind, delivery
                            HAVING lane_kind = 'launch' OR sends > 0
                        )
                        GROUP BY project, issue_key
                        UNION ALL
                        -- Each session's first record on the issue.
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [],
                            groupArray(CAST((session, first_at), session_at_row)), '', false
                        FROM (
                            SELECT project, issue_key, actor_id AS session, min(issued_at) AS first_at
                            FROM events.issue_facts FINAL
                            WHERE issue_key != '' AND actor_kind = 'session'
                            GROUP BY project, issue_key, session
                        )
                        GROUP BY project, issue_key
                        UNION ALL
                        -- The issue's type, '' where the store holds no issue event of it, and whether it is done.
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [], [], issue_type, done_at IS NOT NULL
                        FROM events.issue_lives
                    )
                    GROUP BY project, issue_key
                )
            )
        )
    )
)
ARRAY JOIN visits AS v, arrayEnumerate(visits) AS i, visit_returns AS r, next_stages AS next_stage, ranks AS rank,
    next_ranks AS next_rank
);

-- Each issue's open time cut into the segments of its work, consecutive and with no overlap, from
-- its filing to its last move to done, or to now while it is open: where its work was at each
-- moment. A moment takes the first of these that covers it, in this order:
--   1. a stage visit with a start (events.stage_visits): kind stage, segment the stage, state the
--      role's claim state at that moment where the state lane gives one (working, idle, ...);
--   2. an open ask (events.person_waits): `on a person`, with the person, so a Legion issue waiting
--      on a person's answer to an ask names the person;
--   3. a Legion phase in which no role works: awaiting_person (`on a person`, a wait with no ask,
--      such as a spec version a person has not reviewed), awaiting_children, held and verifying;
--   4. a closed design gate (the state lane's designGate): `design gate`, detail its step;
--   5. the issue's status in triage, icebox or backlog (`not ready`), or done before a reopen
--      (`done`), detail the status;
--   6. a non-empty blocked_by set: `blocked by another issue`, detail the issues it waits on;
--   7. a phase a role works while the issue holds a slot and no visit has started: `new session`;
--   8. such a phase without a slot: `slot` (`waiting to start` where the state lane gives no slot);
--   9. a credited pull request's stay in the merge queue: `merge queue`;
--  10. a credited pull request's wait for the code owner's approval: `code owner approval`;
-- and a moment none of them covers is a gap between visits: `before first stage`, `handover`,
-- `merge` (a gap in which a credited pull request merged), `to done`, `after last stage` (an open
-- issue after its last visit) or `no stage` (an issue with no visit). Neighbouring moments of the
-- same kind, segment, state, person, detail and record are one row. open is 1 for the row that runs
-- to now. Each source gives its own claims on the issue's time (claim_row), and the sources meet by
-- UNION ALL and GROUP BY, so a reader's filter on project and issue_key reaches each source's read.
-- A claim with no end runs to no_end, past any issue's end: the cuts are taken inside the issue's
-- open time, so such a claim covers each moment to the issue's end.
CREATE OR REPLACE VIEW events.issue_intervals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'), rank UInt8, kind String, segment String, person String, ref String, detail String)' AS claim_row,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'))' AS span_row,
    'Tuple(role String, state String, started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS state_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), value String, role String)' AS phase_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), step String)' AS gate_row,
    'Tuple(kind String, segment String, state String, person String, detail String, ref String)' AS label_row
SELECT project, issue_key, issue_type, toUInt32(k) AS position,
    pieces_from[k] AS from_at, pieces_to[k] AS to_at,
    dateDiff('millisecond', pieces_from[k], pieces_to[k]) / 60000 AS minutes,
    labels[k].kind AS kind, labels[k].segment AS segment, labels[k].state AS state, labels[k].person AS person,
    labels[k].detail AS detail, labels[k].ref AS ref, NOT done AND k = length(labels) AS open
FROM (
    SELECT project, issue_key, issue_type, done, labels, pieces_from, pieces_to
    FROM (
        SELECT project, issue_key, issue_type, done,
            arraySort(arrayDistinct(arrayConcat([t0, t1], arrayFilter(t -> t > t0 AND t < t1, arrayConcat(
                arrayMap(c -> c.from_at, claims), arrayMap(c -> c.to_at, claims),
                arrayMap(c -> c.started_at, claim_states), arrayMap(c -> ifNull(c.ended_at, t1), claim_states)))))) AS cuts,
            arrayMap(j -> fromUnixTimestamp64Milli(intDiv(toUnixTimestamp64Milli(cuts[j]) + toUnixTimestamp64Milli(cuts[j + 1]), 2), 'UTC'),
                range(1, length(cuts))) AS mids,
            -- The claims that cover each moment, the first in the order above first; of claims of
            -- one rank that start at once (two asks opened in one instant), the least ref, person,
            -- segment and detail first, so every read of the issue names the same one.
            arrayMap(m -> arraySort(c -> (c.rank, c.from_at, c.ref, c.person, c.segment, c.detail),
                arrayFilter(c -> c.from_at <= m AND c.to_at > m, claims)), mids) AS covering,
            arrayMap((cv, m) -> if(notEmpty(cv),
                    CAST((cv[1].kind, cv[1].segment,
                        if(cv[1].kind = 'stage', arrayFirst(s -> s.role = cv[1].segment AND s.started_at <= m AND ifNull(s.ended_at, as_of) > m, claim_states).state, ''),
                        cv[1].person, cv[1].detail, cv[1].ref), label_row),
                    CAST(('wait',
                        multiIf(empty(visit_spans), 'no stage',
                            NOT arrayExists(v -> v.to_at <= m, visit_spans), 'before first stage',
                            NOT arrayExists(v -> v.from_at > m, visit_spans), if(done, 'to done', 'after last stage'),
                            arrayExists(t -> t > arrayMax(arrayMap(v -> v.to_at, arrayFilter(v -> v.to_at <= m, visit_spans)))
                                AND t <= arrayMin(arrayMap(v -> v.from_at, arrayFilter(v -> v.from_at > m, visit_spans))), merges), 'merge',
                            'handover'),
                        '', '', '', ''), label_row)), covering, mids) AS raw_labels,
            arrayFilter(j -> j = 1 OR raw_labels[j] != raw_labels[j - 1], arrayEnumerate(raw_labels)) AS firsts,
            arrayMap(j -> cuts[j], firsts) AS pieces_from,
            arrayMap(n -> cuts[if(n = length(firsts), length(cuts), firsts[n + 1])], arrayEnumerate(firsts)) AS pieces_to,
            arrayMap(j -> raw_labels[j], firsts) AS labels
        FROM (
            SELECT project, issue_key,
                anyIf(issue_type, part = 'life') AS issue_type,
                anyIf(filed_at, part = 'life') AS t0,
                anyIf(done_at, part = 'life') AS done_at,
                ifNull(done_at, as_of) AS t1,
                done_at IS NOT NULL AS done,
                groupArrayArray(part_claims) AS claims,
                groupArrayArray(part_spans) AS visit_spans,
                groupArrayArray(part_merges) AS merges,
                groupArrayArray(part_states) AS claim_states
            FROM (
                -- The issue's life: its statuses before work is ready or after done, and its blocks.
                SELECT project, issue_key, 'life' AS part, issue_type, filed_at, done_at,
                    arrayConcat(
                        arrayMap(j -> CAST((status_at[j], if(j < length(status_at), status_at[j + 1], no_end),
                                5, 'wait', if(status_to[j] = 'done', 'done', 'not ready'), '', 'status', status_to[j]), claim_row),
                            arrayFilter(j -> status_to[j] IN ('triage', 'icebox', 'backlog', 'done'), arrayEnumerate(status_at))),
                        arrayMap(j -> CAST((blocked_at[j], if(j < length(blocked_at), blocked_at[j + 1], no_end),
                                6, 'wait', 'blocked by another issue', '', 'blocked_by', arrayStringConcat(blocked_by[j], ' ')), claim_row),
                            arrayFilter(j -> notEmpty(blocked_by[j]), arrayEnumerate(blocked_at)))) AS part_claims,
                    CAST([], concat('Array(', span_row, ')')) AS part_spans,
                    CAST([] AS Array(DateTime64(3, 'UTC'))) AS part_merges,
                    CAST([], concat('Array(', state_row, ')')) AS part_states
                FROM events.issue_lives
                UNION ALL
                -- The issue's stage visits that have a start.
                SELECT project, issue_key, 'visits', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArrayIf(CAST((assumeNotNull(started_at), ifNull(ended_at, no_end), 1, 'stage', stage, '', vid, toString(visit)), claim_row),
                        started_at IS NOT NULL),
                    groupArrayIf(CAST((ifNull(started_at, assumeNotNull(ended_at)), ifNull(ended_at, no_end)), span_row),
                        started_at IS NOT NULL OR ended_at IS NOT NULL),
                    [], []
                FROM events.stage_visits
                GROUP BY project, issue_key
                UNION ALL
                -- The daemon's state: the phases no role works, closed design gates, and a worked phase's
                -- wait for a new session (a slot held) or for a slot, and each role's claim states.
                SELECT project, issue_key, 'state', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    arrayConcat(
                        arrayMap(p -> CAST((p.started_at, ifNull(p.ended_at, no_end), 3, 'wait',
                                if(p.value = 'awaiting_person', 'on a person', p.value), '', concat('phase/', p.value), ''), claim_row),
                            arrayFilter(p -> p.value IN ('awaiting_person', 'awaiting_children', 'held', 'verifying'), phases)),
                        arrayMap(g -> CAST((g.started_at, ifNull(g.ended_at, no_end), 4, 'wait', 'design gate', '', concat('gate/', g.step), g.step), claim_row),
                            gates),
                        arrayFlatten(arrayMap(p -> arrayMap(s -> CAST((greatest(p.started_at, s.started_at), least(ifNull(p.ended_at, no_end), ifNull(s.ended_at, no_end)),
                                    7, 'wait', 'new session', '', concat('phase/', p.value), p.role), claim_row),
                                arrayFilter(s -> s.started_at < ifNull(p.ended_at, no_end) AND ifNull(s.ended_at, no_end) > p.started_at, slots)),
                            arrayFilter(p -> p.role != '', phases))),
                        arrayMap(p -> CAST((p.started_at, ifNull(p.ended_at, no_end), 8, 'wait',
                                if(empty(slots), 'waiting to start', 'slot'), '', concat('phase/', p.value), p.role), claim_row),
                            arrayFilter(p -> p.role != '', phases))),
                    [], [], claim_states
                FROM (
                    SELECT project, issue_key,
                        groupArrayIf(CAST((started_at, ended_at, value, role), phase_row), field = 'phase') AS phases,
                        groupArrayIf(CAST((started_at, ended_at), concat('Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))')),
                            field = 'slot') AS slots,
                        groupArrayIf(CAST((started_at, ended_at, step), gate_row), field = 'designGate' AND value = 'closed') AS gates,
                        groupArrayIf(CAST((role, value, started_at, ended_at), state_row), field = 'claim') AS claim_states
                    FROM events.issue_state_spans
                    GROUP BY project, issue_key
                )
                UNION ALL
                -- The issue's open asks, each on its person.
                SELECT project, issue_key, 'asks', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArray(CAST((from_at, ifNull(to_at, no_end), 2, 'wait', 'on a person', person, concat('ask/', ask_id), ask_kind), claim_row)),
                    [], [], []
                FROM events.person_waits
                GROUP BY project, issue_key
                UNION ALL
                -- The issue's credited pull requests: their merges, stays in the queue and waits for the code owner.
                SELECT project, issue_key, 'pulls', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    arrayConcat(
                        arrayFlatten(groupArray(arrayMap(s -> CAST((s.1, ifNull(s.2, no_end), 9, 'wait', 'merge queue', '',
                                concat('pr/', repo, '#', toString(number)), ''), claim_row),
                            queue_stays))),
                        groupArrayIf(CAST((assumeNotNull(reviewed_at), ifNull(approved_at, no_end), 10, 'wait',
                                'code owner approval', '', concat('pr/', repo, '#', toString(number)), ''), claim_row),
                            reviewed_at IS NOT NULL AND (approved_at IS NOT NULL OR awaiting_approval_since IS NOT NULL))),
                    [], groupArrayIf(assumeNotNull(merged_at), merged_at IS NOT NULL), []
                FROM events.issue_pull_requests
                GROUP BY project, issue_key
            )
            GROUP BY project, issue_key
            HAVING countIf(part = 'life') > 0
        )
    )
)
ARRAY JOIN arrayEnumerate(labels) AS k;

-- Every stored event of each issue, one row each, from the five lanes that name an issue: Dispatch's
-- events of the issue (events.issue_facts) and its Legion records, the daemon's state and worker
-- events of the issue, and GitHub's deliveries of the pull requests credited to it
-- (events.pull_request_credits, events.pull_request_deliveries). A reader orders them by at, then
-- source and ref. Each lane counts an event once by its owner's id: the Dispatch and daemon tables
-- by FINAL, GitHub's by its fact key, at its earliest delivery. at is the time the event's owner
-- gives it: Dispatch's issued_at, the daemon's commit time of the state message or worker event,
-- GitHub's delivery time. detail is a short reading of the event: a comment's first line, an issue
-- event's status, a hand-off's phase, an ask's state, a step record's kind, role and result, a
-- state change's fields and new values, a launch's start and model, a prompt's reason or a send's
-- outcome, a pull request's number and its state.
CREATE OR REPLACE VIEW events.issue_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, issued_at AS at, 'dispatch' AS source, toString(type) AS kind, toString(actor_kind) AS actor_kind, actor_id,
    if(actor_kind = 'session', actor_id, '') AS session, '' AS role, '' AS repository, toString(event_id) AS ref,
    multiIf(type = 'comment.created', splitByChar('\n', body)[1], status != '', toString(status), type = 'handoff.recorded', toString(phase),
        startsWith(type, 'ask.'), toString(ask_state), '') AS detail
FROM events.issue_facts FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, issued_at, 'record', toString(type), toString(actor_kind), actor_id,
    if(actor_kind = 'session', actor_id, ''), JSONExtractString(payload, 'role'), '', toString(event_id),
    trimBoth(concat(JSONExtractString(payload, 'kind'), ' ', JSONExtractString(payload, 'role'), ' ', JSONExtractString(payload, 'result')))
FROM events.dispatch_records FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, at, 'state', toString(kind), 'daemon', toString(deployment), '', '', '',
    concat(state_id, ':', run, ':', toString(seq)),
    if(kind = 'change',
        arrayStringConcat(arrayMap(c -> concat(JSONExtractString(c, 'field'),
            if(JSONExtractString(c, 'role') != '', concat('[', JSONExtractString(c, 'role'), ']'), ''),
            '=', JSONExtractRaw(c, 'new')), JSONExtractArrayRaw(event, 'changes')), ' '),
        '')
FROM events.legion_state_events FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, at, 'worker', toString(kind), 'daemon', toString(deployment), session, toString(role), '',
    concat(run, ':', outbox_key, ':', toString(event_index)),
    multiIf(kind = 'launch', trimBoth(concat(JSONExtractString(event, 'start'), ' ', JSONExtractString(event, 'model'))),
        kind IN ('prompt', 'prompt_refused'), JSONExtractString(event, 'reason'),
        kind = 'prompt_result', JSONExtractString(event, 'outcome'),
        '')
FROM events.legion_worker_events FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, min(x.received_at), 'github', concat(any(x.kind), '.', any(x.action)), 'github', '', '', '', repo,
    x.fact_key, trimBoth(concat(repo, '#', toString(number), ' ', any(x.state)))
FROM (
    SELECT c.project AS project, c.issue_key AS issue_key, toString(d.repository) AS repo, d.number AS number,
        groupUniqArrayMerge(d.deliveries) AS rows
    FROM events.pull_request_deliveries AS d
    INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number
    GROUP BY project, issue_key, repo, number
)
ARRAY JOIN rows AS x
GROUP BY project, issue_key, repo, number, x.fact_key;

-- The changes to the issues' timelines, a log in the order of time: one row for each issue an
-- insert gave a new event, at the time of that insert, filled by the materialized views below from
-- each insert into events.issue_facts (Dispatch's events of the issue, a credit among them, which
-- Dispatch writes on both issues of a move), events.dispatch_records, events.legion_state_events,
-- events.legion_worker_events, events.pull_request_facts (a GitHub delivery of a pull request
-- credited to the issue, a late one too) and events.project_default_assignees (a change of the
-- project's default assignee, which can move an open ask to another person: every issue of the
-- project with an ask). The refresh of events.issue_timeline_rows reads only its rows from its mark
-- on (its sort key starts with the time), to recompute only those issues; the reconcile below adds
-- a row again, reconciled 1, for each issue changed 10 to 25 minutes before. A row kept 30 days is
-- dropped (TTL).
CREATE TABLE IF NOT EXISTS events.timeline_changes (
    changed_at DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC'),
    project LowCardinality(String),
    issue_key String,
    reconciled UInt8 DEFAULT 0
) ENGINE = ReplicatedMergeTree
ORDER BY (changed_at, project, issue_key)
TTL toDateTime(changed_at) + INTERVAL 30 DAY
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_facts_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT project, issue_key FROM events.issue_facts;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_records_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT project, issue_key FROM events.dispatch_records WHERE issue_key != '';

CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_state_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT project, issue_key FROM events.legion_state_events WHERE issue_key != '';

CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_worker_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT project, issue_key FROM events.legion_worker_events WHERE issue_key != '';

-- An insert of GitHub deliveries reads the credits of the pull requests it names alone: the inner
-- reference to events.pull_request_facts is the inserted block, as the outer one is, and the filter
-- reaches events.pull_request_credit_events through the credits view's grouping keys, where its
-- projection by_pull_request reads those pull requests' credit events by key. The copier writes
-- about 3,000 deliveries a minute, so a read of every credit event at each insert would grow with
-- the store's history and become the bus's lag.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_github_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT c.project AS project, c.issue_key AS issue_key
FROM events.pull_request_facts AS f
INNER JOIN (
    SELECT project, repo, number, issue_key FROM events.pull_request_credits
    WHERE (repo, number) IN (SELECT repository, number FROM events.pull_request_facts)
) AS c ON c.repo = f.repository AND c.number = f.number
WHERE (SELECT count() FROM events.pull_request_credit_events FINAL) < 200000;

-- A default's change is rare, so its insert reads the issues of every ask once, three narrow
-- columns of events.issue_facts, to name them.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_defaults_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT d.project AS project, a.issue_key AS issue_key
FROM events.project_default_assignees AS d
INNER JOIN (SELECT DISTINCT project, issue_key FROM events.issue_facts WHERE startsWith(type, 'ask.')) AS a ON a.project = d.project;

-- Each issue's stage visits and segments as the live views give them, stored one row per issue
-- (its rows as arrays, so a recompute replaces the issue's whole set: ReplacingMergeTree by issue,
-- the newest computed_at kept), for one issue's timeline in well under a second
-- (events.issue_timeline: the live events.issue_intervals takes about a second of 2 CPUs to plan
-- and compute one issue) and for the window views below, which read a project's every issue: a
-- plain view recomputes every issue of the project at each read, 797 MiB and 3.9 s for INFRA's 30
-- days, past legion_dispatch_reader's limits. One row holds both of the issue's arrays, computed by
-- one refresh, so a figure that reads visits and segments reads them as of one moment. Each tuple
-- holds its view's columns but project and issue_key, in the view's order: a refresh inserts them
-- unnamed and the column's type names them by place, so a change of a view's columns changes this
-- type in the same migration. A query that names a tuple's elements from its expressions
-- (enable_named_columns_in_function_tuple) would change how the views' own tuples convert, which
-- match by name then, so the refresh does not use it. life is the issue's type, filing and last
-- move to done while it is done (events.issue_lives), which the window views count finished issues
-- by: an issue filed and done in one instant has no segment, as a segment of no length is none, and
-- is finished all the same (an issue the store holds no issue event of has the empty life: no
-- type, filed at 1970 and not done). through is the refresh's mark (below), the
-- same in each row of one refresh; the projection keeps each part's greatest, so the next refresh
-- reads it from a row a part.
CREATE TABLE IF NOT EXISTS events.issue_timeline_rows (
    project LowCardinality(String),
    issue_key String,
    visits Array(Tuple(issue_type String, issue_done Bool, stage String, visit UInt16, vid String,
        started_at Nullable(DateTime64(3, 'UTC')), start_record String, ended_at Nullable(DateTime64(3, 'UTC')), end_record String,
        open UInt8, minutes Nullable(Float64), age_minutes Nullable(Float64), session String, sessions Array(String), model String,
        attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), step_id String, result String, returned_to Nullable(Int64),
        handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, 'UTC')), return_row String,
        return_number Nullable(UInt16), return_reason String, return_at Nullable(DateTime64(3, 'UTC')), returned_to_stage String,
        working_source String, working_minutes Nullable(Float64), idle_minutes Nullable(Float64), starting_minutes Nullable(Float64))),
    segments Array(Tuple(issue_type String, position UInt32, from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC'),
        minutes Float64, kind String, segment String, state String, person String, detail String, ref String, open UInt8)),
    life Tuple(issue_type String, filed_at DateTime64(3, 'UTC'), done_at Nullable(DateTime64(3, 'UTC'))),
    through Tuple(changed_at DateTime64(3, 'UTC'), project String, issue_key String),
    computed_at DateTime64(3, 'UTC'),
    PROJECTION through_max (SELECT max(through))
) ENGINE = ReplicatedReplacingMergeTree(computed_at)
ORDER BY (project, issue_key)
SETTINGS index_granularity = 256, deduplicate_merge_projection_mode = 'rebuild',
    fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- Every 30 seconds, the refresh computes again, from the live views, the issues whose stored row is
-- stale, at most 2,000, and replaces their rows. It reads events.timeline_changes only from its
-- mark on: the mark is a place in that log's order (changed_at, project, issue_key), and every row
-- before it is done, either an issue the refresh computed after the row was written or one already
-- computed after it. An issue is stale when a row from the mark on is later than 10 seconds before
-- its stored row was computed (the margin covers an insert that landed while the refresh read), or
-- it has no stored row; its stored row is looked up by key for the issues of those rows alone. The
-- refresh takes the stale issues in the order of their first stale row, the first 2,000, and moves
-- the mark to the first stale row of the next issue, or, where none is left, to 10 seconds before
-- now (a row written that long ago is in the log for every reader; a later row is read again by the
-- next refresh, which computes again only the issues it makes stale). The mark is through, the
-- greatest in the stored rows (events.timeline_changes' start where none is stored); a refresh
-- that finds no stale issue stores nothing and leaves it. Every issue in the batch gets a row, with
-- an empty array where a live view gives the issue nothing (an issue the daemon names that Dispatch
-- holds no issue event of), so no issue stays stale for ever. A burst, such as an agent's fill of
-- the narrow tables, takes a refresh per 2,000 issues, and the batch bounds a refresh's memory (222
-- to 263 MiB and 8 to 12 s for 2,000 issues of the volume test's store, on 2 CPUs and 1 GiB; 202 MiB
-- for 1,000, as most of it is the reads of the batch's projects, which a smaller batch keeps). A
-- stored row is so up to 30 seconds and a refresh behind a change whose rows reached the
-- refreshing replica within the 10-second margin, longer during a burst; a row that reached it
-- within 15 minutes is read again through the reconcile below, within about 35 minutes. The refresh
-- keeps each join's right side as written (query_plan_join_swap_table = 0), as REFERENCE.md's
-- per-issue reads do: ClickHouse may otherwise build the pull requests' join from every pull
-- request's deliveries (306 MiB for one issue at a million deliveries) and run the refresh out of
-- memory.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_timeline_rows_refresh
REFRESH EVERY 30 SECOND APPEND TO events.issue_timeline_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT max(through) FROM events.issue_timeline_rows) AS mark,
    (SELECT groupArray((p, k, first)) FROM (
        SELECT c.project AS p, c.issue_key AS k, min((c.changed_at, toString(c.project), c.issue_key)) AS first
        FROM events.timeline_changes AS c
        LEFT JOIN (
            SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_timeline_rows
            WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.timeline_changes
                WHERE changed_at >= mark.1 AND (changed_at, toString(project), issue_key) >= mark)
            GROUP BY project, issue_key
        ) AS s ON s.project = c.project AND s.issue_key = c.issue_key
        WHERE c.changed_at >= mark.1 AND (c.changed_at, toString(c.project), c.issue_key) >= mark
            AND c.changed_at > s.computed_at - INTERVAL 10 SECOND
        GROUP BY p, k
        ORDER BY first
        LIMIT 2001)
    ) AS stale,
    arraySlice(stale, 1, 2000) AS batch,
    if(length(stale) > 2000, stale[2001].3, (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
SELECT project, issue_key, groupArrayArray(visit_rows) AS visits, arraySort(x -> x.2, groupArrayArray(segment_rows)) AS segments,
    groupArrayArray(lives)[1] AS life, through, now64(3, 'UTC') AS computed_at
FROM (
    SELECT project, issue_key, groupArray(tuple(* EXCEPT (project, issue_key))) AS visit_rows, [] AS segment_rows, [] AS lives
    FROM events.stage_visits
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], groupArray(tuple(* EXCEPT (project, issue_key))), []
    FROM events.issue_intervals
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [(issue_type, filed_at, done_at)]
    FROM events.issue_lives
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], [] FROM (SELECT arrayJoin(batch) AS x)
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0;

-- The reconcile: a change whose row of events.timeline_changes, or whose source row, reached the
-- refreshing replica after the refresh's mark passed it (a replica restarted, a fetch stalled, two
-- replicas' clocks apart) is read by no refresh, and its issue stays stale until its next change.
-- So every 10 minutes the reconcile writes a row again, at its own time and reconciled 1, for each
-- issue with a change (reconciled 0) 10 to 25 minutes old, which the next refresh reads from its
-- mark and computes again from what the replica holds by then. A row it writes is never read by a
-- later reconcile, so each change is reconciled once or twice (runs at 10-minute steps over a
-- 15-minute window, the last of them 15 to 25 minutes after the change). A change whose rows reached
-- the replica within 15 minutes is so stored within about 35 minutes and a refresh; one whose rows
-- came later than that is stored only if a second run caught it, at most 25 minutes after it.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_reconcile
REFRESH EVERY 10 MINUTE APPEND TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT c.project AS project, c.issue_key AS issue_key, toUInt8(1) AS reconciled
FROM events.timeline_changes AS c
WHERE c.changed_at > now64(3, 'UTC') - INTERVAL 25 MINUTE AND c.changed_at <= now64(3, 'UTC') - INTERVAL 10 MINUTE AND c.reconciled = 0;

-- One issue's timeline of work from its stored row (events.issue_timeline_rows): its segments as
-- events.issue_intervals gave them when the refresh computed them, read by key in milliseconds
-- (INFRA-979 R6, one issue's timeline in under a second), the open segment run to now at the read
-- and its minutes with it. A reader filters by project and issue_key. computed_at is when the
-- refresh computed them: as far behind the issue's newest change as the refresh's comment above
-- says. An issue no refresh has stored yet has no row.
CREATE OR REPLACE VIEW events.issue_timeline
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, s.issue_type AS issue_type, s.position AS position, s.from_at AS from_at,
    if(s.open, greatest(s.to_at, as_of), s.to_at) AS to_at,
    if(s.open, dateDiff('millisecond', s.from_at, to_at) / 60000, s.minutes) AS minutes,
    s.kind AS kind, s.segment AS segment, s.state AS state, s.person AS person, s.detail AS detail, s.ref AS ref,
    s.open AS open, computed_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN segments AS s;

-- The window views read the stored rows (events.issue_timeline_rows) of
-- one project's issues, never the live views, and take what runs to now at the read: an open
-- segment to now, an open visit's age to now.
--
-- The issues of one project finished in a window, by issue type, for each UTC day and each week
-- (Monday to Sunday) of their last move to done, with the median and 90th percentile hours from
-- filing to that move, read from each stored row's life (events.issue_lives' filed_at and done_at),
-- so an issue filed and done in one instant, which has no segment, counts with 0 hours. An issue
-- done, opened again and done again counts once, on the day of its last move to done; an issue
-- opened again and not yet done counts nowhere. issues is a LIKE
-- pattern over issue keys whose project is its prefix before the first '-' ('ACME-%'), and a
-- pattern with no '-' is refused, not read as a project of no issue; since and until bound the
-- move to done, since included. The percentiles are linear between the two nearest values
-- (quantileExactInclusive, a spreadsheet's PERCENTILE.INC).
CREATE OR REPLACE VIEW events.issues_finished
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_type, period, if(period = 'day', toDate(done), toMonday(done)) AS period_start,
    count() AS finished,
    quantileExactInclusive(0.5)(hours_to_done) AS p50_hours,
    quantileExactInclusive(0.9)(hours_to_done) AS p90_hours
FROM (
    SELECT project, life.issue_type AS issue_type, assumeNotNull(life.done_at) AS done,
        dateDiff('millisecond', life.filed_at, done) / 3600000 AS hours_to_done
    FROM events.issue_timeline_rows FINAL
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
        AND life.done_at IS NOT NULL AND done >= {since:DateTime64(3, 'UTC')} AND done < {until:DateTime64(3, 'UTC')}
)
ARRAY JOIN ['day', 'week'] AS period
GROUP BY project, issue_type, period, period_start;

-- Where the time of one project's issues went in a window, by issue type, for each stage and each
-- wait of events.issue_intervals: hours is the time of the type's issues in that segment inside the
-- window, each moment once (a segment open now counts to now), and share is hours over the type's
-- hours of every segment, so the shares of a type add to 1. ended counts the stage visits (for a
-- stage) or the wait segments (for a wait) that ended in the window, and p50_minutes and
-- p90_minutes are the median and 90th percentile of their whole lengths, NULL where none ended: a
-- stage's lengths are its visits' (events.stage_visits), so two visits of one stage that overlap
-- count each. issues and the window are as events.issues_finished takes them.
CREATE OR REPLACE VIEW events.stage_stats
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until,
    now64(3, 'UTC') AS as_of
SELECT project, issue_type, kind, segment,
    count(length_minutes) AS ended,
    if(ended = 0, NULL, quantileExactInclusive(0.5)(length_minutes)) AS p50_minutes,
    if(ended = 0, NULL, quantileExactInclusive(0.9)(length_minutes)) AS p90_minutes,
    sum(window_minutes) / 60 AS hours,
    hours / (sum(sum(window_minutes)) OVER (PARTITION BY project, issue_type) / 60) AS share
FROM (
    SELECT project, v.issue_type AS issue_type, 'stage' AS kind, v.stage AS segment, v.minutes AS length_minutes,
        CAST(NULL AS Nullable(Float64)) AS window_minutes
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN visits AS v
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
        AND v.ended_at >= since AND v.ended_at < until AND v.minutes IS NOT NULL
    UNION ALL
    SELECT project, s.issue_type, s.kind, s.segment,
        if(s.kind = 'wait' AND NOT s.open AND s.to_at >= since AND s.to_at < until, toNullable(s.minutes), NULL),
        toNullable(dateDiff('millisecond', greatest(s.from_at, since), least(if(s.open, as_of, s.to_at), until)) / 60000)
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN segments AS s
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND s.from_at < until AND if(s.open, as_of, s.to_at) > since
)
GROUP BY project, issue_type, kind, segment
HAVING ended > 0 OR hours > 0;

-- One row for each issue type of one project: the issues finished in the window and in its last 7
-- days (until less 7 days to until), the median and 90th percentile hours to finish of those
-- finished in the window, the open stage visits now of the issues not done, with the oldest one's
-- age and every age, oldest first (an open visit of a done issue is no stuck work: its issue moved
-- on), and the stage or wait with the largest share of the type's time in the window
-- (events.stage_stats). issues and the window are as events.issues_finished takes them.
CREATE OR REPLACE VIEW events.issue_type_summaries
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until,
    now64(3, 'UTC') AS as_of
SELECT project, issue_type,
    countIf(part = 'finished') AS finished,
    countIf(part = 'finished' AND at >= until - toIntervalDay(7)) AS finished_last_7_days,
    if(finished = 0, NULL, quantileExactInclusiveIf(0.5)(value, part = 'finished')) AS p50_hours_to_finish,
    if(finished = 0, NULL, quantileExactInclusiveIf(0.9)(value, part = 'finished')) AS p90_hours_to_finish,
    countIf(part = 'open') AS open_visits,
    if(open_visits = 0, NULL, maxIf(value, part = 'open')) AS oldest_open_visit_minutes,
    arrayReverseSort(groupArrayIf(value, part = 'open')) AS open_visit_minutes,
    argMaxIf(segment, value, part = 'share') AS largest_segment,
    if(countIf(part = 'share') = 0, NULL, maxIf(value, part = 'share')) AS largest_share
FROM (
    SELECT project, life.issue_type AS issue_type, 'finished' AS part, assumeNotNull(life.done_at) AS at,
        dateDiff('millisecond', life.filed_at, at) / 3600000 AS value, '' AS segment
    FROM events.issue_timeline_rows FINAL
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
        AND life.done_at IS NOT NULL AND at >= since AND at < until
    UNION ALL
    SELECT project, v.issue_type, 'open', assumeNotNull(v.started_at), dateDiff('millisecond', assumeNotNull(v.started_at), as_of) / 60000, ''
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN visits AS v
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND v.open AND v.started_at IS NOT NULL AND NOT v.issue_done
    UNION ALL
    SELECT project, issue_type, 'share', until, share, concat(kind, ' ', segment)
    FROM events.stage_stats(issues = {issues:String}, since = since, until = until)
)
GROUP BY project, issue_type;

-- The views legion_reader reads: each view above, keeping the rows of projects marked public
-- (events.public_projects). A pull request's repository can be a private project's even where the
-- issue's project is public, so, as events.github_deliveries_public does, the pull requests' view
-- keeps out a pull request of a repository a project not marked public names
-- (events.private_repositories), the events' view keeps out such a repository's deliveries, and the
-- intervals' and the timeline's views give a wait on such a pull request no ref; and until
-- Dispatch's first snapshot of the projects' visibility (a row of events.project_visibility with
-- is_snapshot 1), whose repositories alone say which are private, all four keep out every pull
-- request, delivery and ref. A reader's filter on project and issue_key reaches through each to the
-- view under it.
CREATE OR REPLACE VIEW events.issue_lives_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_lives
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_state_spans_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_state_spans
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_pull_requests_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_pull_requests
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.person_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.person_waits
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.stage_visits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_visits
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_intervals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * REPLACE (if(startsWith(ref, 'pr/') AND ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) = 0
        OR extract(ref, '^pr/(.+)#[0-9]+$') IN (SELECT repository FROM events.private_repositories)), '', ref) AS ref)
FROM events.issue_intervals
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_timeline_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * REPLACE (if(startsWith(ref, 'pr/') AND ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) = 0
        OR extract(ref, '^pr/(.+)#[0-9]+$') IN (SELECT repository FROM events.private_repositories)), '', ref) AS ref)
FROM events.issue_timeline
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_events
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (source != 'github' OR ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
        AND repository NOT IN (SELECT repository FROM events.private_repositories)));

CREATE OR REPLACE VIEW events.issues_finished_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issues_finished(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.stage_stats_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_stats(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_type_summaries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_type_summaries(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects);

-- legion_dispatch_reader reads every table and view of this file, legion_reader the public views
-- alone (20261217065554_events_store says why each statement runs ON CLUSTER events). Each GRANT
-- names many tables, because each statement ON CLUSTER is a round through the distributed DDL queue:
-- about 1.4 s each on a loaded dev box, which 31 statements would add to every migration of every
-- test store.
GRANT ON CLUSTER events SELECT ON events.dispatch_events_history, SELECT ON events.project_visibility_ranked, SELECT ON events.issue_facts, SELECT ON events.pull_request_credit_events,
    SELECT ON events.pull_request_credits, SELECT ON events.project_default_assignees, SELECT ON events.pull_request_facts,
    SELECT ON events.pull_request_deliveries, SELECT ON events.timeline_changes, SELECT ON events.issue_timeline_rows,
    SELECT ON events.issue_lives, SELECT ON events.issue_state_spans,
    SELECT ON events.issue_pull_requests, SELECT ON events.person_waits, SELECT ON events.stage_visits,
    SELECT ON events.issue_intervals, SELECT ON events.issue_timeline, SELECT ON events.issue_events,
    SELECT ON events.issues_finished, SELECT ON events.stage_stats, SELECT ON events.issue_type_summaries
    TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.issue_lives_public, SELECT ON events.issue_state_spans_public,
    SELECT ON events.issue_pull_requests_public, SELECT ON events.person_waits_public, SELECT ON events.stage_visits_public,
    SELECT ON events.issue_intervals_public, SELECT ON events.issue_timeline_public, SELECT ON events.issue_events_public,
    SELECT ON events.issues_finished_public, SELECT ON events.stage_stats_public, SELECT ON events.issue_type_summaries_public
    TO legion_reader, legion_dispatch_reader;

-- The readers' roles keep each join's right side as a view writes it (query_plan_join_swap_table =
-- 0), as the refresh does: ClickHouse's planner may otherwise build the pull requests' join of a
-- live per-issue read from every pull request's deliveries (131 MiB read and 306 MiB of memory for
-- one issue at a million deliveries, past legion_dispatch_reader's 200 MB at about 1.5 million). A
-- view's own SETTINGS does not reach its join, and a readonly user cannot set it per query, so the
-- roles carry it. ADD SETTINGS keeps the roles' limits and may run again. The schema login holds
-- ALTER ROLE on these two roles alone (GRANT ALTER ROLE ON legion_reader, and ON
-- legion_dispatch_reader), so it can change no other role's settings.
ALTER ROLE legion_reader, legion_dispatch_reader ON CLUSTER events ADD SETTINGS query_plan_join_swap_table = 0;
