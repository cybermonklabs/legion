CREATE OR REPLACE VIEW events.dispatch_records_for
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT 'authorized' AS audience, event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload
FROM events.dispatch_records FINAL
UNION ALL
SELECT DISTINCT 'public' AS audience, event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload
FROM events.dispatch_records_public_eligible;

CREATE OR REPLACE VIEW events.issue_events_by_audience
SQL SECURITY INVOKER AS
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
FROM (
    SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload
    FROM events.dispatch_records FINAL
    WHERE {audience:String} = 'authorized'
    UNION ALL
    SELECT DISTINCT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload
    FROM events.dispatch_records_public
    WHERE {audience:String} != 'authorized'
)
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

CREATE OR REPLACE VIEW events.issue_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_events_by_audience(audience = 'authorized');

CREATE OR REPLACE VIEW events.issue_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_events_by_audience(audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (source != 'github' OR ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
        AND repository NOT IN (SELECT repository FROM events.private_repositories)))
    AND (source != 'dispatch' OR kind NOT IN ('result.recorded', 'result.retracted')
        OR ref NOT IN (SELECT toString(event_id) FROM events.issue_facts
            WHERE type IN ('result.recorded', 'result.retracted')
                AND splitByChar('-', result_issue)[1] NOT IN (SELECT project_key FROM events.public_projects)));

CREATE OR REPLACE VIEW events.stage_visits_by_audience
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
    'Tuple(at DateTime64(3, \'UTC\'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool))' AS check_row,
    'Tuple(state String, id String, at Nullable(DateTime64(3, \'UTC\')))' AS next_row,
    'Array(Array(Tuple(visit UInt32, is_result UInt8, at DateTime64(3, \'UTC\'), id String, attempt_id String)))' AS next_rows,
    (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys,
    'Tuple(marked Bool, ret_number UInt16, ret_row String, ret_reason String, ret_at Nullable(DateTime64(3, \'UTC\')))' AS return_mark
SELECT * EXCEPT (claimed, wait_at, waits_for, handoff_ids, checks, next_check, public_next_check),
    if(working_source = 'none', NULL, toNullable(claimed[1])) AS working_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[2])) AS idle_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[3])) AS starting_minutes,
    wait_at, waits_for, handoff_ids, checks, next_check, public_next_check
