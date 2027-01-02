-- A step counts in an issue's visits if the daemon of the issue's own project, or no session, wrote its first event.
-- A reader of the project's board may not see the project of any other daemon, so its step has no place in the figures.
CREATE OR REPLACE VIEW events.stage_visit_lists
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
    'Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), end_record String, session String, sessions Array(String), model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64), handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, \'UTC\')), handoff_ids Array(String), wait_at Array(DateTime64(3, \'UTC\')), waits_for Array(Array(String)), checks Array(Tuple(at DateTime64(3, \'UTC\'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool))))' AS visit_row,
    'Tuple(at DateTime64(3, \'UTC\'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool))' AS check_row
SELECT project, issue_key, issue_type, issue_done, claims, comment_list, visits,
    -- Each visit's number among the issue's visits of its stage, in start order; a check run's
    -- among the check runs of its stage and check project, so that the public twin, which
    -- leaves out a check run of a private project's check, moves no other visit's number.
    arrayEnumerateUniq(arrayMap(y -> (y.stage, if(startsWith(y.vid, 'check/'), concat('check/', splitByChar('-', y.checks[1].check_issue)[1]), '')),
        visits)) AS numbers,
    as_of
FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
            -- A visit with no start takes its place at its end, else at its first wait.
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                arrayConcat(checked_rows, check_runs)) AS visits
        FROM (
        -- Each visit with the check results that joined it, and the check runs. The visits the
        -- records give (found, from unsorted_visits), and the visit each result joins
        -- (check_matches), are each computed a level below what reads them, so that ClickHouse
        -- names and computes them once. A visit's results come from one sort of all the results by
        -- visit, cut before each visit's own row (its second value 0), and a run's from one sort by
        -- run, cut before the run's first result (n is 1), the runs in the order of those.
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
            arrayMap((x, joined) -> CAST((x.vid, x.stage, x.start_record, x.started_at, x.ended_at, x.end_record, x.session, x.sessions,
                    x.model, x.attempt, x.slug, x.exit_code, x.comment_ids, x.step_id, x.result, x.returned_to,
                    x.handoff_id, x.handoff_phase, x.handoff_at, x.handoff_ids, x.wait_at, x.waits_for,
                    arrayMap(r -> r.3, arrayPopFront(joined))),
                visit_row),
                found, arraySplit(r -> r.2 = 0, arraySort(r -> (r.1, r.2), arrayConcat(
                    arrayMap(k -> (k, toUInt32(0), defaultValueOfTypeName(check_row)), arrayEnumerate(found)),
                    arrayFilter(r -> r.1 > 0, arrayMap((c, m, i) -> (toUInt32(m), i, c), checks, check_matches, arrayEnumerate(checks))))))) AS checked_rows,
            -- The results that joined no visit are check runs: those of one session, role, revision
            -- and check project (the check's issue key's prefix before the `-`) are a visit of
            -- their own, which the last of them ends.
            arrayFilter((c, m) -> m = 0, checks, check_matches) AS loose_checks,
            arrayMap(c -> (c.session, c.stage, c.commit, splitByChar('-', c.check_issue)[1]), loose_checks) AS run_of,
            arrayMap(rows -> arrayMap(x -> x.4, rows), arraySort(rows -> rows[1].3, arraySplit(x -> x.2 = 1, arraySort(x -> (x.1, x.2),
                arrayMap((c, r, n, i) -> (r, n, i, c), loose_checks, run_of, arrayEnumerateUniq(run_of), arrayEnumerate(loose_checks)))))) AS runs,
            arrayMap(r -> CAST((concat('check/', r[1].id), if(r[1].stage = '', 'check', r[1].stage), 'missing', NULL, toNullable(r[-1].at), 'check',
                    r[1].session, arrayFilter(s -> s != '', [r[1].session]), if(r[1].session = '', '', arrayFirst(l -> l.session = r[1].session, launches).model),
                    NULL, '', NULL, [], '', '', NULL, '', '', NULL, [], [], [], r),
                visit_row),
                runs) AS check_runs
        FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks, found,
            -- The visit each check result joins: the newest that has started and has not ended when
            -- it is recorded, of its role and of its session or of none, or of its own session where
            -- it holds no role; 0 for none. It reads the four fields of the visits that the rule names,
            -- not the visits: ClickHouse copies what the inner lambda reads once for each result.
            arrayMap(c -> arrayLastIndex((started_at, ended_at, stage, session) -> started_at IS NOT NULL AND started_at <= c.at AND c.at <= ifNull(ended_at, as_of)
                    AND if(c.stage = '', c.session != '' AND session = c.session,
                        stage = c.stage AND (session = '' OR c.session = '' OR session = c.session)),
                found.started_at, found.ended_at, found.stage, found.session), checks) AS check_matches
        FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks,
            -- The visits the issue's records give, in the order of their starts.
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                unsorted_visits) AS found
        FROM (
            -- An issue's visits, before their order, in one lambda over its record visits (record_list)
            -- and its hand-offs (handoffs), whose body binds each part once (arrayMap(v -> ..., [part])[1]):
            -- matches, the visit each hand-off joins; joined, each record visit's hand-offs; loose, the
            -- hand-offs that joined none; record_rows; chains; session_ends; and each chain's visit.
            -- ClickHouse names the result by the text of each array the lambda reads, once. A visit's
            -- check results join it a level above (check_matches), so here its checks are none.
            SELECT project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks,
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
                                    arrayMap(g -> g.at, arrayFilter(g -> notEmpty(g.waits), c)), arrayMap(g -> g.waits, arrayFilter(g -> notEmpty(g.waits), c)), []),
                                visit_row),
                                    [arrayFirst(l -> l.session = h.session AND l.at <= h.at, launches)], [arrayFirst(r -> r.session = h.session AND r.at < h.at, records)],
                                    [arrayFirst(p -> p.session = h.session AND p.at > pe AND p.at <= h.at, prompts)])[1],
                                [c[1]], [arrayFilter(g -> empty(g.waits), c)])[1],
                                chains,
                                arrayMap(c -> arrayMax(arrayConcat([no_time], arrayMap(e -> e.at, arrayFilter(e -> e.session = c[1].session AND e.at < c[1].at, session_ends)))),
                                    chains))),
                        -- Each session's ends: those of the record visits that hold it (`sessions`, the
                        -- visit's own and its joined hand-offs', so a phase visit too) and its loose
                        -- hand-offs' that name no wait.
                        [arrayConcat(
                            arrayFlatten(arrayMap(x -> arrayMap(s -> CAST((s, assumeNotNull(x.ended_at)), session_at_row), x.sessions),
                                arrayFilter(x -> notEmpty(x.sessions) AND x.ended_at IS NOT NULL, record_rows))),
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
                                arrayMap(h -> h.at, arrayFilter(h -> notEmpty(h.waits), j)), arrayMap(h -> h.waits, arrayFilter(h -> notEmpty(h.waits), j)), []),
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
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records, checks,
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
                SELECT project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records, steps, phases, slots, checks,
                    -- Each launch, from its Stage started comment (s): the Stage ended comment that ends it (e,
                    -- the launch's first at or after its start), and its records: s, e and each later Stage
                    -- ended of the launch before the launch's next start (n), which a return's Record line
                    -- can name (the fill's later_ends). Of the Stage started comments of one launch and one
                    -- session, the first makes the launch and the others are neither a launch nor any
                    -- launch's next start (launch_starts): a launch posted twice.
                    arrayMap(s -> arrayMap((e, n) -> CAST((concat('comment/', s.id), s.stage, 'stage_started', s.at,
                            if(e.id = '', NULL, toNullable(e.at)), if(e.id = '', '', 'stage_ended'),
                            s.session, s.model, toUInt8OrNull(extract(s.launch, '-r([0-9]+)$')), s.launch, toInt32OrNull(e.exit),
                            arrayFilter(c -> c != '', arrayConcat([s.id, e.id],
                                arrayMap(x -> x.id, arrayFilter(x -> e.id != '' AND x.kind = 'end' AND x.launch = s.launch AND x.id != e.id
                                    AND x.at >= e.at AND (n.id = '' OR x.at < n.at), comment_list)))),
                            '', '', NULL),
                        start_row),
                        [arrayFirst(x -> x.kind = 'end' AND x.launch = s.launch AND x.at >= s.at, comment_list)],
                        [arrayFirst(y -> y.launch = s.launch AND y.at > s.at AND (s.session = '' OR y.session != s.session), launch_starts)])[1],
                        arrayFilter((c, k) -> c.kind = 'start' AND (c.session = '' OR k = 1), comment_list,
                            arrayEnumerateUniq(arrayMap(c -> (c.kind, c.launch, c.session), comment_list))) AS launch_starts) AS launch_rows,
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
                        max(issue_done) AS issue_done,
                        arraySort(x -> (x.at, x.id), groupArrayArray(checks)) AS checks
                    FROM (
                        SELECT project, issue_key,
                            -- A comment's time is its post's, but a farm runner's recovery post of a Stage
                            -- started comment (its own post failed) gives its launch's: the earlier of the
                            -- post and its `Launched at:` line, where that line is one RFC 3339 UTC time.
                            groupArrayIf(CAST((if(startsWith(head, 'Stage started: ')
                                        AND position(body, '\nPosted by tools/vm/farm-runner.py: the launcher started this stage and its own post of this comment failed.') > 0,
                                    least(issued_at, ifNull(parseDateTime64BestEffortOrNull(
                                        extract(body, '(?m)^Launched at: ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\\.[0-9]{1,9})?Z)$'), 3, 'UTC'), issued_at)),
                                    issued_at), id,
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
                            false AS issue_done,
                            CAST([], concat('Array(', check_row, ')')) AS checks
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
                            [], [], [], [], [], [], '', false, []
                        FROM (
                            SELECT project, issue_key, step_id, record, JSONExtractString(record, 'kind') AS kind
                            FROM (
                                SELECT project, issue_key, JSONExtractString(payload, 'id') AS step_id, argMax(payload, event_id) AS record
                                FROM events.dispatch_records FINAL
                                WHERE issue_key != '' AND type = 'step.recorded'
                                GROUP BY project, issue_key, step_id
                                HAVING argMin(actor_kind, event_id) != 'session' OR argMin(actor_id, event_id) = concat('legion-daemon:', project)
                            )
                            WHERE step_id != '' AND kind IN ('step', 'merge')
                        )
                        GROUP BY project, issue_key
                        UNION ALL
                        SELECT project, issue_key, [], [], [], [],
                            groupArrayIf(CAST((started_at, ended_at, value, role), phase_row), field = 'phase'),
                            groupArrayIf(CAST((started_at, ended_at), slot_row), field = 'slot'),
                            groupArrayIf(CAST((role, value, started_at, ended_at), claim_row), field = 'claim'),
                            [], [], [], '', false, []
                        FROM events.issue_state_spans
                        GROUP BY project, issue_key
                        UNION ALL
                        -- Each worker's launches, and the first prompt of each delivery that was not refused: a
                        -- delivery each of whose sends a refusal names, or whose result is an error other than
                        -- a timeout or a closed connection, was not delivered (the worker lane's contract).
                        SELECT project, issue_key, [], [], [], [], [], [], [],
                            groupArrayIf(CAST((session, first_at, model), launch_row), lane_kind = 'launch'),
                            groupArrayIf(CAST((session, first_at), session_at_row), lane_kind = 'prompt' AND refused_sends < sends),
                            [], '', false, []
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
                            groupArray(CAST((session, first_at), session_at_row)), '', false, []
                        FROM (
                            SELECT project, issue_key, actor_id AS session, min(issued_at) AS first_at
                            FROM events.issue_facts FINAL
                            WHERE issue_key != '' AND actor_kind = 'session'
                            GROUP BY project, issue_key, session
                        )
                        GROUP BY project, issue_key
                        UNION ALL
                        -- The issue's type, '' where the store holds no issue event of it, and whether it is done.
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [], [], issue_type, status = 'done', []
                        FROM events.issue_lives
                        UNION ALL
                        -- The results recorded on the issue, each with whether a retraction withdrew it. A
                        -- result's stage is the role its session held on the issue, its session that of a
                        -- worker (the daemon's own writes name none).
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [], [], '', false,
                            arrayMap(x -> CAST((x.1, x.2, x.3, x.4, x.5, x.6, x.7, x.8, has(retracted, x.2), x.9, x.10, x.11), check_row), recorded)
                        FROM (
                            SELECT project, issue_key,
                                groupArrayIf((issued_at, result_id, toString(role),
                                    if(actor_kind = 'session' AND NOT startsWith(actor_id, 'legion-daemon:'), actor_id, ''),
                                    check_issue, check_id, commit_sha, toString(verdict), request_id, attempt_id, ran), type = 'result.recorded') AS recorded,
                                groupArrayIf(result_id, type = 'result.retracted') AS retracted
                            FROM events.check_results FINAL
                            WHERE issue_key != ''
                            GROUP BY project, issue_key
                        )
                    )
                    GROUP BY project, issue_key
                )
                )
            )
        )
        )
        )
        )
    )
SETTINGS optimize_and_compare_chain = 0;

-- A check/ visit holds the results of one check project. Another project's is not the reader's to count.
CREATE OR REPLACE VIEW events.issue_stage_figures
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, v.issue_type AS issue_type, v.stage AS stage,
    count() AS visits,
    countIf(v.open = 1) AS open_visits,
    sum(ifNull(v.minutes, 0)) AS minutes,
    countIf(v.return_row != '') AS send_backs,
    countIf(v.visit > 1) AS repeat_visits,
    sumIf(ifNull(v.minutes, 0), v.visit > 1) AS repeat_minutes,
    minIf(v.started_at, v.open = 1) AS open_since,
    max(r.computed_at) AS computed_at
FROM events.issue_timeline_rows AS r FINAL
ARRAY JOIN r.visits AS v
WHERE NOT startsWith(v.vid, 'check/') OR splitByChar('-', v.checks[1].check_issue)[1] = project
GROUP BY project, issue_key, issue_type, stage;
