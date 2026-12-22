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
    if(working_source = 'none', NULL, toNullable(claimed[3])) AS starting_minutes,
    v.wait_at AS wait_at, v.waits_for AS waits_for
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
            -- A visit with no start takes its place at its end, else at its first wait.
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                arrayConcat(record_rows, loose_rows)) AS visits
        FROM (
            SELECT project, issue_key, issue_type, issue_done, claims, comment_list, record_list, handoffs, matches, launches, prompts, records,
                arrayMap(k -> arrayFilter((h, m) -> m = k, handoffs, matches), arrayEnumerate(record_list)) AS joined,
                -- Of the hand-offs that joined each visit, those that name no wait, which end it.
                arrayMap(j -> arrayFilter(h -> empty(h.waits), j), joined) AS joined_enders,
                arrayMap(j -> arrayMax(arrayConcat([no_time], arrayMap(h -> h.at, j))), joined_enders) AS joined_ends,
                -- A visit ends at the last of its own end and the hand-offs that joined it naming no wait.
                arrayMap((x, j, e, je) -> CAST((x.vid, x.stage, x.start_record, x.started_at,
                        if(je = no_time OR (x.own_end IS NOT NULL AND x.own_end >= je), x.own_end, toNullable(je)),
                        if(je = no_time OR (x.own_end IS NOT NULL AND x.own_end >= je), x.own_end_record, 'handoff'),
                        x.session, arrayDistinct(arrayFilter(s -> s != '', arrayConcat([x.session], arrayMap(h -> h.session, j)))),
                        x.model, x.attempt, x.slug, x.exit_code, x.comment_ids, x.step_id, x.result, x.returned_to,
                        if(empty(e), '', e[-1].id), if(empty(e), '', e[-1].phase), if(empty(e), NULL, toNullable(e[-1].at)), arrayMap(h -> h.id, j),
                        arrayMap(h -> h.at, arrayFilter(h -> notEmpty(h.waits), j)), arrayMap(h -> h.waits, arrayFilter(h -> notEmpty(h.waits), j))),
                    visit_row),
                    record_list, joined, joined_enders, joined_ends) AS record_rows,
                arrayFilter((h, m) -> m = 0, handoffs, matches) AS loose,
                -- The visit of its session and stage each hand-off that joined no visit belongs to:
                -- the count of the session's hand-offs of that stage before it, of those that joined
                -- no visit, that named no wait and so ended one. A chain's first hand-off makes the
                -- visit, and the one that names no wait, its last, ends it.
                arrayMap((h, n) -> (h.session, h.stage,
                        arrayCount(g -> g.session = h.session AND g.stage = h.stage AND empty(g.waits), arraySlice(loose, 1, n - 1))),
                    loose, arrayEnumerate(loose)) AS chain_of,
                arrayFilter(n -> indexOf(chain_of, chain_of[n]) = n, arrayEnumerate(loose)) AS firsts,
                arrayMap(n -> loose[n], firsts) AS heads,
                arrayMap(n -> arrayFilter((g, c) -> c = chain_of[n], loose, chain_of), firsts) AS chains,
                arrayMap(c -> arrayFilter(g -> empty(g.waits), c), chains) AS chain_enders,
                arrayConcat(
                    arrayMap(x -> CAST((x.session, assumeNotNull(x.ended_at)), session_at_row), arrayFilter(x -> x.session != '' AND x.ended_at IS NOT NULL, record_rows)),
                    arrayMap(x -> CAST((x.session, x.at), session_at_row), arrayFilter(x -> x.session != '' AND empty(x.waits), loose))) AS session_ends,
                arrayMap(h -> arrayMax(arrayConcat([no_time], arrayMap(e -> e.at, arrayFilter(e -> e.session = h.session AND e.at < h.at, session_ends)))),
                    heads) AS previous_ends,
                arrayMap(h -> arrayFirst(l -> l.session = h.session AND l.at <= h.at, launches), heads) AS launch_of,
                arrayMap(h -> arrayFirst(r -> r.session = h.session AND r.at < h.at, records), heads) AS record_of,
                arrayMap((h, pe) -> arrayFirst(p -> p.session = h.session AND p.at > pe AND p.at <= h.at, prompts), heads, previous_ends) AS prompt_of,
                -- The hand-offs that joined no visit make a visit of each chain, which the chain's
                -- hand-off that names no wait ends; it stays open while none has.
                arrayMap((h, c, e, pe, l, r, p) -> CAST((concat('handoff/', h.id), h.stage,
                        multiIf(h.session = '', 'missing', pe = no_time AND l.session != '', 'launch', pe = no_time AND r.session != '', 'first_record',
                            pe != no_time AND p.session != '', 'prompt', 'missing'),
                        multiIf(h.session = '', NULL, pe = no_time AND l.session != '', toNullable(l.at), pe = no_time AND r.session != '', toNullable(r.at),
                            pe != no_time AND p.session != '', toNullable(p.at), NULL),
                        if(empty(e), NULL, toNullable(e[1].at)), if(empty(e), '', 'handoff'), h.session, arrayFilter(s -> s != '', [h.session]),
                        arrayFirst(x -> x.session = h.session, launches).model, NULL, '', NULL, [], '', '', NULL,
                        if(empty(e), '', e[1].id), if(empty(e), '', e[1].phase), if(empty(e), NULL, toNullable(e[1].at)), arrayMap(g -> g.id, c),
                        arrayMap(g -> g.at, arrayFilter(g -> notEmpty(g.waits), c)), arrayMap(g -> g.waits, arrayFilter(g -> notEmpty(g.waits), c))),
                    visit_row),
                    heads, chains, chain_enders, previous_ends, launch_of, record_of, prompt_of) AS loose_rows
            FROM (
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records,
                    arraySort(x -> (x.started_at, x.vid), arrayConcat(
                        -- A step run with its launch: the step run's start, the later of the two ends (the step's
                        -- at a tie), and the launch's name, exit code and records; the launch's model where it
                        -- names one, and its -r<n> where it has one, else the step run's attempt.
                        arrayMap((x, k, l) -> if(k = 0, x, CAST((x.vid, x.stage, x.start_record, x.started_at,
                                multiIf(x.own_end IS NULL, l.own_end, l.own_end IS NULL, x.own_end, greatest(assumeNotNull(x.own_end), assumeNotNull(l.own_end))),
                                multiIf(x.own_end IS NULL, l.own_end_record, l.own_end IS NULL, x.own_end_record,
                                    assumeNotNull(x.own_end) >= assumeNotNull(l.own_end), x.own_end_record, l.own_end_record),
                                x.session, if(l.model != '', l.model, x.model), ifNull(l.attempt, x.attempt),
                                l.slug, l.exit_code, l.comment_ids, x.step_id, x.result, x.returned_to),
                            start_row)),
                            step_rows, step_launches, step_launch_rows),
                        arrayFilter((l, n) -> NOT has(step_launches, n), launch_rows, arrayEnumerate(launch_rows)),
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
                -- Each launch and step run of the issue, and the launch each step run takes, a level below
                -- the visits so that each is computed once, not again at each place that names it.
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records, steps, phases, slots,
                    arrayFilter(c -> c.kind = 'start', comment_list) AS starts,
                    arrayMap(s -> arrayFirst(e -> e.kind = 'end' AND e.launch = s.launch AND e.at >= s.at, comment_list), starts) AS start_ends,
                    -- A launch's records: its Stage started comment, the Stage ended comment that ends it, and
                    -- each later Stage ended of the launch before the launch's next start, which a return's
                    -- Record line can name (the fill's later_ends).
                    arrayMap(s -> arrayFirst(y -> y.kind = 'start' AND y.launch = s.launch AND y.at > s.at, comment_list), starts) AS next_starts,
                    arrayMap((s, e, n) -> arrayFilter(c -> c != '', arrayConcat([s.id, e.id],
                            arrayMap(x -> x.id, arrayFilter(x -> e.id != '' AND x.kind = 'end' AND x.launch = s.launch AND x.id != e.id
                                AND x.at >= e.at AND (n.id = '' OR x.at < n.at), comment_list)))),
                        starts, start_ends, next_starts) AS start_ids,
                    arrayMap((s, e, ids) -> CAST((concat('comment/', s.id), s.stage, 'stage_started', s.at,
                            if(e.id = '', NULL, toNullable(e.at)), if(e.id = '', '', 'stage_ended'),
                            s.session, s.model, toUInt8OrNull(extract(s.launch, '-r([0-9]+)$')), s.launch, toInt32OrNull(e.exit),
                            ids, '', '', NULL),
                        start_row),
                        starts, start_ends, start_ids) AS launch_rows,
                    arraySort(x -> (x.started_at, x.vid), arrayMap(s -> CAST((concat('step/', s.id), s.stage, 'step', s.started_at, s.ended_at,
                            if(s.ended_at IS NULL, '', 'step'), s.session, s.model, s.attempt, '', NULL, [], s.id, s.result, s.returned_to),
                        start_row),
                        steps)) AS step_rows,
                    -- A launch and a step run of the same stage and session whose times overlap are one visit,
                    -- as the fill's merge_steps makes them: each step run, in start order, takes the first
                    -- such launch, in start order, that no earlier step run took (0 for none).
                    arrayFold((taken, x) -> arrayPushBack(taken, toUInt64(arrayFirstIndex((l, n) -> l.stage = x.stage AND l.session = x.session
                            AND l.started_at <= ifNull(x.own_end, no_end) AND x.started_at <= ifNull(l.own_end, no_end) AND NOT has(taken, n),
                            launch_rows, arrayEnumerate(launch_rows)))),
                        step_rows, CAST([] AS Array(UInt64))) AS step_launches,
                    -- Each step run's launch, the empty row where it took none.
                    arrayMap(k -> launch_rows[k], step_launches) AS step_launch_rows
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
