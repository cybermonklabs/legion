-- Every check attempt in the stage visits (INFRA-979 plan row 73): a result a session records
-- against a check (Dispatch's result.recorded, `dispatch result`) joins the stage visit it was
-- recorded in, and a result recorded in no visit is a visit of its own, so that a check run
-- outside a tester's visit (a merger's, a farm or devbox session's, a reviewer of another issue's)
-- has its stage record. Each visit lists its check results, each with its receipt (the result's
-- id), the check it answers, the revision it checked and its verdict, and every hand-off that
-- joined it. REFERENCE.md says what each column holds.
--
-- Every statement can run again over what it made: a MODIFY COLUMN to the type it already has,
-- CREATE ... IF NOT EXISTS, CREATE OR REPLACE VIEW and a GRANT. The views keep the grants
-- 20261222030000_issue_timeline gave them, by name. This migration fills nothing from rows already
-- stored: an event stored before it gives no result (REFERENCE.md gives the one-time fill, an
-- agent's task).
--
-- A check result's facts are events.issue_facts' result columns, which
-- 20261222070702_acceptance_edges adds: result_id, result_issue (the issue it was recorded on),
-- result_check (the check's block id), result_commit, result_verdict and result_role.

-- Each result recorded against a check, and each retraction of one, keyed by the project and the
-- issue it was recorded on: Dispatch appends a result's events on the check's issue, and a child's
-- run of its parent's check is recorded on the child, whose session holds its role there
-- (Dispatch's resultRoleOf), so the child's stage visits read it. The project is the recording
-- issue's own, its key's prefix before the `-` (a project key holds no `-`), never the check's:
-- so a result recorded on a private issue against a public issue's check stays the private
-- issue's, and each view's public twin keeps or leaves it out by that project. The check's
-- project and issue (the event's own, events.issue_facts' key) are attributes, check_project and
-- check_issue, and the end of the sort key: one row for each row of events.issue_facts, filled by
-- its materialized view from each insert into events.issue_facts (the live table's, the history
-- twin's and the superseding view's alike), with events.issue_facts' key in its own and its
-- version (source_rank, is_deleted). So FINAL keeps here exactly the rows it keeps there: where a
-- history copy and a live copy of one result name two check issues, the superseding view's
-- deleted row hides the history copy's row alone, as it does there, and never the live one. An
-- event that names no result id (no result Dispatch wrote) is not stored.
CREATE TABLE IF NOT EXISTS events.check_results (
    project LowCardinality(String),
    issue_key String,
    event_id UInt64,
    type LowCardinality(String),
    actor_kind LowCardinality(String),
    actor_id String,
    issued_at DateTime64(3, 'UTC'),
    result_id String,
    check_project LowCardinality(String),
    check_issue String,
    check_id String,
    commit_sha String,
    verdict LowCardinality(String),
    role LowCardinality(String),
    written_at DateTime64(3, 'UTC'),
    source_rank UInt8 DEFAULT 1,
    is_deleted UInt8 DEFAULT 0
) ENGINE = ReplicatedReplacingMergeTree(source_rank, is_deleted)
ORDER BY (project, issue_key, event_id, check_project, check_issue)
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.check_results_mv TO events.check_results
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT if(f.result_issue = '', f.project, splitByChar('-', f.result_issue)[1]) AS project,
    if(f.result_issue = '', f.issue_key, f.result_issue) AS issue_key, f.event_id AS event_id, f.type AS type,
    f.actor_kind AS actor_kind, f.actor_id AS actor_id, f.issued_at AS issued_at, f.result_id AS result_id, f.project AS check_project,
    f.issue_key AS check_issue,
    f.result_check AS check_id, f.result_commit AS commit_sha, f.result_verdict AS verdict, f.result_role AS role, f.written_at AS written_at,
    f.source_rank AS source_rank, f.is_deleted AS is_deleted
FROM events.issue_facts AS f
WHERE f.type IN ('result.recorded', 'result.retracted') AND f.result_id != '';

-- A result changes the timeline of the issue it was recorded on, which events.issue_facts' feed
-- does not name where that is not the check's issue.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_results_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT project, issue_key FROM events.check_results;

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
        wait_at Array(DateTime64(3, 'UTC')), waits_for Array(Array(String)), handoff_ids Array(String),
        checks Array(Tuple(at DateTime64(3, 'UTC'), id String, stage String, session String, check_issue String, check String,
            commit String, verdict String, retracted Bool)),
        next_check Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC'))),
        public_next_check Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC')))));

-- Each stage visit of each issue, as 20261222150034_handoff_waits' view of this name gives it, with
-- one change: the results recorded on the issue (events.check_results) are records of its visits.
--   - A result joins the newest visit that has started and has not ended when it is recorded, of
--     its role, of its session or of none where it names one, and of its own session where it holds
--     no role (Dispatch stores the role the recording session holds on the issue, and none for a
--     person or an unproven session). A result ends no visit.
--   - The results that join no visit are check runs: those of one session, role and revision are a
--     visit of their own, stage the role (`check` where they hold none), vid check/<the first
--     result's id>, start missing (a result says when the check ended, not when it started), ended
--     at the last result, end_record check. With no start it holds none of the issue's time in
--     events.issue_intervals and no length in events.stage_stats. It is no visit a return marks,
--     and no next visit of the visit before it, so it moves no return.
--   - checks lists each result of the visit, oldest first: when it was recorded, its id (the
--     result's receipt), its stage and session as above, the check's issue and the check's block id
--     (the check it answers), the revision it checked (commit), its verdict (pass or fail: Dispatch
--     has no verdict for a check that could not run), and whether a later result.retracted
--     withdrew it.
--   - handoff_ids lists every hand-off that joined the visit, oldest first.
--   - next_check links each visit to the next comparable check attempt (the same check at the same
--     revision, after the visit ended), and public_next_check is the same read from public
--     projects' checks alone, which the public twin gives as its next_check.
-- The rest of the rule, and why the view is written as it is, is as 20261222030000_issue_timeline
-- and 20261222150034_handoff_waits say above their views of this name; its check-run levels follow
-- 20261222150034's rule of computing each large array a level below what reads it.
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
    'Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, \'UTC\')), ended_at Nullable(DateTime64(3, \'UTC\')), end_record String, session String, sessions Array(String), model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64), handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, \'UTC\')), handoff_ids Array(String), wait_at Array(DateTime64(3, \'UTC\')), waits_for Array(Array(String)), checks Array(Tuple(at DateTime64(3, \'UTC\'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool)))' AS visit_row,
    'Tuple(at DateTime64(3, \'UTC\'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool)' AS check_row,
    'Tuple(state String, id String, at Nullable(DateTime64(3, \'UTC\')))' AS next_row,
    (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys,
    'Tuple(marked Bool, ret_number UInt16, ret_row String, ret_reason String, ret_at Nullable(DateTime64(3, \'UTC\')))' AS return_mark
SELECT * EXCEPT (claimed, wait_at, waits_for, handoff_ids, checks, next_check, public_next_check),
    if(working_source = 'none', NULL, toNullable(claimed[1])) AS working_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[2])) AS idle_minutes,
    if(working_source = 'none', NULL, toNullable(claimed[3])) AS starting_minutes,
    wait_at, waits_for, handoff_ids, checks, next_check, public_next_check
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
    v.wait_at AS wait_at, v.waits_for AS waits_for, v.handoff_ids AS handoff_ids, v.checks AS checks,
    nc AS next_check, pnc AS public_next_check
FROM (
    SELECT project, issue_key, issue_type, issue_done, claims, visits,
        -- Each visit's number among the issue's visits of its stage, in start order; a check run's
        -- among the check runs of its stage and check project, so that the public twin, which
        -- leaves out a check run of a private project's check, moves no other visit's number.
        arrayEnumerateUniq(arrayMap(y -> (y.stage, if(startsWith(y.vid, 'check/'), concat('check/', splitByChar('-', y.checks[1].check_issue)[1]), '')),
            visits)) AS numbers,
        -- The next visit's stage, '' after the last visit; each visit's place in the daemon's phase
        -- order where a phase starts it (planning 1 to merging 7, else 0), and the next visit's. A
        -- check run is no next visit, and no return marks it, so it moves no return of the visits
        -- around it: each visit's next is the first after it that is no check run (each shifted
        -- array filled from the right over the check runs).
        arrayMap(y -> NOT startsWith(y.vid, 'check/'), visits) AS not_check_runs,
        arrayReverseFill((s, m) -> m, arrayPopFront(arrayPushBack(arrayMap(y -> y.stage, visits), '')),
            arrayPopFront(arrayPushBack(not_check_runs, 1))) AS next_stages,
        arrayMap(y -> if(y.start_record = 'phase', indexOf(['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'],
            splitByChar('/', y.vid)[2]), 0), visits) AS ranks,
        arrayReverseFill((r, m) -> m, arrayPopFront(arrayPushBack(ranks, 0)), arrayPopFront(arrayPushBack(not_check_runs, 1))) AS next_ranks,
        arrayFilter(c -> c.kind = 'return', comment_list) AS returns,
        -- The visit each return marks: the one whose record its Record line names, else the newest
        -- visit ended before it; 0 for none.
        arrayMap(x -> arrayFirstIndex(y -> (x.record_comment != '' AND has(y.comment_ids, x.record_comment))
            OR (x.record_handoff != '' AND has(y.handoff_ids, x.record_handoff)), visits), returns) AS named,
        arrayMap(y -> if(startsWith(y.vid, 'check/'), no_time, ifNull(y.ended_at, no_time)), visits) AS return_ends,
        arrayMap(x -> arrayMax(arrayConcat([no_time], arrayFilter(e -> e <= x.at, return_ends))), returns) AS last_ends,
        arrayMap((n, e) -> if(n > 0, n, if(e = no_time, 0, indexOf(return_ends, e))), named, last_ends) AS return_targets,
        arrayMap(t -> if(t > 0, CAST((true, returns[t].ret_number, returns[t].ret_row, returns[t].ret_reason, returns[t].at), return_mark),
                CAST((false, 0, '', '', NULL), return_mark)),
            arrayMap(k -> indexOf(return_targets, k), arrayEnumerate(visits))) AS visit_returns,
        -- The next comparable check attempt after each visit: of the issue's results, oldest first,
        -- the first recorded after the visit ended that answers a check the visit holds a result
        -- of, at that result's revision (the same check on the same head). A result names its
        -- revision and not its pull request: its revision is the head it was recorded at, so the
        -- same revision is the same pull request's same head. state is linked (id and at name the
        -- attempt: the result's id, until a result carries its request's), none (no such attempt
        -- yet), ambiguous (two or more at the first time), no_head (the visit holds no result
        -- naming a revision, so no head is known) or open (the visit has not ended).
        arraySort(x -> (x.at, x.id), arrayFlatten(arrayMap(y -> y.checks, visits))) AS issue_checks,
        arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit), arrayFilter(c -> c.commit != '', y.checks))), visits) AS next_keys,
        arrayMap((y, ks) -> arrayFilter(c -> c.at > ifNull(y.ended_at, no_end) AND has(ks, (c.check_issue, c.check, c.commit)), issue_checks),
            visits, next_keys) AS next_candidates,
        arrayMap((y, ks, cs) -> multiIf(y.ended_at IS NULL, CAST(('open', '', NULL), next_row), empty(ks), CAST(('no_head', '', NULL), next_row),
                empty(cs), CAST(('none', '', NULL), next_row), length(cs) > 1 AND cs[2].at = cs[1].at, CAST(('ambiguous', '', NULL), next_row),
                CAST(('linked', cs[1].id, toNullable(cs[1].at)), next_row)),
            visits, next_keys, next_candidates) AS next_checks,
        -- The same as the public twin reads it: from the results of checks of projects marked public
        -- alone, so that it reads as if no private project's result existed.
        arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), issue_checks) AS public_issue_checks,
        arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit),
            arrayFilter(c -> c.commit != '' AND has(public_keys, splitByChar('-', c.check_issue)[1]), y.checks))), visits) AS public_next_keys,
        arrayMap((y, ks) -> arrayFilter(c -> c.at > ifNull(y.ended_at, no_end) AND has(ks, (c.check_issue, c.check, c.commit)), public_issue_checks),
            visits, public_next_keys) AS public_next_candidates,
        arrayMap((y, ks, cs) -> multiIf(y.ended_at IS NULL, CAST(('open', '', NULL), next_row), empty(ks), CAST(('no_head', '', NULL), next_row),
                empty(cs), CAST(('none', '', NULL), next_row), length(cs) > 1 AND cs[2].at = cs[1].at, CAST(('ambiguous', '', NULL), next_row),
                CAST(('linked', cs[1].id, toNullable(cs[1].at)), next_row)),
            visits, public_next_keys, public_next_candidates) AS public_next_checks
    FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
            -- A visit with no start takes its place at its end, else at its first wait.
            arraySort(x -> (coalesce(x.started_at, x.ended_at, if(empty(x.wait_at), NULL, toNullable(x.wait_at[1]))), x.vid),
                arrayConcat(checked_rows, check_runs)) AS visits
        FROM (
        -- Each visit with the check results that joined it, and the check runs. The visits the
        -- records give (found, from unsorted_visits), and the visit each result joins
        -- (check_matches), are each computed a level below what reads them, so that ClickHouse
        -- names and computes them once.
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list,
            arrayMap((x, k) -> CAST((x.vid, x.stage, x.start_record, x.started_at, x.ended_at, x.end_record, x.session, x.sessions,
                    x.model, x.attempt, x.slug, x.exit_code, x.comment_ids, x.step_id, x.result, x.returned_to,
                    x.handoff_id, x.handoff_phase, x.handoff_at, x.handoff_ids, x.wait_at, x.waits_for,
                    arrayFilter((c, m) -> m = k, checks, check_matches)),
                visit_row),
                found, arrayEnumerate(found)) AS checked_rows,
            -- The results that joined no visit are check runs: those of one session, role, revision
            -- and check project (the check's issue key's prefix before the `-`) are a visit of
            -- their own, which the last of them ends.
            arrayFilter((c, m) -> m = 0, checks, check_matches) AS loose_checks,
            arrayMap(c -> (c.session, c.stage, c.commit, splitByChar('-', c.check_issue)[1]), loose_checks) AS run_of,
            arrayMap(n -> arrayFilter((c, r) -> r = run_of[n], loose_checks, run_of),
                arrayFilter(n -> indexOf(run_of, run_of[n]) = n, arrayEnumerate(loose_checks))) AS runs,
            arrayMap(r -> CAST((concat('check/', r[1].id), if(r[1].stage = '', 'check', r[1].stage), 'missing', NULL, toNullable(r[-1].at), 'check',
                    r[1].session, arrayFilter(s -> s != '', [r[1].session]), if(r[1].session = '', '', arrayFirst(l -> l.session = r[1].session, launches).model),
                    NULL, '', NULL, [], '', '', NULL, '', '', NULL, [], [], [], r),
                visit_row),
                runs) AS check_runs
        FROM (
        SELECT project, issue_key, issue_type, issue_done, claims, comment_list, launches, checks, found,
            -- The visit each check result joins: the newest that has started and has not ended when
            -- it is recorded, of its role and of its session or of none, or of its own session where
            -- it holds no role; 0 for none.
            arrayMap(c -> arrayLastIndex(x -> x.started_at IS NOT NULL AND x.started_at <= c.at AND c.at <= ifNull(x.ended_at, as_of)
                    AND if(c.stage = '', c.session != '' AND x.session = c.session,
                        x.stage = c.stage AND (x.session = '' OR c.session = '' OR x.session = c.session)),
                found), checks) AS check_matches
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
                        max(issue_done) AS issue_done,
                        arraySort(x -> (x.at, x.id), groupArrayArray(checks)) AS checks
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
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [], [], issue_type, done_at IS NOT NULL, []
                        FROM events.issue_lives
                        UNION ALL
                        -- The results recorded on the issue, each with whether a retraction withdrew it. A
                        -- result's stage is the role its session held on the issue, its session that of a
                        -- worker (the daemon's own writes name none).
                        SELECT project, issue_key, [], [], [], [], [], [], [], [], [], [], '', false,
                            arrayMap(x -> CAST((x.1, x.2, x.3, x.4, x.5, x.6, x.7, x.8, has(retracted, x.2)), check_row), recorded)
                        FROM (
                            SELECT project, issue_key,
                                groupArrayIf((issued_at, result_id, toString(role),
                                    if(actor_kind = 'session' AND NOT startsWith(actor_id, 'legion-daemon:'), actor_id, ''),
                                    check_issue, check_id, commit_sha, toString(verdict)), type = 'result.recorded') AS recorded,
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
)
ARRAY JOIN visits AS v, arrayEnumerate(visits) AS i, visit_returns AS r, next_stages AS next_stage, ranks AS rank,
    next_ranks AS next_rank, next_checks AS nc, public_next_checks AS pnc
);

-- Each issue's open time cut into the segments of its work, as 20261222150227_state_unknown_intervals'
-- view of this name gives it (with 20261222150106_design_gate_stepless' design-gate rule and the
-- history load's unknown intervals), with one change: it reads no check run (a visit events.stage_visits
-- makes of results that joined no visit, vid check/...). A check run has no start, so it holds no
-- time; and a result recorded on a public issue against a private issue's check is a private
-- project's row, which events.stage_visits_public leaves out, so a check run of such results must
-- move no public segment either. Read here, its end would turn a public issue's `no stage` into
-- `before first stage`, and the stored segments, which the public twins of issue_timeline,
-- stage_stats and issue_type_summaries read, would carry it. So the segments are as the issue's
-- other records give them, for every reader.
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
                -- The issue's stage visits that have a start, but its check runs.
                SELECT project, issue_key, 'visits', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArrayIf(CAST((assumeNotNull(started_at), ifNull(ended_at, no_end), 1, 'stage', stage, '', vid, toString(visit)), claim_row),
                        started_at IS NOT NULL),
                    groupArrayIf(CAST((ifNull(started_at, assumeNotNull(ended_at)), ifNull(ended_at, no_end)), span_row),
                        started_at IS NOT NULL OR ended_at IS NOT NULL),
                    [], []
                FROM events.stage_visits
                WHERE NOT startsWith(vid, 'check/')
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

-- The public twin, made again so that it carries the view's new columns. A visit of a public
-- project's issue can hold a result recorded against the check of a private project's issue (a
-- child's run of its parent's check, across projects). Dispatch appends that result's event on
-- the check's issue, so the event is a private project's row, and no field of it reaches
-- legion_reader: the visit's checks leave out each result whose check's project (its issue key's
-- prefix before the `-`) is not marked public, and a check run of such results is left out whole.
-- A check run holds the results of one check project alone, and is numbered among the check runs
-- of its stage and check project (events.stage_visits), so leaving it out moves no other visit's
-- number. Its next_check is events.stage_visits' public_next_check, computed from public projects'
-- checks alone, so it reads as if no private project's result existed.
CREATE OR REPLACE VIEW events.stage_visits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys
SELECT * EXCEPT (public_next_check)
    REPLACE (arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), checks) AS checks, public_next_check AS next_check)
FROM events.stage_visits
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (NOT startsWith(vid, 'check/') OR has(public_keys, splitByChar('-', checks[1].check_issue)[1]));

-- legion_dispatch_reader reads every table of the timeline, as 20261222030000_issue_timeline grants
-- it; legion_reader reads none, and sees a result through events.stage_visits_public alone.
GRANT ON CLUSTER events SELECT ON events.check_results TO legion_dispatch_reader;