FROM (
SELECT audience, project, issue_key, issue_type, issue_done,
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
    if(v.started_at IS NULL OR NOT work.1, 'none', 'claim') AS working_source,
    arrayMap(held -> held / 60000, work.2) AS claimed,
    v.wait_at AS wait_at, v.waits_for AS waits_for, v.handoff_ids AS handoff_ids, v.checks AS checks,
    nc AS next_check, pnc AS public_next_check
FROM (
    SELECT audience, project, issue_key, issue_type, issue_done, visits,
        arraySort(x -> x.1, arrayConcat(
            arrayMap((a, b, y) -> (a.1, b.3 - a.4 > 0 OR arrayExists(c -> c.role = y.stage
                    AND c.started_at < ifNull(y.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(y.started_at), disordered_claims),
                    arrayMap((late, early, states) -> late - early + arraySum(arrayMap(c -> if(c.role = y.stage AND has(states, c.state)
                            AND c.started_at < ifNull(y.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(y.started_at),
                            dateDiff('millisecond', greatest(c.started_at, assumeNotNull(y.started_at)), least(ifNull(c.ended_at, as_of), ifNull(y.ended_at, as_of))), 0),
                        disordered_claims)),
                        b.5, a.5, [['working'], ['registered', 'ready', 'idle'], ['queued', 'launch_uncertain', 'launching', 'shim_connected']])),
                arraySort(x -> x.1, arrayFilter(x -> x.2 = 1, work_marks)), arraySort(x -> x.1, arrayFilter(x -> x.2 = 2, work_marks)),
                arrayFilter((y, ok) -> ok, visits, ordered_visits)),
            arrayMap((y, j) -> (toUInt32(j), y.started_at IS NOT NULL AND arrayExists(c -> c.role = y.stage
                    AND c.started_at < ifNull(y.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(y.started_at), claims),
                    arrayMap(states -> arraySum(arrayMap(c -> if(c.role = y.stage AND has(states, c.state)
                            AND c.started_at < ifNull(y.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(y.started_at),
                            dateDiff('millisecond', greatest(c.started_at, assumeNotNull(y.started_at)), least(ifNull(c.ended_at, as_of), ifNull(y.ended_at, as_of))), 0),
                        claims)),
                        [['working'], ['registered', 'ready', 'idle'], ['queued', 'launch_uncertain', 'launching', 'shim_connected']])),
                arrayFilter((y, ok) -> NOT ok AND y.started_at IS NOT NULL, visits, ordered_visits),
                arrayFilter((j, y, ok) -> NOT ok AND y.started_at IS NOT NULL, arrayEnumerate(visits), visits, ordered_visits)),
            arrayMap(j -> (toUInt32(j), false, [toInt64(0), 0, 0]),
                arrayFilter((j, y) -> y.started_at IS NULL, arrayEnumerate(visits), visits)))) AS visit_work_ordered,
        arrayMap(x -> (x.2, x.3), visit_work_ordered) AS visit_work,
        arrayEnumerateUniq(arrayMap(y -> (y.stage, if(startsWith(y.vid, 'check/'), concat('check/', splitByChar('-', y.checks[1].check_issue)[1]), '')),
            visits)) AS numbers,
        arrayMap(y -> NOT startsWith(y.vid, 'check/'), visits) AS not_check_runs,
        arrayReverseFill((s, m) -> m, arrayPopFront(arrayPushBack(arrayMap(y -> y.stage, visits), '')),
            arrayPopFront(arrayPushBack(not_check_runs, 1))) AS next_stages,
        arrayMap(y -> if(y.start_record = 'phase', indexOf(['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'],
            splitByChar('/', y.vid)[2]), 0), visits) AS ranks,
        arrayReverseFill((r, m) -> m, arrayPopFront(arrayPushBack(ranks, 0)), arrayPopFront(arrayPushBack(not_check_runs, 1))) AS next_ranks,
        arrayFilter(c -> c.kind = 'return', comment_list) AS returns,
        arrayMap(x -> arrayFirstIndex(y -> (x.record_comment != '' AND has(y.comment_ids, x.record_comment))
            OR (x.record_handoff != '' AND has(y.handoff_ids, x.record_handoff)), visits), returns) AS named,
        arrayMap(y -> if(startsWith(y.vid, 'check/'), no_time, ifNull(y.ended_at, no_time)), visits) AS return_ends,
        arrayMap(x -> arrayMax(arrayConcat([no_time], arrayFilter(e -> e <= x.at, return_ends))), returns) AS last_ends,
        arrayMap((n, e) -> if(n > 0, n, if(e = no_time, 0, indexOf(return_ends, e))), named, last_ends) AS return_targets,
        arrayMap(t -> if(t > 0, CAST((true, returns[t].ret_number, returns[t].ret_row, returns[t].ret_reason, returns[t].at), return_mark),
                CAST((false, 0, '', '', NULL), return_mark)),
            arrayMap(k -> indexOf(return_targets, k), arrayEnumerate(visits))) AS visit_returns,
        arrayFlatten(arrayMap(y -> y.checks, visits)) AS issue_checks,
        arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit), arrayFilter(c -> c.commit != '', y.checks))), visits) AS next_keys,
        arraySort(e -> (e.1, e.2, e.3), arrayConcat(
            arrayMap((c, n) -> ((c.check_issue, c.check, c.commit), c.at, -toInt64(n), c.id, c.attempt_id),
                issue_checks, arrayEnumerateUniq(arrayMap(c -> (c.check_issue, c.check, c.commit, c.at), issue_checks))),
            arrayFlatten(arrayMap((ended, ks, j) -> arrayMap(k -> (k, ended, toInt64(j), '', ''), ks),
                arrayMap(y -> ifNull(y.ended_at, no_end), visits), next_keys, arrayEnumerate(visits))))) AS next_sweep,
        CAST(arrayMap(rows -> arrayPopFront(rows), arraySplit(x -> x.2 = 0, arraySort(x -> (x.1, x.2, x.3), arrayConcat(
            arrayMap(j -> (j, toUInt8(0), no_time, '', ''), arrayEnumerate(visits)),
            arrayFlatten(arrayMap((e, n) -> arrayWithConstant(if(e.3 > 0 AND n.3 < 0 AND n.1 = e.1, least(-n.3, 2), 0),
                    (toUInt32(greatest(e.3, 0)), toUInt8(1), n.2, n.4, n.5)),
                next_sweep, arrayReverseFill(e -> e.3 < 0, next_sweep))))))), next_rows) AS next_candidates,
        arrayMap((y, ks, cs) -> multiIf(y.ended_at IS NULL, CAST(('open', '', NULL), next_row), empty(ks), CAST(('no_head', '', NULL), next_row),
                empty(cs), CAST(('none', '', NULL), next_row), length(cs) > 1 AND cs[2].at = cs[1].at, CAST(('ambiguous', '', NULL), next_row),
                CAST(('linked', if(cs[1].attempt_id != '', cs[1].attempt_id, cs[1].id), toNullable(cs[1].at)), next_row)),
            visits, next_keys, next_candidates) AS next_checks,
        arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), issue_checks) AS public_issue_checks,
        arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit),
            arrayFilter(c -> c.commit != '' AND has(public_keys, splitByChar('-', c.check_issue)[1]), y.checks))), visits) AS public_next_keys,
        arraySort(e -> (e.1, e.2, e.3), arrayConcat(
            arrayMap((c, n) -> ((c.check_issue, c.check, c.commit), c.at, -toInt64(n), c.id, c.attempt_id),
                public_issue_checks, arrayEnumerateUniq(arrayMap(c -> (c.check_issue, c.check, c.commit, c.at), public_issue_checks))),
            arrayFlatten(arrayMap((ended, ks, j) -> arrayMap(k -> (k, ended, toInt64(j), '', ''), ks),
                arrayMap(y -> ifNull(y.ended_at, no_end), visits), public_next_keys, arrayEnumerate(visits))))) AS public_next_sweep,
        CAST(arrayMap(rows -> arrayPopFront(rows), arraySplit(x -> x.2 = 0, arraySort(x -> (x.1, x.2, x.3), arrayConcat(
            arrayMap(j -> (j, toUInt8(0), no_time, '', ''), arrayEnumerate(visits)),
            arrayFlatten(arrayMap((e, n) -> arrayWithConstant(if(e.3 > 0 AND n.3 < 0 AND n.1 = e.1, least(-n.3, 2), 0),
                    (toUInt32(greatest(e.3, 0)), toUInt8(1), n.2, n.4, n.5)),
                public_next_sweep, arrayReverseFill(e -> e.3 < 0, public_next_sweep))))))), next_rows) AS public_next_candidates,
        arrayMap((y, ks, cs) -> multiIf(y.ended_at IS NULL, CAST(('open', '', NULL), next_row), empty(ks), CAST(('no_head', '', NULL), next_row),
                empty(cs), CAST(('none', '', NULL), next_row), length(cs) > 1 AND cs[2].at = cs[1].at, CAST(('ambiguous', '', NULL), next_row),
                CAST(('linked', if(cs[1].attempt_id != '', cs[1].attempt_id, cs[1].id), toNullable(cs[1].at)), next_row)),
            visits, public_next_keys, public_next_candidates) AS public_next_checks
    FROM (
    SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, visits, ordered_visits, disordered_claims,
        arrayFilter(x -> x.2 IN (1, 2), arrayMap((e, starts, ends, h1, h2, h3) -> (e.4, e.3, starts, ends, [h1, h2, h3]), work_sweep,
            arrayCumSum(arrayMap(e -> toInt64(e.3 = 3), work_sweep)), arrayCumSum(arrayMap(e -> toInt64(e.3 = 0), work_sweep)),
            work_held[1], work_held[2], work_held[3])) AS work_marks
    FROM (
    SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, visits, ordered_visits, disordered_claims, work_sweep,
        arrayMap(g -> arrayMap((t, n, s) -> t * n + s, work_ms,
                arrayCumSum(arrayMap(e -> if(e.5 = g, multiIf(e.3 = 3, 1, e.3 = 0, -1, 0), 0), work_sweep)),
                arrayCumSum(arrayMap((e, t) -> if(e.5 = g, multiIf(e.3 = 3, -t, e.3 = 0, t, 0), 0), work_sweep, work_ms))),
            [1, 2, 3]) AS work_held
    FROM (
    SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, visits, ordered_visits, disordered_claims, work_sweep,
        arrayMap(e -> toUnixTimestamp64Milli(e.2), work_sweep) AS work_ms
    FROM (
    SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, visits, ordered_visits,
        arraySort(e -> (e.1, e.2, e.3), arrayConcat(
            arrayMap((c, g) -> (c.role, ifNull(c.ended_at, as_of), toUInt8(0), toUInt32(0), g),
                arrayFilter((c, ok) -> ok, claims, ordered_claims), arrayFilter((g, ok) -> ok, claim_groups, ordered_claims)),
            arrayMap((c, g) -> (c.role, c.started_at, toUInt8(3), toUInt32(0), g),
                arrayFilter((c, ok) -> ok, claims, ordered_claims), arrayFilter((g, ok) -> ok, claim_groups, ordered_claims)),
            arrayMap((y, j) -> (y.stage, assumeNotNull(y.started_at), toUInt8(1), toUInt32(j), toUInt8(0)),
                arrayFilter((y, ok) -> ok, visits, ordered_visits), arrayFilter((j, ok) -> ok, arrayEnumerate(visits), ordered_visits)),
            arrayMap((y, j) -> (y.stage, ifNull(y.ended_at, as_of), toUInt8(2), toUInt32(j), toUInt8(0)),
                arrayFilter((y, ok) -> ok, visits, ordered_visits), arrayFilter((j, ok) -> ok, arrayEnumerate(visits), ordered_visits)))) AS work_sweep,
        arrayFilter((c, ok) -> NOT ok, claims, ordered_claims) AS disordered_claims
    FROM (
    SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, visits,
        arrayMap(s -> multiIf(s = 'working', 1, s IN ('registered', 'ready', 'idle'), 2,
            s IN ('queued', 'launch_uncertain', 'launching', 'shim_connected'), 3, 0), arrayMap(c -> c.state, claims)) AS claim_groups,
        arrayMap(c -> c.started_at <= ifNull(c.ended_at, as_of), claims) AS ordered_claims,
        arrayMap(y -> y.started_at IS NOT NULL AND assumeNotNull(y.started_at) < ifNull(y.ended_at, as_of), visits) AS ordered_visits
    FROM (
        SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list,
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                arrayConcat(checked_rows, check_runs)) AS visits
        FROM (
        SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list,
            arrayMap((x, joined) -> CAST((x.vid, x.stage, x.start_record, x.started_at, x.ended_at, x.end_record, x.session, x.sessions,
                    x.model, x.attempt, x.slug, x.exit_code, x.comment_ids, x.step_id, x.result, x.returned_to,
                    x.handoff_id, x.handoff_phase, x.handoff_at, x.handoff_ids, x.wait_at, x.waits_for,
                    arrayMap(r -> r.3, arrayPopFront(joined))),
                visit_row),
                found, arraySplit(r -> r.2 = 0, arraySort(r -> (r.1, r.2), arrayConcat(
                    arrayMap(k -> (k, toUInt32(0), defaultValueOfTypeName(check_row)), arrayEnumerate(found)),
                    arrayFilter(r -> r.1 > 0, arrayMap((c, m, i) -> (toUInt32(m), i, c), checks, check_matches, arrayEnumerate(checks))))))) AS checked_rows,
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
        SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks, found,
            arrayMap(c -> arrayLastIndex((started_at, ended_at, stage, session) -> started_at IS NOT NULL AND started_at <= c.at AND c.at <= ifNull(ended_at, as_of)
                    AND if(c.stage = '', c.session != '' AND session = c.session,
                        stage = c.stage AND (session = '' OR c.session = '' OR session = c.session)),
                found.started_at, found.ended_at, found.stage, found.session), checks) AS check_matches
        FROM (
        SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks,
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                unsorted_visits) AS found
        FROM (
            SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks,
                arrayMap((record_list, handoffs) -> arrayMap(matches ->
                    arrayMap((joined, loose) -> arrayMap(record_rows -> arrayMap(chains -> arrayMap(session_ends ->
                        arrayConcat(record_rows,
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
                        [arrayConcat(
                            arrayFlatten(arrayMap(x -> arrayMap(s -> CAST((s, assumeNotNull(x.ended_at)), session_at_row), x.sessions),
                                arrayFilter(x -> notEmpty(x.sessions) AND x.ended_at IS NOT NULL, record_rows))),
                            arrayMap(x -> CAST((x.session, x.at), session_at_row), arrayFilter(x -> x.session != '' AND empty(x.waits), loose)))])[1],
                        [arraySplit((x, p, n) -> n = 1 OR x.session != p.session OR x.stage != p.stage OR empty(p.waits),
                            arraySort(x -> (x.session, x.stage, x.at, x.id), loose),
                            arrayPopBack(arrayPushFront(arraySort(x -> (x.session, x.stage, x.at, x.id), loose), arraySort(x -> (x.session, x.stage, x.at, x.id), loose)[1])),
                            arrayEnumerate(loose))])[1],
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
                    [arrayMap(h -> arrayLastIndex(x -> x.stage = h.stage AND x.started_at <= h.at AND (x.own_end IS NULL OR h.at <= x.own_end)
                        AND (x.session = '' OR h.session = '' OR x.session = h.session), record_list), handoffs)])[1],
                    [record_list], [handoffs])[1] AS unsorted_visits
            FROM (
                SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records, checks,
                    arraySort(x -> (x.started_at, x.vid), arrayConcat(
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
                        arrayMap(p -> CAST((concat('phase/', p.phase, '/', toString(p.started_at)), p.role, 'phase',
                                if(empty(slots), p.started_at, arrayMin(arrayMap(s -> greatest(s.started_at, p.started_at),
                                    arrayFilter(s -> s.started_at < ifNull(p.ended_at, as_of) AND ifNull(s.ended_at, as_of) > p.started_at, slots)))),
                                p.ended_at, if(p.ended_at IS NULL, '', 'phase'), '', '', NULL, '', NULL, [], '', '', NULL),
                            start_row),
                            arrayFilter(p -> p.role != '' AND p.phase != 'retro' AND (p.phase = 'admitted' OR empty(steps))
                                AND (empty(slots) OR arrayExists(s -> s.started_at < ifNull(p.ended_at, as_of) AND ifNull(s.ended_at, as_of) > p.started_at, slots)),
                                phases)))) AS record_list
                FROM (
                SELECT audience, project, issue_key, issue_type, issue_done, claims, comment_list, handoffs, launches, prompts, records, steps, phases, slots, checks,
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
                    SELECT audience, project, issue_key,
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
                        SELECT audience, project, issue_key, comments, deleted, handoffs, steps, phases, slots, claims, launches, prompts, records,
                            issue_type, issue_done, checks
                        FROM (
                        SELECT project, issue_key,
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
                        SELECT project, issue_key, [], [], [], [],
                            groupArrayIf(CAST((started_at, ended_at, value, role), phase_row), field = 'phase'),
                            groupArrayIf(CAST((started_at, ended_at), slot_row), field = 'slot'),
                            groupArrayIf(CAST((role, value, started_at, ended_at), claim_row), field = 'claim'),
                            [], [], [], '', false, []
                        FROM events.issue_state_spans
                        GROUP BY project, issue_key
                        UNION ALL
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
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [], [], issue_type, status = 'done', []
                        FROM events.issue_lives
                        UNION ALL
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
                        ARRAY JOIN ['authorized', 'public'] AS audience
                        UNION ALL
                        SELECT audience, project, issue_key, [], [], [],
                            groupArray(CAST((step_id, if(kind = 'merge', 'merger', JSONExtractString(record, 'role')),
                                    parseDateTime64BestEffortOrNull(JSONExtractString(record, 'started_at'), 3, 'UTC'),
                                    parseDateTime64BestEffortOrNull(JSONExtractString(record, 'ended_at'), 3, 'UTC'),
                                    JSONExtractString(record, 'session'), JSONExtractString(record, 'model'),
                                    if(JSONHas(record, 'attempt'), toNullable(toUInt8(JSONExtractInt(record, 'attempt'))), NULL), JSONExtractString(record, 'result'),
                                    if(JSONType(record, 'returned_to') IN ('Int64', 'UInt64', 'Double'), toNullable(JSONExtractInt(record, 'returned_to')), NULL)),
                                step_row)),
                            [], [], [], [], [], [], '', false, []
                        FROM (
                            SELECT audience, project, issue_key, step_id, record, JSONExtractString(record, 'kind') AS kind
                            FROM (
                                SELECT audience, project, issue_key, JSONExtractString(payload, 'id') AS step_id, argMax(payload, event_id) AS record
                                FROM events.dispatch_records_for
                                WHERE issue_key != '' AND type = 'step.recorded'
                                GROUP BY audience, project, issue_key, step_id
                            )
                            WHERE step_id != '' AND kind IN ('step', 'merge')
                        )
                        GROUP BY audience, project, issue_key
                    )
                    GROUP BY audience, project, issue_key
                )
                )
            )
        )
        )
        )
        )
    )
    )
    )
    )
    )
    )
)
ARRAY JOIN visits AS v, arrayEnumerate(visits) AS i, visit_work AS work, visit_returns AS r, next_stages AS next_stage, ranks AS rank,
    next_ranks AS next_rank, next_checks AS nc, public_next_checks AS pnc
);

