-- The timeline reads the history load's unknown intervals (INFRA-979 plan row 17; LINUX-2194 plan
-- e4-fill-observations). The load writes legion_observations, the daemons' state before the store's
-- oldest state message of each project, as state events of deployment `fill`, and beside them one
-- row of kind `unknown` for each interval of a project whose state changes no source holds: a hole
-- (from the project's last state message before a whole read after a gap to that read) and the
-- boundary (from the project's newest loaded row to its oldest stored state message). Such a row
-- names no issue: its event holds the interval's `from` and `until` and its `cause`, hole or cut.
--
-- events.issue_state_spans cuts each span of each issue of the project at each such interval: the
-- parts outside keep the span's value, and the part inside reads `unknown` (a phase's with no
-- role, a claim's with its role), so no value runs through an interval as if it had not changed,
-- and a `none` span gives the interval's part as `unknown` too. A slot is the exception, as
-- events.stage_visits, which this migration leaves as it is, reads every slot span as a slot held:
-- a held slot's part inside is a span of value `none`, so an issue whose only held slot lies inside
-- an interval still has a slot span and its phase's parts outside, which meet no held slot, start no
-- visit (as without the interval); a none slot span gives no part, so an issue that never held a
-- slot keeps no slot span and its phase's visit starts at its entry. A span that meets no interval
-- is the span as before, byte for byte. events.issue_intervals gives each
-- moment of such an interval that no stage visit or open ask covers as kind and segment
-- `unknown`, detail the cause, ranked where the state lane's first claim ranks (3), and a stage
-- visit's state there reads `unknown`. events.stage_visits reads the spans as before, so a phase
-- visit across an interval is two visits around it, and the interval is in neither.
-- events.state_unknown_intervals keeps the intervals, and events.timeline_changes takes every issue
-- of the project at the insert of such a row, and of each project whose rows the migration copies,
-- so the stored timeline computes those issues again. Each other rule of the two views is as
-- 20261222061856_design_gate_stepless writes it; their _public twins read them (SELECT *).

-- The intervals of a project whose daemon state no source holds, one row each, from the history
-- load's rows of kind `unknown` (deployment `fill`, no issue), kept apart from the state lane's
-- table so that each read of one issue's spans joins a table of a few rows rather than reading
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


-- Each span of a Legion daemon's state of an issue, as 20261222061856_design_gate_stepless writes
-- it, cut at each unknown interval of the issue's project.
CREATE OR REPLACE VIEW events.issue_state_spans
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Tuple(String, String, String, String, DateTime64(3, \'UTC\'), Nullable(DateTime64(3, \'UTC\')), UInt8)' AS piece_row
SELECT project, issue_key, p.1 AS field, p.2 AS role, p.3 AS step, p.4 AS value, p.5 AS started_at, p.6 AS ended_at
FROM (
    SELECT project, issue_key,
        -- A span's parts around the intervals it meets (over, sorted and disjoint), each with its
        -- value, and its part inside each of them, `unknown`. A held slot's part inside is a span of
        -- the null slot value, `none`, kept (the last element): events.stage_visits reads every slot
        -- span, whatever its value, as a slot held, so an issue that held a slot keeps one slot span
        -- or more and no part inside meets a phase's part outside; a none slot span gives none.
        arrayConcat(
            arrayFilter(x -> ifNull(x.6, no_end) > x.5,
                arrayMap(k -> CAST((s.1, s.2, s.3, s.4, if(k = 1, s.5, greatest(s.5, over[k - 1].2)),
                        if(k <= length(over), toNullable(least(ifNull(s.6, no_end), over[k].1)), s.6), 0), piece_row),
                    range(1, length(over) + 2))),
            arrayMap(h -> CAST((s.1, if(s.1 = 'phase', '', s.2), s.3, if(s.1 = 'slot', 'none', 'unknown'), greatest(s.5, h.1),
                    if(ifNull(s.6, no_end) <= h.2, s.6, toNullable(h.2)), s.1 = 'slot'), piece_row),
                arrayFilter(h -> s.1 != 'slot' OR s.4 = 'held', over))) AS pieces
    FROM (
        SELECT project, issue_key, s, arrayFilter(h -> h.1 < ifNull(s.6, no_end) AND h.2 > s.5, holes) AS over
        FROM (
            SELECT project, issue_key, spans, holes
            FROM (
    -- 20261222061856's span rule in its own text and indent, which a control changes by that text.
    SELECT project, issue_key,
        arrayMap((x, i) -> (x.1, x.2, x.3, x.4, x.5,
                if(arrayExists((y, j) -> j > i AND ((y.1 = x.1 AND y.6 = x.6 AND y.3 = x.3)
                        OR (x.1 = 'designGate' AND ((y.1 = 'designGate' AND y.3 = '') OR (y.1 = 'phase' AND y.4 = 'done')))),
                        starts, arrayEnumerate(starts)),
                    toNullable(arrayFirst((y, j) -> j > i AND ((y.1 = x.1 AND y.6 = x.6 AND y.3 = x.3)
                        OR (x.1 = 'designGate' AND ((y.1 = 'designGate' AND y.3 = '') OR (y.1 = 'phase' AND y.4 = 'done')))),
                        starts, arrayEnumerate(starts)).5),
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
            ) AS i
            LEFT JOIN (
                -- Each project's intervals, sorted and merged where they meet or overlap.
                SELECT project,
                    arrayFold((acc, h) -> if(empty(acc) OR h.1 > acc[-1].2, arrayPushBack(acc, h),
                            arrayPushBack(arrayPopBack(acc), (acc[-1].1, greatest(acc[-1].2, h.2)))),
                        arraySort(x -> x.1, groupArray((from_at, until_at))),
                        CAST([], 'Array(Tuple(DateTime64(3, \'UTC\'), DateTime64(3, \'UTC\')))')) AS holes
                FROM events.state_unknown_intervals FINAL
                WHERE until_at > from_at
                GROUP BY project
            ) AS u USING (project)
        )
        ARRAY JOIN spans AS s
    )
)
ARRAY JOIN pieces AS p
WHERE (p.4 != 'none' OR p.7 = 1) AND (p.6 IS NULL OR p.6 > p.5);

-- Each issue's open time cut into the segments of its work, as 20261222061856_design_gate_stepless
-- writes it, with each unknown interval of the issue's project a claim of rank 3, kind and segment
-- `unknown`.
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
                        arrayMap(h -> CAST((h.1, h.2, 3, 'unknown', 'unknown', '', concat('unknown/', h.3), h.3), claim_row), holes)) AS part_claims,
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
