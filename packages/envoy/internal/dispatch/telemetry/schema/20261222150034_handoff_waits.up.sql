-- A hand-off's waits inside its stage visit (INFRA-979 plan row 45): a worker's hand-off whose body
-- names what it waits for (`waits_for`), which Dispatch now carries on handoff.recorded, is a wait
-- inside the visit it joins, not the visit's end, as agent-infra's issue-stages-fill.py reads it
-- (its attach_handoff and waits_of). The stage visits also take two more of the fill's rules: a
-- step run and its overlapping launch are one visit, and a Stage ended comment with no exit code
-- ends its launch. REFERENCE.md says what each column holds.
--
-- Every statement can run again over what it made: ALTER ... IF NOT EXISTS, a MODIFY COLUMN to the
-- type it already has, CREATE OR REPLACE VIEW. The views keep the grants 20261222030000_issue_timeline
-- gave them, by name.

-- What a hand-off waits for: handoff.recorded's waits_for, sorted as the fill sorts it, empty for
-- every other event and for a hand-off that names no wait. An event stored before this column
-- reads empty: its payload is kept nowhere, and no Dispatch before this one wrote the field.
ALTER TABLE events.issue_facts
    ADD COLUMN IF NOT EXISTS waits_for Array(String)
        DEFAULT if(type = 'handoff.recorded', arraySort(JSONExtract(payload, 'waits_for', 'Array(String)')), [])
        AFTER asked_of;

-- The stored rows' visits gain events.stage_visits' two new last columns. A stored row of an
-- earlier refresh reads them empty until the refresh computes its issue again.
ALTER TABLE events.issue_timeline_rows
    MODIFY COLUMN visits Array(Tuple(issue_type String, issue_done Bool, stage String, visit UInt16, vid String,
        started_at Nullable(DateTime64(3, 'UTC')), start_record String, ended_at Nullable(DateTime64(3, 'UTC')), end_record String,
        open UInt8, minutes Nullable(Float64), age_minutes Nullable(Float64), session String, sessions Array(String), model String,
        attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), step_id String, result String, returned_to Nullable(Int64),
        handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, 'UTC')), return_row String,
        return_number Nullable(UInt16), return_reason String, return_at Nullable(DateTime64(3, 'UTC')), returned_to_stage String,
        working_source String, working_minutes Nullable(Float64), idle_minutes Nullable(Float64), starting_minutes Nullable(Float64),
        wait_at Array(DateTime64(3, 'UTC')), waits_for Array(Array(String))));