CREATE OR REPLACE VIEW events.stage_visits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (audience) FROM events.stage_visits_by_audience WHERE audience = 'authorized';

CREATE OR REPLACE VIEW events.issue_intervals_by_audience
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
SELECT audience, project, issue_key, issue_type, toUInt32(k) AS position,
    piece_from AS from_at, piece_to AS to_at,
    dateDiff('millisecond', piece_from, piece_to) / 60000 AS minutes,
    piece_label.kind AS kind, piece_label.segment AS segment, piece_label.state AS state, piece_label.person AS person,
    piece_label.detail AS detail, piece_label.ref AS ref, NOT done AND k = pieces AS open
FROM (
        SELECT audience, project, issue_key, issue_type, done, labels, pieces_from,
            if(empty(pieces_from), pieces_from, arrayPushBack(arrayPopFront(pieces_from), cuts[-1])) AS pieces_to,
            length(labels) AS pieces
        FROM (
        SELECT audience, project, issue_key, issue_type, done, cuts,
            arrayFilter((cut, first) -> first, arrayPopBack(cuts), firsts) AS pieces_from,
            arrayFilter((label, first) -> first, raw_labels, firsts) AS labels
        FROM (
        SELECT audience, project, issue_key, issue_type, done, cuts, raw_labels,
            arrayMap((label, previous, j) -> j = 1 OR label != previous, raw_labels, arrayShiftRight(raw_labels, 1), arrayEnumerate(raw_labels)) AS firsts
        FROM (
        SELECT audience, project, issue_key, issue_type, done, cuts,
            arrayMap(x -> x.2, arraySort(x -> x.1, arrayFilter(x -> x.1 > 0,
                arrayMap((e, held) -> (e.6, if(held.3 = 0 AND held.1 = e.1 AND held.5 > e.2, held.4, '')),
                    sweep, arrayFill(e -> e.3 = 0, sweep))))) AS stage_states,
            arrayMap((l, stage_state) -> CAST((l.kind, l.segment, if(l.kind = 'stage', stage_state, ''), l.person, l.detail, l.ref), label_row),
                moment_labels, stage_states) AS raw_labels
        FROM (
        SELECT audience, project, issue_key, issue_type, done, cuts, moment_labels,
            arraySort(e -> (e.1, e.2, e.3), arrayConcat(
                arrayMap(s -> (s.role, s.started_at, 0, s.state, ifNull(s.ended_at, as_of), 0), claim_states),
                arrayMap((l, m, j) -> (if(l.kind = 'stage', l.segment, ''), m, 1, '', m, j),
                    moment_labels, mids, arrayEnumerate(mids)))) AS sweep
        FROM (
        SELECT audience, project, issue_key, issue_type, done, claim_states, cuts, mids,
            arrayMap(x -> x.2, arrayFilter(x -> x.1 = 1,
                arrayMap((e, held) -> (e.2, held.3), by_time, arrayFill(e -> e.2 = 0, by_time)))) AS moment_labels
        FROM (
        SELECT audience, project, issue_key, issue_type, done, claim_states, cuts, mids,
            arrayMap(x -> x.2, arraySort(x -> x.1, arrayFilter(x -> x.1 > 0,
                arrayMap((e, held) -> (e.3, if(e.1 = 0, e.4, held.4)), by_claim, arrayFill(e -> e.2 = 0, by_claim))))) AS bound_labels,
            arraySort(e -> (e.1, e.2), arrayConcat(arrayMap((b, l) -> (b, 0, l), bounds, bound_labels),
                arrayMap(m -> (m, 1, CAST(('', '', '', '', '', ''), label_row)), mids))) AS by_time
        FROM (
        SELECT audience, project, issue_key, issue_type, done, claim_states, cuts, mids, bounds,
            arrayMap(b -> arrayFirstIndex((f, t) -> f <= b AND t > b, ranked_from, ranked_to), bounds) AS bound_claims,
            arraySort(e -> (e.1, e.2), arrayConcat(
                arrayMap((c, p) -> (p, 0, 0, CAST((c.kind, c.segment, '', c.person, c.detail, c.ref), label_row)), ranked, arrayEnumerate(ranked)),
                arrayMap((p, b, n) -> (p, 1, n, CAST(('wait',
                        multiIf(empty(visit_spans), 'no stage',
                            NOT arrayExists(v -> v.to_at <= b, visit_spans), 'before first stage',
                            NOT arrayExists(v -> v.from_at > b, visit_spans), if(done, 'to done', 'after last stage'),
                            arrayExists(t -> t > arrayMax(arrayMap(v -> v.to_at, arrayFilter(v -> v.to_at <= b, visit_spans)))
                                AND t <= arrayMin(arrayMap(v -> v.from_at, arrayFilter(v -> v.from_at > b, visit_spans))), merges), 'merge',
                            'handover'),
                        '', '', '', ''), label_row)),
                    bound_claims, bounds, arrayEnumerate(bounds)))) AS by_claim
        FROM (
        SELECT audience, project, issue_key, issue_type, done, visit_spans, merges, claim_states, cuts, ranked,
            arrayMap((a, b) -> fromUnixTimestamp64Milli(intDiv(toUnixTimestamp64Milli(a) + toUnixTimestamp64Milli(b), 2), 'UTC'),
                arrayPopBack(cuts), arrayPopFront(cuts)) AS mids,
            arrayMap(c -> c.from_at, ranked) AS ranked_from,
            arrayMap(c -> c.to_at, ranked) AS ranked_to,
            arraySort(arrayDistinct(arrayConcat([cuts[1]], arrayMap(c -> c.from_at, claims), arrayMap(c -> c.to_at, claims),
                arrayMap(v -> v.from_at, visit_spans), arrayMap(v -> v.to_at, visit_spans)))) AS bounds
        FROM (
        SELECT audience, project, issue_key, issue_type, done, claims, visit_spans, merges, claim_states,
            arraySort(arrayDistinct(arrayConcat([t0, t1], arrayFilter(t -> t > t0 AND t < t1, arrayConcat(
                arrayMap(c -> c.from_at, claims), arrayMap(c -> c.to_at, claims),
                arrayMap(c -> c.started_at, claim_states), arrayMap(c -> ifNull(c.ended_at, t1), claim_states)))))) AS cuts,
            arraySort(c -> (c.rank, c.from_at, c.ref, c.person, c.segment, c.detail), claims) AS ranked
        FROM (
            SELECT audience, project, issue_key,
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
                SELECT audience, project, issue_key, part, issue_type, filed_at, done_at, part_claims, part_spans, part_merges, part_states
                FROM (
                SELECT project, issue_key, 'life' AS part, issue_type, filed_at, if(status = 'done', ifNull(done_at, status_at[-1]), NULL) AS done_at,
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
                SELECT project, issue_key, 'asks', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArray(CAST((from_at, ifNull(to_at, no_end), 2, 'wait', 'on a person', person, concat('ask/', ask_id), ask_kind), claim_row)),
                    [], [], []
                FROM events.person_waits
                GROUP BY project, issue_key
                UNION ALL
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
                ARRAY JOIN ['authorized', 'public'] AS audience
                UNION ALL
                SELECT audience, project, issue_key, 'visits', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArrayIf(CAST((assumeNotNull(started_at), ifNull(ended_at, no_end), 1, 'stage', stage, '', vid, toString(visit)), claim_row),
                        started_at IS NOT NULL),
                    groupArrayIf(CAST((ifNull(started_at, assumeNotNull(ended_at)), ifNull(ended_at, no_end)), span_row),
                        started_at IS NOT NULL OR ended_at IS NOT NULL),
                    [], []
                FROM events.stage_visits_by_audience
                WHERE NOT startsWith(vid, 'check/')
                GROUP BY audience, project, issue_key
            )
            GROUP BY audience, project, issue_key
            HAVING countIf(part = 'life') > 0
        )
        )
        )
        )
        )
        )
        )
        )
        )
        )
)
ARRAY JOIN labels AS piece_label, pieces_from AS piece_from, pieces_to AS piece_to, arrayEnumerate(labels) AS k;

