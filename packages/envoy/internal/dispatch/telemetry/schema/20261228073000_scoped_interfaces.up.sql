-- Scoped interfaces: parameterized views whose project and issue (or key list) sit inside the
-- definer's own read, for the readers that are not legion_schema (INFRA-979 plan row 80(b), decided
-- 2026-12-25 02:05Z). ClickHouse 26.10 and later isolate a view of SQL SECURITY DEFINER for every
-- reader but its exact definer (ClickHouse#122330, sql_security_view_isolation = 'opaque', which only
-- the definer's settings can change): a reader's outer WHERE, its index use, PREWHERE, read order and
-- LIMIT no longer reach inside the view. So a read such as `SELECT * FROM events.issue_timeline_public
-- WHERE project = 'VLX' AND issue_key = 'VLX-4118'`, which on 26.8 reads that issue's stored row by
-- key, reads every public issue's rows on 26.12 and filters them afterwards. Sol measured the store's
-- one-issue code read going from 16,439 rows and 33.5 ms on 26.8 to 1,912,665 rows and 107 ms on
-- 26.12, and the same read through a view whose parameters sit inside the definer's WHERE at 8,247
-- rows and 34 ms, on 26.8 too (theorem-labs/agent-infra#20729, review 6503090936). A view's own
-- WHERE, and the views of the same definer it reads, keep their index use, so each view below names
-- its parameters in the WHERE of the read of the table itself, by the table's sort key, and keeps
-- every visibility rule of the public view it scopes, which still applies at the read.
--
-- Each <view>_scoped(project String, issue String) gives the rows of its public view of one project,
-- and of one issue of it where issue is not '' (an issue key such as 'VLX-4118'), with the public
-- view's columns, types and order:
--   - events.issue_timeline_scoped, of events.issue_timeline_public;
--   - events.issue_intervals_scoped, of events.issue_intervals_public, which reads
--     events.issue_timeline_scoped as the public view reads events.issue_timeline_public;
--   - events.issue_state_spans_scoped, events.issue_pull_requests_scoped and
--     events.stage_visits_scoped, of their public views, each a read of events.issue_timeline_rows
--     FINAL by key; events.stage_visits_scoped names its scope in its innermost subquery, the one that
--     reads the table;
--   - events.issue_lives_scoped, of events.issue_lives_public, with the scope in the read of
--     events.issue_facts FINAL under events.issue_lives' GROUP BY.
-- The store's refreshes and jobs read Legion's views from views of their own definer (ts_schema), so
-- a scope they write in their WHERE stops at Legion's view too. Each <view>_of takes the keys a
-- batch names, as the store passes them: one String, the keys joined by commas, '-' for none (a WITH
-- alias computed by a scalar subquery sets a parameter by name; a lambda written in the argument
-- leaves it unset):
--   - events.issue_pull_requests_of(issues String) and events.issue_state_spans_of(issues String),
--     of events.issue_pull_requests_public and events.issue_state_spans_public: issues are issue keys,
--     each with its project as its prefix before the first '-', of any projects;
--   - events.ci_runs_of(repositories String), of events.ci_runs_public: repositories are owner/name;
--   - events.dispatch_events_of(issues String, event_ids String), of events.dispatch_events_public:
--     the events of those issues, and only those of event_ids where event_ids is not '';
--   - events.stage_visit_segments_of(project String, issues String), of
--     events.stage_visit_segments_public: one project's visits, those of issues where issues is not
--     '' (the store's stage_visit_lost_time and ts_team's own reads). It reads
--     events.stored_visit_segments as the public view does, with the scope in its WHERE: a view of
--     the same definer, which a definer's read sees through on 26.12 too (ClickHouse#130552), so
--     the scope reaches the two stored tables' reads by key.
-- Each splits its String in the WHERE of the table's read (splitByChar), so the keys still select
-- the table's granules by its sort key.
--
-- events.ci_runs_written_since(since DateTime64(3, 'UTC')) gives events.ci_runs_public's rows written
-- since since, the store's visit-split marker's cursor read. written_at is in no key of
-- events.ci_runs, so the table gains a minmax index on it (written_at_minmax): rows are written in
-- time, so a part written, or merged from parts written, before since holds no granule the read
-- takes, and the read takes the newer parts alone. A part written before this migration has no index
-- until a merge writes it again or ALTER TABLE events.ci_runs MATERIALIZE INDEX written_at_minmax, a
-- mutation REFERENCE.md gives as a one-time step, builds it; until then the read reads that part
-- whole, with the time in the view's own WHERE.
--
-- Dispatch's board read events.issue_segment_figures and events.issue_stage_figures with the
-- project and the board's issues in its WHERE, which 20261222150030_dispatch_reads says ClickHouse
-- moves into the stored rows' read: true on 26.8, not on 26.10 and later, where each board read as
-- legion_dispatch would read every project's stored rows under the role's 5 s and 200 MB.
-- events.issue_segment_figures_of(project String, keys Array(String)) and
-- events.issue_stage_figures_of(project String, keys Array(String)) give the rows of those views of
-- one project and its issues keys, read by key inside; Dispatch's reader passes both as bound
-- parameters. Like the views they scope, they keep every project's rows: Dispatch filters each read
-- by the viewer's projects.
--
-- A change to a public view, or to events.issue_timeline, events.issue_lives,
-- events.issue_segment_figures or events.issue_stage_figures, must change its scoped forms here the
-- same way: scoped_interfaces_test.go holds each scoped form to its view's rows.
--
-- Who reads what: each scoped form of a view legion_reader reads is read by legion_reader and
-- legion_dispatch_reader, as the view is; the two board forms by legion_dispatch_reader alone, as
-- the two figure views are. The store's ts_team holds no role of Legion's: it reads Legion's views by
-- the list of grants its own program writes, so each view legion_reader reads here must be added to
-- that list.
--
-- Every statement can run again over what it made: ADD INDEX IF NOT EXISTS, CREATE OR REPLACE VIEW
-- and GRANT.

CREATE OR REPLACE VIEW events.issue_timeline_scoped
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, s.issue_type AS issue_type, s.position AS position, s.from_at AS from_at,
    if(s.open, greatest(s.to_at, as_of), s.to_at) AS to_at,
    if(s.open, dateDiff('millisecond', s.from_at, to_at) / 60000, s.minutes) AS minutes,
    s.kind AS kind, s.segment AS segment, s.state AS state, s.person AS person, s.detail AS detail,
    if(startsWith(s.ref, 'pr/') AND ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) = 0
        OR extract(s.ref, '^pr/(.+)#[0-9]+$') IN (SELECT repository FROM events.private_repositories)), '', s.ref) AS ref,
    s.open AS open, computed_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN segments AS s