-- Each stage visit of each issue, as 20261222030000_issue_timeline's view of this name gives it,
-- with three changes, each the rule of agent-infra's issue-stages-fill.py. First, a hand-off that
-- names what it waits for (events.issue_facts' waits_for) is a wait inside the visit it joins or
-- makes, never its end. So:
--   - a visit ends at the last of its own end and the hand-offs that joined it naming no wait, and
--     stays open while neither has come; handoff_id, handoff_phase and handoff_at are the newest
--     such hand-off's, and handoff_ids holds every hand-off that joined it;
--   - a hand-off that joins no visit and names a wait makes a visit of its session and stage that
--     stays open: the session's next hand-offs of that stage that join no visit join it, each one
--     that names a wait as another wait, and the first that names none ends it, so the session's
--     next one after that makes the next visit. A hand-off that joins no visit and names no wait
--     is a visit of its own, which it ends, as before;
--   - wait_at and waits_for list the waiting hand-offs of the visit, oldest first, each with what
--     it waits for, as the fill's columns of these names do;
--   - a visit with no start takes its place among the issue's visits at its end, else at its first
--     wait.
-- Second, a Legion step run and a `Stage started` launch of the same stage and session whose
-- times overlap are one visit (the fill's merge_steps): each step run, in start order, takes the
-- first such launch, in start order, that no earlier step run took. The visit has the step run's
-- start, the later of the two ends (the step run's at a tie), the launch's name, exit code and
-- comments, the launch's model where it names one, its -r<n> where it has one, else the step
-- run's attempt, and the step run's result and return. Where the fill compares a launch's end with
-- its hand-offs counted, this compares the launch's own end.
-- Third, `Stage ended: <launch>, exit ` with no code is a Stage ended comment (the fill's ENDED,
-- `exit ?(\S*)`), whose exit code is NULL; and a launch's later Stage ended comments, before its
-- next start, are records of its visit, which a return's Record line can name (later_ends).
-- The rest of the rule, and why the view is written as it is, is as 20261222030000_issue_timeline
-- says above its view of this name.
--
-- What one read of one issue costs is the analysis and planning of this text, not its data: a few
-- milliseconds of execution against about a second of planning. ClickHouse names each expression by
-- the text of every expression it reads, through every level, and a lambda by the columns it
-- captures, so a large array that one expression reads in several places, or that a lambda
-- captures beside the arrays it maps, multiplies the name of everything above it, and each output
-- column repeats the name of the visits. So each large array is read once where it can be: one
-- lambda over the record visits and the hand-offs makes every visit, binding each part once
-- (arrayMap(v -> ..., [part])[1]) and deriving each visit's enders, first hand-off, launch, record
-- and prompt in its body; a fold reads the launches and the step runs as one array and keeps the
-- launches in its accumulator rather than capturing them; each launch's ends come from one lambda;
-- the chains come from one arraySplit, the visit numbers from arrayEnumerateUniq, the next stage
-- from a shifted array, each return mark from one indexOf, and the claim states' minutes from
-- claimed, read once by the select above it. Its name for one issue's stage column is about
-- 0.18 MB, against 3.4 MB for 20261222030000_issue_timeline's view and 187 MB for this one at its
-- first form (EXPLAIN actions = 1 of one column).
CREATE OR REPLACE VIEW events.stage_visits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64(0, 3, 'UTC') AS no_time,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Tuple(at DateTime64(3, \'UTC\'), id String, kind String, stage String, launch String, session String, model String, exit String, ret_number UInt16, ret_row String, record_comment String, record_handoff String, ret_reason String)' AS comment_row,
    'Tuple(at DateTime64(3, \'UTC\'), id String, phase String, stage String, session String, waits Array(String))' AS handoff_row,
    'Tuple(id String, stage String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), session String, model String, attempt Nullable(UInt8), result String, returned_to Nullable(Int64))' AS step_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), phase String, role String)' AS phase_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS slot_row,
    'Tuple(role String, state String, started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS claim_row,
    'Tuple(session String, at DateTime64(3, \'UTC\'), model String)' AS launch_row,
    'Tuple(session String, at DateTime64(3, \'UTC\'))' AS session_at_row,
    'Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, \'UTC\')), own_end Nullable(DateTime64(3, \'UTC\')), own_end_record String, session String, model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64))' AS start_row,
    'Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), end_record String, session String, sessions Array(String), model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64), handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, \'UTC\')), handoff_ids Array(String), wait_at Array(DateTime64(3, \'UTC\')), waits_for Array(Array(String)))' AS visit_row,
    'Tuple(marked Bool, ret_number UInt16, ret_row String, ret_reason String, ret_at Nullable(DateTime64(3, \'UTC\')))' AS return_mark
SELECT * EXCEPT (claimed, wait_at, waits_for),
    if(working_source = 'none', NULL, toNullable(claimed[1])) AS working_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[2])) AS idle_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[3])) AS starting_minutes,
    wait_at, waits_for