CREATE OR REPLACE VIEW events.issue_intervals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (audience) FROM events.issue_intervals_by_audience WHERE audience = 'authorized';

CREATE TABLE IF NOT EXISTS events.private_record_issues (
    project LowCardinality(String),
    issue_key String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.private_record_issues_mv TO events.private_record_issues
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT project, issue_key FROM events.dispatch_records
WHERE startsWith(subject, 'private.');

ALTER TABLE events.issue_timeline_rows
    ADD COLUMN IF NOT EXISTS public_visits Array(Tuple(issue_type String, issue_done Bool, stage String, visit UInt16, vid String,
        started_at Nullable(DateTime64(3, 'UTC')), start_record String, ended_at Nullable(DateTime64(3, 'UTC')), end_record String,
        open UInt8, minutes Nullable(Float64), age_minutes Nullable(Float64), session String, sessions Array(String), model String,
        attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), step_id String, result String, returned_to Nullable(Int64),
        handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, 'UTC')), return_row String,
        return_number Nullable(UInt16), return_reason String, return_at Nullable(DateTime64(3, 'UTC')), returned_to_stage String,
        working_source String, working_minutes Nullable(Float64), idle_minutes Nullable(Float64), starting_minutes Nullable(Float64),
        wait_at Array(DateTime64(3, 'UTC')), waits_for Array(Array(String)), handoff_ids Array(String),
        checks Array(Tuple(at DateTime64(3, 'UTC'), id String, stage String, session String, check_issue String, check String,
            commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool))),
        next_check Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC'))),
        public_next_check Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC'))))) AFTER segments,
    ADD COLUMN IF NOT EXISTS public_segments Array(Tuple(issue_type String, position UInt32, from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC'),
        minutes Float64, kind String, segment String, state String, person String, detail String, ref String, open UInt8)) AFTER public_visits,
    ADD COLUMN IF NOT EXISTS public_ready Bool DEFAULT false AFTER public_segments;