WHERE project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
    AND project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_intervals_scoped
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (computed_at) FROM events.issue_timeline_scoped(project = {project:String}, issue = {issue:String});

CREATE OR REPLACE VIEW events.issue_state_spans_scoped
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.field AS field, s.role AS role, s.step AS step, s.value AS value,
    s.started_at AS started_at, s.ended_at AS ended_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN spans AS s
WHERE project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
    AND project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_pull_requests_scoped
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, toLowCardinality(p.repo) AS repo, p.number AS number, p.opened_at AS opened_at,
    p.reviewed_at AS reviewed_at, p.approved_at AS approved_at, p.queued_at AS queued_at, p.merged_at AS merged_at,
    p.closed_at AS closed_at, p.code_owner_wait_s AS code_owner_wait_s, p.queue_wait_s AS queue_wait_s,
    p.awaiting_approval_since AS awaiting_approval_since, p.in_queue_since AS in_queue_since,
    p.queue_removals AS queue_removals, p.queue_stays AS queue_stays
FROM events.issue_timeline_rows FINAL
ARRAY JOIN pull_requests AS p
WHERE project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
    AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND p.repo NOT IN (SELECT repository FROM events.private_repositories);

-- events.stage_visits_public of 20261227063100_stage_visits_check_steps_bounded, its scope in the subquery
-- that reads the stored rows.
CREATE OR REPLACE VIEW events.stage_visits_scoped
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
    -- open (the visit has not ended), no_head (it holds no public result naming a revision), none
    -- (no public attempt yet), ambiguous (two or more at the first time), or linked to the first.
    CAST(multiIf(v.ended_at IS NULL, ('open', '', NULL), empty(keys), ('no_head', '', NULL), empty(successors), ('none', '', NULL),
            length(successors) > 1 AND successors[2].at = successors[1].at, ('ambiguous', '', NULL),
            ('linked', if(successors[1].attempt_id != '', successors[1].attempt_id, successors[1].id),
                toNullable(successors[1].at))),
        'Tuple(state String, id String, at Nullable(DateTime64(3, \'UTC\')))') AS next_check