FROM (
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
    v.wait_at AS wait_at, v.waits_for AS waits_for
FROM (
    SELECT project, issue_key, issue_type, issue_done, claims, visits,
        arrayEnumerateUniq(arrayMap(y -> y.stage, visits)) AS numbers,
        -- The next visit's stage, '' after the last visit; each visit's place in the daemon's phase
        -- order where a phase starts it (planning 1 to merging 7, else 0), and the next visit's.
        arrayPopFront(arrayPushBack(arrayMap(y -> y.stage, visits), '')) AS next_stages,
        arrayMap(y -> if(y.start_record = 'phase', indexOf(['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'],
            splitByChar('/', y.vid)[2]), 0), visits) AS ranks,
        arrayPopFront(arrayPushBack(ranks, 0)) AS next_ranks,
        arrayFilter(c -> c.kind = 'return', comment_list) AS returns,
        -- The visit each return marks: the one whose record its Record line names, else the newest
        -- visit ended before it; 0 for none.
        arrayMap(x -> arrayFirstIndex(y -> (x.record_comment != '' AND has(y.comment_ids, x.record_comment))
            OR (x.record_handoff != '' AND has(y.handoff_ids, x.record_handoff)), visits), returns) AS named,
        arrayMap(x -> arrayMax(arrayConcat([no_time], arrayFilter(e -> e <= x.at, arrayMap(y -> ifNull(y.ended_at, no_time), visits)))), returns) AS last_ends,
        arrayMap((n, e) -> if(n > 0, n, if(e = no_time, 0, indexOf(arrayMap(y -> ifNull(y.ended_at, no_time), visits), e))), named, last_ends) AS return_targets,
        arrayMap(t -> if(t > 0, CAST((true, returns[t].ret_number, returns[t].ret_row, returns[t].ret_reason, returns[t].at), return_mark),
                CAST((false, 0, '', '', NULL), return_mark)),
            arrayMap(k -> indexOf(return_targets, k), arrayEnumerate(visits))) AS visit_returns
    FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
            -- A visit with no start takes its place at its end, else at its first wait.
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                unsorted_visits) AS visits
        FROM (
            -- An issue's visits, before their order, in one lambda over its record visits (record_list)
            -- and its hand-offs (handoffs), whose body binds each part once (arrayMap(v -> ..., [part])[1]):
            -- matches, the visit each hand-off joins; joined, each record visit's hand-offs; loose, the
            -- hand-offs that joined none; record_rows; chains; session_ends; and each chain's visit.
            -- ClickHouse names the result by the text of each array the lambda reads, once.
            SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
                arrayMap((record_list, handoffs) -> arrayMap(matches ->
                    arrayMap((joined, loose) -> arrayMap(record_rows -> arrayMap(chains -> arrayMap(session_ends ->
                        arrayConcat(record_rows,
                            -- The hand-offs that joined no visit make a visit of each chain (h its first hand-off,
                            -- e the one that names no wait), which e ends; it stays open while there is none. Its
                            -- start is the session's launch (l), first record (r) or prompt (p), as pe, the end of
                            -- the session's visit before the chain's first hand-off (no_time for none), says.
                            arrayMap((c, pe) -> arrayMap((h, e) -> arrayMap((l, r, p) -> CAST((concat('handoff/', h.id), h.stage,
                                    multiIf(h.session = '', 'missing', pe = no_time AND l.session != '', 'launch', pe = no_time AND r.session != '', 'first_record',
                                        pe != no_time AND p.session != '', 'prompt', 'missing'),
                                    multiIf(h.session = '', NULL, pe = no_time AND l.session != '', toNullable(l.at), pe = no_time AND r.session != '', toNullable(r.at),
                                        pe != no_time AND p.session != '', toNullable(p.at), NULL),
                                    if(empty(e), NULL, toNullable(e[1].at)), if(empty(e), '', 'handoff'), h.session, arrayFilter(s -> s != '', [h.session]),
                                    arrayFirst(x -> x.session = h.session, launches).model, NULL, '', NULL, [], '', '', NULL,
                                    if(empty(e), '', e[1].id), if(empty(e), '', e[1].phase), if(empty(e), NULL, toNullable(e[1].at)), arrayMap(g -> g.id, c),
                                    arrayMap(g -> g.at, arrayFilter(g -> notEmpty(g.waits), c)), arrayMap(g -> g.waits, arrayFilter(g -> notEmpty(g.waits), c))),
                                visit_row),
                                    [arrayFirst(l -> l.session = h.session AND l.at <= h.at, launches)], [arrayFirst(r -> r.session = h.session AND r.at < h.at, records)],
                                    [arrayFirst(p -> p.session = h.session AND p.at > pe AND p.at <= h.at, prompts)])[1],
                                [c[1]], [arrayFilter(g -> empty(g.waits), c)])[1],
                                chains,
                                arrayMap(c -> arrayMax(arrayConcat([no_time], arrayMap(e -> e.at, arrayFilter(e -> e.session = c[1].session AND e.at < c[1].at, session_ends)))),
                                    chains))),
                        -- Each session's ends: its record visits' and its loose hand-offs' that name no wait.
                        [arrayConcat(
                            arrayMap(x -> CAST((x.session, assumeNotNull(x.ended_at)), session_at_row), arrayFilter(x -> x.session != '' AND x.ended_at IS NOT NULL, record_rows)),
                            arrayMap(x -> CAST((x.session, x.at), session_at_row), arrayFilter(x -> x.session != '' AND empty(x.waits), loose)))])[1],
                        -- The hand-offs that joined no visit, by session and stage and then in time order, cut
                        -- into chains: a chain starts at its session's and stage's first such hand-off, or at
                        -- the one after a hand-off of theirs that named no wait, which ended the chain before.
                        -- A chain's first hand-off makes the visit, and the one that names no wait, its last,
                        -- ends it.
                        [arraySplit((x, p, n) -> n = 1 OR x.session != p.session OR x.stage != p.stage OR empty(p.waits),
                            arraySort(x -> (x.session, x.stage, x.at, x.id), loose),
                            arrayPopBack(arrayPushFront(arraySort(x -> (x.session, x.stage, x.at, x.id), loose), arraySort(x -> (x.session, x.stage, x.at, x.id), loose)[1])),
                            arrayEnumerate(loose))])[1],
                        -- A visit ends at the last of its own end and the hand-offs that joined it naming no wait
                        -- (e, the last of them at je); a hand-off that names a wait is a wait inside it.
                        [arrayMap((x, j) -> arrayMap(e -> arrayMap(je -> CAST((x.vid, x.stage, x.start_record, x.started_at,
                                if(je = no_time OR (x.own_end IS NOT NULL AND x.own_end >= je), x.own_end, toNullable(je)),
                                if(je = no_time OR (x.own_end IS NOT NULL AND x.own_end >= je), x.own_end_record, 'handoff'),
                                x.session, arrayDistinct(arrayFilter(s -> s != '', arrayConcat([x.session], arrayMap(h -> h.session, j)))),
                                x.model, x.attempt, x.slug, x.exit_code, x.comment_ids, x.step_id, x.result, x.returned_to,
                                if(empty(e), '', e[-1].id), if(empty(e), '', e[-1].phase), if(empty(e), NULL, toNullable(e[-1].at)), arrayMap(h -> h.id, j),
                                arrayMap(h -> h.at, arrayFilter(h -> notEmpty(h.waits), j)), arrayMap(h -> h.waits, arrayFilter(h -> notEmpty(h.waits), j))),
                            visit_row), [arrayMax(arrayConcat([no_time], arrayMap(h -> h.at, e)))])[1], [arrayFilter(h -> empty(h.waits), j)])[1],
                            record_list, joined)])[1],
                    [arrayMap(k -> arrayFilter((h, m) -> m = k, handoffs, matches), arrayEnumerate(record_list))],
                    [arrayFilter((h, m) -> m = 0, handoffs, matches)])[1],
                    -- The visit each hand-off joins: the newest of its stage that has started and no record of
                    -- its own has ended, of its session where both name one; 0 for none.
                    [arrayMap(h -> arrayLastIndex(x -> x.stage = h.stage AND x.started_at <= h.at AND (x.own_end IS NULL OR h.at <= x.own_end)
                        AND (x.session = '' OR h.session = '' OR x.session = h.session), record_list), handoffs)])[1],
                    [record_list], [handoffs])[1] AS unsorted_visits
            FROM (
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records,
                    arraySort(x -> (x.started_at, x.vid), arrayConcat(
                        -- The step runs, each in start order with the first launch, in start order, of its stage
                        -- and session whose time overlaps it and that no earlier step run took, as the fill's
                        -- merge_steps joins them, then each launch no step run took. A step run with its launch
                        -- has the step run's start, the later of the two ends (the step run's at a tie), and the
                        -- launch's name, exit code and records; the launch's model where it names one, and its
                        -- -r<n> where it has one, else the step run's attempt. One fold over the launches and then
                        -- the step runs: a launch waits in the fold's second list, a step run takes the first of
                        -- them it can, and the third list holds the launches taken.
                        arrayMap(a -> arrayConcat(a.1, arrayFilter(l -> NOT has(a.3, l.vid), a.2)),
                            [arrayFold((acc, x) -> if(x.start_record = 'step',
                                arrayMap(l -> if(l.vid = '', (arrayPushBack(acc.1, x), acc.2, acc.3),
                                        (arrayPushBack(acc.1, CAST((x.vid, x.stage, x.start_record, x.started_at,
                                                multiIf(x.own_end IS NULL, l.own_end, l.own_end IS NULL, x.own_end,
                                                    greatest(assumeNotNull(x.own_end), assumeNotNull(l.own_end))),
                                                multiIf(x.own_end IS NULL, l.own_end_record, l.own_end IS NULL, x.own_end_record,
                                                    assumeNotNull(x.own_end) >= assumeNotNull(l.own_end), x.own_end_record, l.own_end_record),
                                                x.session, if(l.model != '', l.model, x.model), ifNull(l.attempt, x.attempt),
                                                l.slug, l.exit_code, l.comment_ids, x.step_id, x.result, x.returned_to),
                                            start_row)), acc.2, arrayPushBack(acc.3, l.vid))),
                                    [arrayFirst(l -> l.stage = x.stage AND l.session = x.session AND l.started_at <= ifNull(x.own_end, no_end)
                                        AND x.started_at <= ifNull(l.own_end, no_end) AND NOT has(acc.3, l.vid), acc.2)])[1],
                                (acc.1, arrayPushBack(acc.2, x), acc.3)),
                            arrayConcat(launch_rows, step_rows),
                            CAST(([], [], []), concat('Tuple(Array(', start_row, '), Array(', start_row, '), Array(String))')))])[1],
                        -- A phase's visit starts when the issue first holds a slot in it.
                        arrayMap(p -> CAST((concat('phase/', p.phase, '/', toString(p.started_at)), p.role, 'phase',
                                if(empty(slots), p.started_at, arrayMin(arrayMap(s -> greatest(s.started_at, p.started_at),
                                    arrayFilter(s -> s.started_at < ifNull(p.ended_at, as_of) AND ifNull(s.ended_at, as_of) > p.started_at, slots)))),
                                p.ended_at, if(p.ended_at IS NULL, '', 'phase'), '', '', NULL, '', NULL, [], '', '', NULL),
                            start_row),
                            arrayFilter(p -> p.role != '' AND p.phase != 'retro' AND (p.phase = 'admitted' OR empty(steps))
                                AND (empty(slots) OR arrayExists(s -> s.started_at < ifNull(p.ended_at, as_of) AND ifNull(s.ended_at, as_of) > p.started_at, slots)),
                                phases)))) AS record_list
                FROM (
                -- Each launch and step run of the issue, a level below the visits.
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records, steps, phases, slots,
                    -- Each launch, from its Stage started comment (s): the Stage ended comment that ends it (e,
                    -- the launch's first at or after its start), and its records: s, e and each later Stage
                    -- ended of the launch before the launch's next start (n), which a return's Record line
                    -- can name (the fill's later_ends).
                    arrayMap(s -> arrayMap((e, n) -> CAST((concat('comment/', s.id), s.stage, 'stage_started', s.at,
                            if(e.id = '', NULL, toNullable(e.at)), if(e.id = '', '', 'stage_ended'),
                            s.session, s.model, toUInt8OrNull(extract(s.launch, '-r([0-9]+)$')), s.launch, toInt32OrNull(e.exit),
                            arrayFilter(c -> c != '', arrayConcat([s.id, e.id],
                                arrayMap(x -> x.id, arrayFilter(x -> e.id != '' AND x.kind = 'end' AND x.launch = s.launch AND x.id != e.id
                                    AND x.at >= e.at AND (n.id = '' OR x.at < n.at), comment_list)))),
                            '', '', NULL),
                        start_row),
                        [arrayFirst(x -> x.kind = 'end' AND x.launch = s.launch AND x.at >= s.at, comment_list)],
                        [arrayFirst(y -> y.kind = 'start' AND y.launch = s.launch AND y.at > s.at, comment_list)])[1],
                        arrayFilter(c -> c.kind = 'start', comment_list)) AS launch_rows,
                    arraySort(x -> (x.started_at, x.vid), arrayMap(s -> CAST((concat('step/', s.id), s.stage, 'step', s.started_at, s.ended_at,
                            if(s.ended_at IS NULL, '', 'step'), s.session, s.model, s.attempt, '', NULL, [], s.id, s.result, s.returned_to),
                        start_row),
                        steps)) AS step_rows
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
                                    if(startsWith(head, 'Stage ended: '), extract(head, '^Stage ended: (\\S+), exit ?\\S*$'),
                                        extract(head, '^Stage started: \\S+ (\\S+)')),
                                    extract(body, '(?m)^Session: (\\S+)'), extract(body, '(?m)^Model: (\\S+)'),
                                    extract(head, ', exit ?(\\S*)$'),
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
                                    if(actor_kind = 'session' AND NOT startsWith(actor_id, 'legion-daemon:'), actor_id, ''), waits_for),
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
                                record_id AS id, body, splitByChar('\n', body)[1] AS head, toString(phase) AS phase, record_id AS handoff_id, waits_for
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
)
ARRAY JOIN visits AS v, arrayEnumerate(visits) AS i, visit_returns AS r, next_stages AS next_stage, ranks AS rank,
    next_ranks AS next_rank
);

-- As 20261222030000_issue_timeline's view of this name, with one change: a visit that waits (an
-- open visit with a hand-off that names a wait, events.stage_visits' wait_at) is no stuck work, as
-- the fill's events.workflow_type_summary keeps it out of its stuck visits: open_visits and the
-- ages leave it out, and waiting_visits counts the open visits that wait, of issues not done.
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
    if(countIf(part = 'share') = 0, NULL, maxIf(value, part = 'share')) AS largest_share,
    countIf(part = 'waiting') AS waiting_visits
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
        AND v.open AND v.started_at IS NOT NULL AND NOT v.issue_done AND empty(v.wait_at)
    UNION ALL
    SELECT project, v.issue_type, 'waiting', until, 0, ''
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN visits AS v
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND v.open AND NOT v.issue_done AND notEmpty(v.wait_at)
    UNION ALL
    SELECT project, issue_type, 'share', until, share, concat(kind, ' ', segment)
    FROM events.stage_stats(issues = {issues:String}, since = since, until = until)
)
GROUP BY project, issue_type;

-- The public twins of the two views above, made again so that each carries its view's new columns.
CREATE OR REPLACE VIEW events.stage_visits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_visits
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_type_summaries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_type_summaries(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects);