ALTER TABLE events.issue_timeline_rows MODIFY SETTING min_columns_to_activate_adaptive_write_buffer = 1;

ALTER TABLE events.visit_segment_rows
    ADD COLUMN IF NOT EXISTS public_segments Array(Tuple(stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, 'UTC')),
        ended_at Nullable(DateTime64(3, 'UTC')), open UInt8, sessions Array(String), segment String,
        spans Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC'))), cut_end DateTime64(3, 'UTC'))) AFTER segments,
    ADD COLUMN IF NOT EXISTS public_ready Bool DEFAULT false AFTER public_segments;

ALTER TABLE events.visit_segment_rows_refresh MODIFY QUERY
WITH ['ci', 'merge_queue', 'spec_lock', 'other'] AS kinds,
    'Tuple(is_public UInt8, stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), open UInt8, sessions Array(String))' AS visit_row,
    (SELECT groupArray((p, k)) FROM (
        SELECT t.project AS p, t.issue_key AS k
        FROM (SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_timeline_rows GROUP BY project, issue_key) AS t
        LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_ci_rows GROUP BY project, issue_key) AS c
            ON c.project = t.project AND c.issue_key = t.issue_key
        LEFT JOIN (
            SELECT project, issue_key, argMax((computed_at, ci_computed_at), stored_at) AS stamps
            FROM events.visit_segment_rows
            GROUP BY project, issue_key
        ) AS s ON s.project = t.project AND s.issue_key = t.issue_key
        WHERE s.stamps != (t.computed_at, c.computed_at)
        ORDER BY greatest(t.computed_at, c.computed_at), p, k
        LIMIT 1000)
    ) AS batch
SELECT project, issue_key,
    groupArrayIf((stage, visit, vid, started_at, ended_at, open, sessions, kinds[k],
        arrayMap(r -> (r.1, r.2), arrayFilter(r -> r.3 = k, runs)), t1), is_public = 0 AND started_at IS NOT NULL) AS segments,
    groupArrayIf((stage, visit, vid, started_at, ended_at, open, sessions, kinds[k],
        arrayMap(r -> (r.1, r.2), arrayFilter(r -> r.3 = k, runs)), t1), is_public = 1 AND started_at IS NOT NULL) AS public_segments,
    any(public_ready) AS public_ready, any(repos) AS repos, any(computed_at) AS computed_at, any(ci_computed_at) AS ci_computed_at, now64(3, 'UTC') AS stored_at