FROM (
    -- For each visit, of the public results after its end that answer a check it holds a public
    -- result of, at that result's revision: the first of each such check and revision, oldest first,
    -- and twice where another of them shares its time. One sort of the results and the visits' ends
    -- finds them, as events.stage_visits' next_candidates.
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
        -- The issue's results of public projects' checks, from every visit; and for
        -- each visit, the (check issue, check, revision) of its public results that name a revision.
        SELECT project, issue_key, visits,
            arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]),
                arrayFlatten(arrayMap(y -> y.checks, visits))) AS public_results,
            arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit),
                arrayFilter(c -> c.commit != '' AND has(public_keys, splitByChar('-', c.check_issue)[1]), y.checks))), visits) AS visit_keys
        FROM events.issue_timeline_rows FINAL
        WHERE project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
            AND project IN (SELECT project_key FROM events.public_projects)
    )
)
ARRAY JOIN visits AS v, visit_keys AS keys, visit_successors AS successors
WHERE NOT startsWith(v.vid, 'check/') OR has(public_keys, splitByChar('-', v.checks[1].check_issue)[1]);

-- events.issue_lives of 20261224013000_issue_lives_starting_state, its scope and events.issue_lives_public's
-- rule in the read of events.issue_facts under the GROUP BY, whose key holds project.
CREATE OR REPLACE VIEW events.issue_lives_scoped
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, last_title AS title,
    if(length(type_labels) = 1, substring(type_labels[1], 6), 'unknown') AS issue_type,
    multiIf(empty(type_labels), 'no type: label',
        length(type_labels) > 1, concat('several type: labels: ', arrayStringConcat(type_labels, ', ')),
        '') AS type_reason,
    last_labels AS labels, filed AS filed_at,
    status_to[-1] AS status, status_at, status_to, blocked_at, blocked_by_sets AS blocked_by, assignee_at, assignee_to,
    multiIf(status_to[-1] != 'done', NULL, length(status_to) > 1 OR filed_in_store, toNullable(status_at[-1]), first_closed) AS done_at,
    toUInt16(countEqual(arraySlice(status_to, if(filed_in_store, 1, 2)), 'done')) AS done_count,
    last_closed AS closed_at, last_event_at
FROM (
    SELECT project, issue_key,
        argMaxIf(title, (issued_at, event_id), whole) AS last_title,
        argMaxIf(labels, (issued_at, event_id), whole) AS last_labels,
        arrayFilter(label -> startsWith(label, 'type:'), last_labels) AS type_labels,
        ifNull(minIf(created_at, created_at IS NOT NULL), min(issued_at)) AS filed,
        argMaxIf(closed_at, (issued_at, event_id), whole) AS last_closed,
        argMinIf(closed_at, (issued_at, event_id), whole) AS first_closed,
        max(issued_at) AS last_event_at,
        arraySort(x -> (x.1, x.2), groupArrayIf((issued_at, event_id, status, type), status != '')) AS statuses,
        statuses[1].4 = 'issue.created' AS filed_in_store,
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
    WHERE issue_key != '' AND project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
        AND project IN (SELECT project_key FROM events.public_projects)
    GROUP BY project, issue_key
    HAVING notEmpty(status_moves)
);

CREATE OR REPLACE VIEW events.issue_pull_requests_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, toLowCardinality(p.repo) AS repo, p.number AS number, p.opened_at AS opened_at,
    p.reviewed_at AS reviewed_at, p.approved_at AS approved_at, p.queued_at AS queued_at, p.merged_at AS merged_at,
    p.closed_at AS closed_at, p.code_owner_wait_s AS code_owner_wait_s, p.queue_wait_s AS queue_wait_s,
    p.awaiting_approval_since AS awaiting_approval_since, p.in_queue_since AS in_queue_since,
    p.queue_removals AS queue_removals, p.queue_stays AS queue_stays
FROM events.issue_timeline_rows FINAL
ARRAY JOIN pull_requests AS p
WHERE (project, issue_key) IN (SELECT splitByChar('-', k)[1], k FROM (SELECT arrayJoin(splitByChar(',', {issues:String})) AS k))
    AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND p.repo NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.issue_state_spans_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.field AS field, s.role AS role, s.step AS step, s.value AS value,
    s.started_at AS started_at, s.ended_at AS ended_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN spans AS s
