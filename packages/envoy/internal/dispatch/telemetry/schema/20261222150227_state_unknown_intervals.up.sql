-- The timeline reads the history load's unknown intervals (INFRA-979 plan row 17; LINUX-2194 plan
-- e4-fill-observations). The load writes legion_observations, the daemons' state before the store's
-- oldest state message of each project, as state events of deployment `fill`, and beside them one
-- row of kind `unknown` for each interval of a project whose state changes no source holds: a hole
-- (from the project's last state message before a whole read after a gap to that read) and the
-- boundary (from the project's newest loaded row to its oldest stored state message). Such a row
-- names no issue: its event holds the interval's `from` and `until` and its `cause`, hole or cut.
--
-- An interval changes only the time it covers. events.issue_state_spans and events.stage_visits are
-- as 20261222150106_design_gate_stepless and the timeline migration write them: a span and a stage
-- visit run through an interval as the records give them. events.issue_intervals, where an issue's
-- time is counted, gives each moment of such an interval inside the issue's open time as kind and
-- segment `unknown`, detail the cause, ahead of every other claim, a stage visit's among them, so a
-- visit's or a wait's time inside the interval reads `unknown` there and every moment outside it
-- reads as before. events.state_unknown_intervals keeps the intervals, and events.timeline_changes
-- takes every issue of the project at the insert of such a row, and of each project whose rows the
-- migration copies, so the stored timeline computes those issues again. Each other rule of
-- events.issue_intervals is as 20261222150106_design_gate_stepless writes it; its _public twin
-- reads it (SELECT *).

-- The intervals of a project whose daemon state no source holds, one row each, from the history
-- load's rows of kind `unknown` (deployment `fill`, no issue), kept apart from the state lane's
-- table so that each read of one issue's segments joins a table of a few rows rather than reading
-- events.legion_state_events' every key for its project-wide rows. A load that writes a row again
-- writes one key, which a merge folds. The rows stored before this migration are copied at its end.
CREATE TABLE IF NOT EXISTS events.state_unknown_intervals (
    project LowCardinality(String),
    state_id String,
    run String,
    seq UInt64,
    from_at DateTime64(3, 'UTC'),
    until_at DateTime64(3, 'UTC'),
    cause String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, state_id, run, seq)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.state_unknown_intervals_mv TO events.state_unknown_intervals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, state_id, run, seq,
    parseDateTime64BestEffort(JSONExtractString(event, 'from'), 3, 'UTC') AS from_at,
    parseDateTime64BestEffort(JSONExtractString(event, 'until'), 3, 'UTC') AS until_at,
    JSONExtractString(event, 'cause') AS cause
FROM events.legion_state_events
WHERE deployment = 'fill' AND issue_key = '' AND kind = 'unknown';


-- Each issue's open time cut into the segments of its work, as 20261222150106_design_gate_stepless
-- writes it, with each unknown interval of the issue's project a claim of rank 0, ahead of every
-- other claim, kind and segment `unknown`.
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
                            arrayFilter(j -> notEmpty(blocked_by[j]), arrayEnumerate(blocked_at))),
                        arrayMap(h -> CAST((h.1, h.2, 0, 'unknown', 'unknown', '', concat('unknown/', h.3), h.3), claim_row), holes)) AS part_claims,
                    CAST([], concat('Array(', span_row, ')')) AS part_spans,
                    CAST([] AS Array(DateTime64(3, 'UTC'))) AS part_merges,
                    CAST([], concat('Array(', state_row, ')')) AS part_states
                FROM events.issue_lives
                LEFT JOIN (
                    SELECT project, groupArray((from_at, until_at, cause)) AS holes
                    FROM events.state_unknown_intervals FINAL
                    WHERE until_at > from_at
                    GROUP BY project
                ) AS u USING (project)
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
                        arrayMap(g -> CAST((g.started_at, ifNull(g.ended_at, no_end), 4, 'wait', 'design gate', '', if(g.step = '', 'gate', concat('gate/', g.step)), g.step), claim_row),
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

-- An unknown interval changes the timeline of every issue of its project, which the row names
-- none of: its insert names each issue the project has a Dispatch event of. The inner reference to
-- events.legion_state_events is the inserted block, so an insert of the copier's state messages,
-- which holds no such row, reads no issue.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_unknown_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT u.project AS project, f.issue_key AS issue_key
FROM events.legion_state_events AS u
INNER JOIN (
    SELECT DISTINCT project, issue_key FROM events.issue_facts
    WHERE issue_key != '' AND project IN (
        SELECT project FROM events.legion_state_events WHERE deployment = 'fill' AND issue_key = '' AND kind = 'unknown')
) AS f ON f.project = u.project
WHERE u.deployment = 'fill' AND u.issue_key = '' AND u.kind = 'unknown';

-- The rows the load stored before this migration: their intervals, copied once, and every issue of
-- each of their projects marked changed, the rows events.timeline_changes_unknown_mv writes for such
-- an insert, so the refresh computes those issues' stored timelines again. Both materialized views
-- are made above, so a row the load writes meanwhile reaches them too; a row the copy takes again is
-- one key, which FINAL folds, and a mark written twice computes the issue once more.
INSERT INTO events.state_unknown_intervals (project, state_id, run, seq, from_at, until_at, cause)
SELECT project, state_id, run, seq,
    parseDateTime64BestEffort(JSONExtractString(event, 'from'), 3, 'UTC'),
    parseDateTime64BestEffort(JSONExtractString(event, 'until'), 3, 'UTC'),
    JSONExtractString(event, 'cause')
FROM events.legion_state_events FINAL
WHERE deployment = 'fill' AND issue_key = '' AND kind = 'unknown';

INSERT INTO events.timeline_changes (project, issue_key)
SELECT DISTINCT project, issue_key
FROM events.issue_facts
WHERE issue_key != '' AND project IN (
    SELECT project FROM events.legion_state_events WHERE deployment = 'fill' AND issue_key = '' AND kind = 'unknown');

GRANT ON CLUSTER events SELECT ON events.state_unknown_intervals TO legion_dispatch_reader;