FROM (
    SELECT * EXCEPT (pieces, firsts),
        arrayMap(n -> (pieces[firsts[n]].1, if(n = length(firsts), pieces[length(pieces)].2, pieces[firsts[n + 1]].1), pieces[firsts[n]].3),
            arrayEnumerate(firsts)) AS runs
    FROM (
        SELECT *, arrayFilter(j -> j = 1 OR pieces[j].3 != pieces[j - 1].3, arrayEnumerate(pieces)) AS firsts
        FROM (
            SELECT * EXCEPT (ends, open_ci, open_queue, open_lock),
                arrayFilter(p -> p.2 > p.1, arrayMap(i -> (ends[i].1, ends[i + 1].1,
                        toUInt8(multiIf(open_ci[i] > 0, 1, open_queue[i] > 0, 2, open_lock[i] > 0, 3, 4))),
                    range(1, length(ends)))) AS pieces
            FROM (
                SELECT *, arrayCumSum(arrayMap(b -> b.2, ends)) AS open_ci, arrayCumSum(arrayMap(b -> b.3, ends)) AS open_queue,
                    arrayCumSum(arrayMap(b -> b.4, ends)) AS open_lock
                FROM (
                    SELECT * EXCEPT (inside),
                        arraySort(b -> b.1, arrayConcat([(t0, toInt64(0), toInt64(0), toInt64(0)), (t1, toInt64(0), toInt64(0), toInt64(0))],
                            arrayMap(x -> (greatest(x.1, t0), toInt64(x.3 = 1), toInt64(x.3 = 2), toInt64(x.3 = 3)), inside),
                            arrayMap(x -> (least(x.2, t1), -toInt64(x.3 = 1), -toInt64(x.3 = 2), -toInt64(x.3 = 3)), inside))) AS ends
                    FROM (
                        SELECT * EXCEPT (claims), arrayFilter(x -> x.1 < t1 AND x.2 > t0, claims) AS inside
                        FROM (
                            SELECT project, issue_key, v.is_public AS is_public, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at,
                                v.ended_at AS ended_at, v.open AS open, v.sessions AS sessions, public_ready, computed_at, ci_computed_at, repos,
                                assumeNotNull(v.started_at) AS t0,
                                if(v.ended_at IS NULL,
                                    greatest(t0, arrayMax(arrayMap(x -> greatest(x.1, x.2), arrayFilter(x -> x.2 > t0, claims)))) + INTERVAL 1 MILLISECOND,
                                    greatest(t0, assumeNotNull(v.ended_at))) AS t1,
                                arrayConcat(arrayMap(c -> (c.from_at, c.to_at, toUInt8(1)), ci_claims), segment_claims) AS claims
                            FROM (
                                SELECT t.project AS project, t.issue_key AS issue_key,
                                    arrayConcat(
                                        arrayMap(v -> CAST((toUInt8(0), v.stage, v.visit, v.vid, v.started_at, v.ended_at, v.open, v.sessions), visit_row),
                                            arrayFilter(v -> v.started_at IS NOT NULL, t.visits)),
                                        arrayMap(v -> CAST((toUInt8(1), v.stage, v.visit, v.vid, v.started_at, v.ended_at, v.open, v.sessions), visit_row),
                                            arrayFilter(v -> v.started_at IS NOT NULL, t.public_visits))) AS visits, t.public_ready AS public_ready,
                                    t.segment_claims AS segment_claims,
                                    t.computed_at AS computed_at, c.ci_claims AS ci_claims, c.computed_at AS ci_computed_at,
                                    arrayDistinct(arrayConcat(arrayMap(p -> p.repo, t.pull_requests), arrayMap(w -> w.repo, c.ci_waits))) AS repos
                                FROM events.issue_timeline_rows AS t FINAL
                                LEFT JOIN (
                                    SELECT project, issue_key, ci_claims, ci_waits, computed_at FROM events.issue_ci_rows FINAL
                                    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
                                ) AS c ON c.project = t.project AND c.issue_key = t.issue_key
                                WHERE (t.project, t.issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
                            )
                            LEFT ARRAY JOIN visits AS v
                        )
                    )
                )
            )
        )
    )
)
ARRAY JOIN arrayEnumerate(kinds) AS k
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0, max_memory_usage = 1000000000;

ALTER TABLE events.issue_timeline_rows_refresh MODIFY QUERY
WITH
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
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
        LIMIT 251)
    ) AS stale,
    arraySlice(stale, 1, 250) AS batch,
    (SELECT arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), batch)) AS batch_issues,
    if(length(stale) > 250, stale[251].3, (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
SELECT project, issue_key, groupArrayArray(visit_rows) AS visits, arraySort(x -> x.2, groupArrayArray(segment_rows)) AS segments,
    groupArrayArray(public_visit_rows) AS public_visits, arraySort(x -> x.2, groupArrayArray(public_segment_rows)) AS public_segments, true AS public_ready,
    groupArrayArray(lives)[1] AS life, groupArrayArray(span_rows) AS spans, groupArrayArray(pull_request_rows) AS pull_requests,
    groupArrayArray(claim_rows) AS segment_claims, through, now64(3, 'UTC') AS computed_at
FROM (
    SELECT project, issue_key, groupArrayIf(tuple(* EXCEPT (audience, project, issue_key)), audience = 'authorized') AS visit_rows,
        [] AS segment_rows, groupArrayIf(tuple(* EXCEPT (audience, project, issue_key)), audience = 'public') AS public_visit_rows,
        [] AS public_segment_rows, [] AS lives, [] AS span_rows, [] AS pull_request_rows, [] AS claim_rows
    FROM events.stage_visits_by_audience
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], groupArrayIf(tuple(* EXCEPT (audience, project, issue_key)), audience = 'authorized'),
        [], groupArrayIf(tuple(* EXCEPT (audience, project, issue_key)), audience = 'public'), [], [], [], []
    FROM events.issue_intervals_by_audience
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [], [], [(issue_type, filed_at, if(done_count > 0, done_at, NULL))], [], [], []
    FROM events.issue_lives
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    UNION ALL
    SELECT project, issue_key, [], [], [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))), [],
        groupArrayIf((started_at, ifNull(ended_at, no_end), toUInt8(3)), field = 'waitingOn' AND value = 'gate')
    FROM events.issue_state_spans
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [], [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))),
        arrayFlatten(groupArray(arrayMap(s -> (s.1, ifNull(s.2, no_end), toUInt8(2)), queue_stays)))
    FROM events.issue_pull_requests
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [], [], [], [], [], arrayMap(h -> (h.1, h.2, toUInt8(3)), holds)
    FROM events.issue_design_gate_holds_of(issues = batch_issues)
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], [], [], [], [], [], [] FROM (SELECT arrayJoin(batch) AS x)
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0;

CREATE OR REPLACE VIEW events.issue_timeline_by_audience
SQL SECURITY INVOKER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, s.issue_type AS issue_type, s.position AS position, s.from_at AS from_at,
    if(s.open, greatest(s.to_at, as_of), s.to_at) AS to_at,
    if(s.open, dateDiff('millisecond', s.from_at, to_at) / 60000, s.minutes) AS minutes,
    s.kind AS kind, s.segment AS segment, s.state AS state, s.person AS person, s.detail AS detail, s.ref AS ref,
    s.open AS open, computed_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN if({audience:String} = 'authorized'
    OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues), segments, public_segments) AS s;

CREATE OR REPLACE VIEW events.issue_timeline
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_timeline_by_audience(audience = 'authorized');

CREATE OR REPLACE VIEW events.issue_timeline_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * REPLACE (if(startsWith(ref, 'pr/') AND ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) = 0
        OR extract(ref, '^pr/(.+)#[0-9]+$') IN (SELECT repository FROM events.private_repositories)), '', ref) AS ref)