WHERE (project, issue_key) IN (SELECT splitByChar('-', k)[1], k FROM (SELECT arrayJoin(splitByChar(',', {issues:String})) AS k))
    AND project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.ci_runs_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_runs
WHERE repository IN (SELECT arrayJoin(splitByChar(',', {repositories:String})))
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.dispatch_events_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events
WHERE (project, issue_key) IN (SELECT splitByChar('-', k)[1], k FROM (SELECT arrayJoin(splitByChar(',', {issues:String})) AS k))
    AND ({event_ids:String} = '' OR event_id IN (SELECT toUInt64OrZero(arrayJoin(splitByChar(',', {event_ids:String})))))
    AND project_key IN (SELECT project_key FROM events.public_projects)
    AND (type NOT IN ('result.recorded', 'result.retracted') OR JSONExtractString(payload, 'issue') = ''
        OR splitByChar('-', JSONExtractString(payload, 'issue'))[1] IN (SELECT project_key FROM events.public_projects));

ALTER TABLE events.ci_runs ADD INDEX IF NOT EXISTS written_at_minmax written_at TYPE minmax GRANULARITY 1;

CREATE OR REPLACE VIEW events.ci_runs_written_since
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_runs
WHERE written_at >= {since:DateTime64(3, 'UTC')}
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.stage_visit_segments_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (private_repo_count)
FROM events.stored_visit_segments
WHERE project = {project:String} AND ({issues:String} = '' OR issue_key IN (SELECT arrayJoin(splitByChar(',', {issues:String}))))
    AND private_repo_count = 0 AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;

-- events.issue_segment_figures over events.issue_timeline's read of the stored rows, of one project's
-- named issues.
CREATE OR REPLACE VIEW events.issue_segment_figures_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, s.issue_type AS issue_type, s.kind AS kind, s.segment AS segment,
    count() AS segments,
    sum(if(s.open, dateDiff('millisecond', s.from_at, greatest(s.to_at, as_of)) / 60000, s.minutes)) AS minutes,
    max(s.open) AS open,
    max(r.computed_at) AS computed_at
FROM events.issue_timeline_rows AS r FINAL
ARRAY JOIN r.segments AS s
WHERE r.project = {project:String} AND r.issue_key IN {keys:Array(String)}
GROUP BY project, issue_key, issue_type, kind, segment;

CREATE OR REPLACE VIEW events.issue_stage_figures_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, v.issue_type AS issue_type, v.stage AS stage,
    count() AS visits,
    countIf(v.open = 1) AS open_visits,
    arrayFold((acc, x) -> (acc.1 + greatest(x.2 - greatest(x.1, acc.2), toInt64(0)), greatest(acc.2, x.2)),
        arraySort(groupArrayIf((toUnixTimestamp64Milli(assumeNotNull(v.started_at)), toUnixTimestamp64Milli(assumeNotNull(v.ended_at))),
            v.minutes IS NOT NULL)),
        (toInt64(0), toInt64(0))).1 / 60000 AS minutes,
    countIf(v.return_row != '') AS send_backs,
    countIf(v.visit > 1) AS repeat_visits,
    minutes - sumIf(greatest(ifNull(v.minutes, 0), 0), v.visit = 1) AS repeat_minutes,
    minIf(v.started_at, v.open = 1) AS open_since,
    max(r.computed_at) AS computed_at
FROM events.issue_timeline_rows AS r FINAL
ARRAY JOIN r.visits AS v
WHERE r.project = {project:String} AND r.issue_key IN {keys:Array(String)}
GROUP BY project, issue_key, issue_type, stage;

GRANT ON CLUSTER events SELECT ON events.issue_timeline_scoped, SELECT ON events.issue_intervals_scoped,
    SELECT ON events.issue_state_spans_scoped, SELECT ON events.issue_pull_requests_scoped, SELECT ON events.stage_visits_scoped,
    SELECT ON events.issue_lives_scoped, SELECT ON events.issue_pull_requests_of, SELECT ON events.issue_state_spans_of,
    SELECT ON events.ci_runs_of, SELECT ON events.dispatch_events_of, SELECT ON events.ci_runs_written_since,
    SELECT ON events.stage_visit_segments_of
    TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.issue_segment_figures_of, SELECT ON events.issue_stage_figures_of
    TO legion_dispatch_reader;
