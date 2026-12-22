-- A design gate's span ends at a stepless designGate change (INFRA-979; cybermonklabs/legion#11628).
-- A daemon before legion#11628 published a designGate change for each step of the gate (spec,
-- criteria), and events.issue_state_spans (20261222030000_issue_timeline) ended a step's span only
-- at the next change of the same step. From legion#11628 on, the daemon publishes designGate
-- changes that name no step: a `closed` when the owner's work start comes before the person's
-- approval and an `open` at the approval, or a single `open` at the work start when the approval
-- came first. So a step's `closed` that an older daemon queued would stay open for good once only
-- stepless changes come.
--
-- events.issue_state_spans now ends a designGate span, of any step, at the first of: the next
-- change of its own step, the next designGate change that names no step, and the issue's next move
-- of its phase to done, so a step's `closed` that no stepless change follows ends with the issue.
-- A stepless change's span has step '' and ends at the next stepless change or the move to done.
-- events.issue_intervals gives a stepless `closed` as a `design gate` wait whose ref is `gate`,
-- with no step after it, and its detail empty; a step's wait keeps `gate/<step>` and its step.
-- Each other rule of the two views is as the timeline migration writes it. The views'
-- _public twins read them (SELECT *) and are unchanged. The stored timeline
-- (events.issue_timeline_rows) holds each issue's segments as of its last refresh: an issue's next
-- change computes them again with these rules.

-- Each span of a Legion daemon's state of an issue, as 20261222030000_issue_timeline writes it,
-- but for a design gate's end: a designGate span ends at the next change of its own step, at the
-- next designGate change that names no step, or at the next move of the phase to done, whichever
-- comes first.
CREATE OR REPLACE VIEW events.issue_state_spans
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.1 AS field, s.2 AS role, s.3 AS step, s.4 AS value, s.5 AS started_at, s.6 AS ended_at
FROM (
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
)
ARRAY JOIN spans AS s
WHERE s.4 != 'none' AND (s.6 IS NULL OR s.6 > s.5);

-- Each issue's open time cut into the segments of its work, as 20261222030000_issue_timeline writes
-- it, but for a stepless design gate's ref: `gate`, where a step's is `gate/<step>`.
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