FROM events.issue_timeline_by_audience(audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_intervals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (computed_at) FROM events.issue_timeline_public;

CREATE OR REPLACE VIEW events.stage_visits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64(0, 3, 'UTC') AS no_time,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Array(Array(Tuple(visit UInt32, is_result UInt8, at DateTime64(3, \'UTC\'), id String, attempt_id String)))' AS next_rows,
    (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys
SELECT project, issue_key, v.issue_type AS issue_type, v.issue_done AS issue_done, v.stage AS stage, v.visit AS visit,
    v.vid AS vid, v.started_at AS started_at, v.start_record AS start_record, v.ended_at AS ended_at,
    v.end_record AS end_record, v.open AS open, v.minutes AS minutes,
    if(v.open AND v.started_at IS NOT NULL, dateDiff('millisecond', assumeNotNull(v.started_at), as_of) / 60000, NULL) AS age_minutes,
    v.session AS session, v.sessions AS sessions, v.model AS model, v.attempt AS attempt, v.slug AS slug,
    v.exit_code AS exit_code, v.step_id AS step_id, v.result AS result, v.returned_to AS returned_to,
    v.handoff_id AS handoff_id, v.handoff_phase AS handoff_phase, v.handoff_at AS handoff_at, v.return_row AS return_row,
    v.return_number AS return_number, v.return_reason AS return_reason, v.return_at AS return_at,
    v.returned_to_stage AS returned_to_stage, v.working_source AS working_source, v.working_minutes AS working_minutes,
    v.idle_minutes AS idle_minutes, v.starting_minutes AS starting_minutes, v.wait_at AS wait_at, v.waits_for AS waits_for,
    v.handoff_ids AS handoff_ids,
    arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), v.checks) AS checks,
    CAST(multiIf(v.ended_at IS NULL, ('open', '', NULL), empty(keys), ('no_head', '', NULL), empty(successors), ('none', '', NULL),
            length(successors) > 1 AND successors[2].at = successors[1].at, ('ambiguous', '', NULL),
            ('linked', if(successors[1].attempt_id != '', successors[1].attempt_id, successors[1].id),
                toNullable(successors[1].at))),
        'Tuple(state String, id String, at Nullable(DateTime64(3, \'UTC\')))') AS next_check
FROM (
    SELECT project, issue_key, visits, visit_keys,
        arraySort(e -> (e.1, e.2, e.3), arrayConcat(
            arrayMap((c, n) -> ((c.check_issue, c.check, c.commit), c.at, -toInt64(n), c.id, c.attempt_id),
                public_results, arrayEnumerateUniq(arrayMap(c -> (c.check_issue, c.check, c.commit, c.at), public_results))),
            arrayFlatten(arrayMap((ended, ks, j) -> arrayMap(k -> (k, ended, toInt64(j), '', ''), ks),
                arrayMap(y -> ifNull(y.ended_at, no_end), visits), visit_keys, arrayEnumerate(visits))))) AS next_sweep,
        CAST(arrayMap(rows -> arrayPopFront(rows), arraySplit(x -> x.2 = 0, arraySort(x -> (x.1, x.2, x.3), arrayConcat(
            arrayMap(j -> (j, toUInt8(0), no_time, '', ''), arrayEnumerate(visits)),
            arrayFlatten(arrayMap((e, n) -> arrayWithConstant(if(e.3 > 0 AND n.3 < 0 AND n.1 = e.1, least(-n.3, 2), 0),
                    (toUInt32(greatest(e.3, 0)), toUInt8(1), n.2, n.4, n.5)),
                next_sweep, arrayReverseFill(e -> e.3 < 0, next_sweep))))))), next_rows) AS visit_successors
    FROM (
        SELECT project, issue_key, if(NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues),
                t.visits, t.public_visits) AS visits,
            arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]),
                arrayFlatten(arrayMap(y -> y.checks, visits))) AS public_results,
            arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit),
                arrayFilter(c -> c.commit != '' AND has(public_keys, splitByChar('-', c.check_issue)[1]), y.checks))), visits) AS visit_keys
        FROM events.issue_timeline_rows AS t FINAL
        WHERE project IN (SELECT project_key FROM events.public_projects)
    )
)
ARRAY JOIN visits AS v, visit_keys AS keys, visit_successors AS successors
WHERE NOT startsWith(v.vid, 'check/') OR has(public_keys, splitByChar('-', v.checks[1].check_issue)[1]);

CREATE OR REPLACE VIEW events.stage_visit_versions_by_audience
SQL SECURITY INVOKER AS
WITH
    'Tuple(stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, \'UTC\')), start_record String)' AS visit_row,
    'Tuple(vid String, has_role_line Bool, has_base_line Bool, role_files String, base String)' AS start_row
SELECT * EXCEPT (s, role_gap, base_gap) FROM (
    SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at,
        v.start_record AS start_record,
        arrayFirst(c -> c.vid = v.vid, starts) AS s,
        if(s.vid = '', '', s.role_files) AS workflow_version,
        if(s.vid = '', '', s.base) AS base,
        multiIf(NOT s.has_role_line, 'no Role files line', s.role_files = '', 'an empty Role files line', '') AS role_gap,
        multiIf(NOT s.has_base_line, 'no Base line', s.base = '', 'an empty Base line', '') AS base_gap,
        toLowCardinality(if(s.vid != '' AND role_gap = '' AND base_gap = '', 'role_files', 'missing')) AS version_source,
        multiIf(s.vid = '', 'no record of the visit names the role files',
            version_source = 'role_files', '',
            concat('its Stage started comment has ', arrayStringConcat(arrayFilter(g -> g != '', [role_gap, base_gap]), ' and '))) AS missing_reason
    FROM (
        SELECT project, issue_key, groupArrayArray(visits) AS visits, groupArrayArray(starts) AS starts
        FROM (
            SELECT project, issue_key,
                arrayMap(x -> CAST((x.stage, x.visit, x.vid, x.started_at, x.start_record), visit_row),
                    if({audience:String} = 'authorized' OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues),
                        t.visits, t.public_visits)) AS visits,
                CAST([], concat('Array(', start_row, ')')) AS starts
            FROM events.issue_timeline_rows AS t FINAL
            UNION ALL
            SELECT project, issue_key,
                CAST([], concat('Array(', visit_row, ')')),
                groupArray(CAST((concat('comment/', record_id), match(body, '(?m)^Role files:'), match(body, '(?m)^Base:'),
                    extract(body, '(?m)^Role files:[ \\t]*(\\S*)'), extract(body, '(?m)^Base:[ \\t]*(\\S*)')), start_row))
            FROM events.issue_facts FINAL
            WHERE issue_key != '' AND type = 'comment.created' AND startsWith(body, 'Stage started: ')
            GROUP BY project, issue_key
        )
        GROUP BY project, issue_key
    )
    ARRAY JOIN visits AS v
);

CREATE OR REPLACE VIEW events.stage_visit_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_visit_versions_by_audience(audience = 'authorized');

CREATE OR REPLACE VIEW events.stage_visit_versions_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_visit_versions_by_audience(audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_segment_figures_by_audience
SQL SECURITY INVOKER AS
SELECT project, issue_key, issue_type, kind, segment,
    count() AS segments,
    sum(minutes) AS minutes,
    max(open) AS open,
    max(computed_at) AS computed_at
FROM events.issue_timeline_by_audience(audience = {audience:String})
GROUP BY project, issue_key, issue_type, kind, segment;

CREATE OR REPLACE VIEW events.issue_segment_figures
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_segment_figures_by_audience(audience = 'authorized');

CREATE OR REPLACE VIEW events.issue_segment_figures_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_segment_figures_by_audience(audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_stage_figures_by_audience
SQL SECURITY INVOKER AS
SELECT project, issue_key, v.issue_type AS issue_type, v.stage AS stage,
    count() AS visits,
    countIf(v.open = 1) AS open_visits,
    sum(ifNull(v.minutes, 0)) AS minutes,
    countIf(v.return_row != '') AS send_backs,
    countIf(v.visit > 1) AS repeat_visits,
    sumIf(ifNull(v.minutes, 0), v.visit > 1) AS repeat_minutes,
    minIf(v.started_at, v.open = 1) AS open_since,
    max(computed_at) AS computed_at
FROM events.issue_timeline_rows AS t FINAL
ARRAY JOIN if({audience:String} = 'authorized'
    OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues), t.visits, t.public_visits) AS v
GROUP BY project, issue_key, issue_type, stage;

CREATE OR REPLACE VIEW events.issue_stage_figures
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_stage_figures_by_audience(audience = 'authorized');

CREATE OR REPLACE VIEW events.issue_stage_figures_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_stage_figures_by_audience(audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.stage_stats_by_audience
SQL SECURITY INVOKER AS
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
    WITH {audience:String} = 'authorized' OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues) AS from_all_records
    SELECT project, issue_type, 'stage' AS kind, stage AS segment, minutes AS length_minutes,
        CAST(NULL AS Nullable(Float64)) AS window_minutes
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN if(from_all_records, visits.issue_type, public_visits.issue_type) AS issue_type,
        if(from_all_records, visits.stage, public_visits.stage) AS stage,
        if(from_all_records, visits.ended_at, public_visits.ended_at) AS ended_at,
        if(from_all_records, visits.minutes, public_visits.minutes) AS minutes
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
        AND ended_at >= since AND ended_at < until AND minutes IS NOT NULL
    UNION ALL
    WITH {audience:String} = 'authorized' OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues) AS from_all_records
    SELECT project, issue_type, kind, segment,
        if(kind = 'wait' AND NOT open AND to_at >= since AND to_at < until, toNullable(minutes), NULL),
        toNullable(dateDiff('millisecond', greatest(from_at, since), least(if(open, as_of, to_at), until)) / 60000)
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN if(from_all_records, segments.issue_type, public_segments.issue_type) AS issue_type,
        if(from_all_records, segments.kind, public_segments.kind) AS kind,
        if(from_all_records, segments.segment, public_segments.segment) AS segment,
        if(from_all_records, segments.minutes, public_segments.minutes) AS minutes,
        if(from_all_records, segments.from_at, public_segments.from_at) AS from_at,
        if(from_all_records, segments.to_at, public_segments.to_at) AS to_at,
        if(from_all_records, segments.open, public_segments.open) AS open
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND from_at < until AND if(open, as_of, to_at) > since
)
GROUP BY project, issue_type, kind, segment
HAVING ended > 0 OR hours > 0;

CREATE OR REPLACE VIEW events.stage_stats
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_stats_by_audience(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, audience = 'authorized');

CREATE OR REPLACE VIEW events.stage_stats_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stage_stats_by_audience(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_type_summaries_by_audience
SQL SECURITY INVOKER AS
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
    WITH {audience:String} = 'authorized' OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues) AS from_all_records
    SELECT project, issue_type, 'open', assumeNotNull(started_at), dateDiff('millisecond', assumeNotNull(started_at), as_of) / 60000, ''
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN if(from_all_records, visits.issue_type, public_visits.issue_type) AS issue_type,
        if(from_all_records, visits.started_at, public_visits.started_at) AS started_at,
        if(from_all_records, visits.open, public_visits.open) AS open,
        if(from_all_records, visits.issue_done, public_visits.issue_done) AS issue_done,
        if(from_all_records, visits.wait_at, public_visits.wait_at) AS wait_at
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND open AND started_at IS NOT NULL AND NOT issue_done AND empty(wait_at)
    UNION ALL
    WITH {audience:String} = 'authorized' OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues) AS from_all_records
    SELECT project, issue_type, 'waiting', until, 0, ''
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN if(from_all_records, visits.issue_type, public_visits.issue_type) AS issue_type,
        if(from_all_records, visits.open, public_visits.open) AS open,
        if(from_all_records, visits.issue_done, public_visits.issue_done) AS issue_done,
        if(from_all_records, visits.wait_at, public_visits.wait_at) AS wait_at
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND open AND NOT issue_done AND notEmpty(wait_at)
    UNION ALL
    SELECT project, issue_type, 'share', until, share, concat(kind, ' ', segment)
    FROM events.stage_stats_by_audience(issues = {issues:String}, since = since, until = until, audience = {audience:String})
)
GROUP BY project, issue_type;

CREATE OR REPLACE VIEW events.issue_type_summaries
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_type_summaries_by_audience(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, audience = 'authorized');

CREATE OR REPLACE VIEW events.issue_type_summaries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_type_summaries_by_audience(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.stored_visit_segments_by_audience
SQL SECURITY INVOKER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, s.stage AS stage, s.visit AS visit, s.vid AS vid, s.started_at AS started_at, s.ended_at AS ended_at,
    s.open AS open, s.sessions AS sessions, computed_at, s.segment AS segment,
    arraySum(arrayMap(r -> dateDiff('millisecond', r.1, r.2), spans)) / 1000 AS seconds,
    dateDiff('millisecond', assumeNotNull(s.started_at), greatest(assumeNotNull(s.started_at), ifNull(s.ended_at, as_of))) / 1000 AS visit_seconds,
    CAST(if(s.ended_at IS NULL, arrayFilter(r -> r.2 > r.1, arrayMap(r -> (r.1, if(r.2 >= s.cut_end, as_of, least(r.2, as_of))), s.spans)), s.spans),
        'Array(Tuple(DateTime64(3, \'UTC\'), DateTime64(3, \'UTC\')))') AS spans, repos
FROM events.visit_segment_rows FINAL
ARRAY JOIN if({audience:String} = 'authorized'
    OR NOT public_ready AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.private_record_issues), segments, public_segments) AS s;

CREATE OR REPLACE VIEW events.stored_visit_segments
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupArray(repository) FROM events.private_repositories) AS private_repos,
    (SELECT groupArray((toString(project), issue_key, toString(repo))) FROM events.pull_request_credits
        WHERE has(private_repos, repo)) AS private_credits
SELECT * EXCEPT (repos),
    toUInt64(length(arrayDistinct(arrayConcat(
        arrayMap(x -> x.3, arrayFilter(x -> x.1 = project AND x.2 = issue_key, private_credits)),
        arrayFilter(r -> has(private_repos, r), repos))))) AS private_repo_count
FROM events.stored_visit_segments_by_audience(audience = 'authorized');

CREATE OR REPLACE VIEW events.stage_visit_segments_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (repos)
FROM events.stored_visit_segments_by_audience(audience = 'public')
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND NOT arrayExists(r -> r IN (SELECT repository FROM events.private_repositories), repos)
    AND (project, issue_key) NOT IN (SELECT project, issue_key FROM events.pull_request_credits
        WHERE repo IN (SELECT repository FROM events.private_repositories))
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_record_publications_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT toLowCardinality(project) AS project, issue_key
FROM events.dispatch_record_publications
WHERE project != '' AND issue_key != '';
