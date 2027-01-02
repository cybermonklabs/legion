-- events.issue_stage_figures and events.stage_visit_versions leave check runs out. A check run is the
-- row of events.stage_visits, its vid `check/<the first result's id>`, that holds results recorded
-- outside every visit, so that each result has one place. It is no visit. REFERENCE.md ("A check run
-- is no visit") says which visit holds a result.
--
-- events.stage_stats and events.issue_type_summaries count visits with a length or an open start, and
-- a check run has neither. events.issue_intervals and the stored segments leave check runs out.
--
-- The public views read these two by name. Both read the stored rows, and no stored row changes, so
-- nothing has to be computed again.
--
-- Every statement can run again over what it made, and each view keeps its grants, by name.
CREATE OR REPLACE VIEW events.issue_stage_figures
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    toUnixTimestamp64Milli(assumeNotNull(v.started_at)) AS from_ms,
    toUnixTimestamp64Milli(assumeNotNull(v.ended_at)) AS to_ms,
    ifNull(v.started_at < v.ended_at, 0) AS timed,
    intervalLengthSumIf(from_ms, to_ms, timed) AS stage_ms,
    intervalLengthSumIf(from_ms, to_ms, timed AND v.visit = 1) AS first_ms
SELECT project, issue_key, v.issue_type AS issue_type, v.stage AS stage,
    count() AS visits,
    countIf(v.open = 1) AS open_visits,
    stage_ms / 60000 AS minutes,
    countIf(v.return_row != '') AS send_backs,
    countIf(v.visit > 1) AS repeat_visits,
    (stage_ms - first_ms) / 60000 AS repeat_minutes,
    minIf(v.started_at, v.open = 1) AS open_since,
    max(r.computed_at) AS computed_at
FROM events.issue_timeline_rows AS r FINAL
ARRAY JOIN r.visits AS v
-- A check run holds the results that no visit holds, and is no visit.
WHERE NOT startsWith(v.vid, 'check/')
GROUP BY project, issue_key, issue_type, stage;

CREATE OR REPLACE VIEW events.stage_visit_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    'Tuple(stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, \'UTC\')), start_record String)' AS visit_row,
    'Tuple(vid String, has_role_line Bool, has_base_line Bool, role_files String, base String)' AS start_row
SELECT * EXCEPT (s, role_gap, base_gap) FROM (
    SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at,
        v.start_record AS start_record,
        -- The `Stage started` comment that starts the visit; the empty tuple for a visit no such
        -- comment starts.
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
                -- A check run holds the results that no visit holds, and is no visit.
                arrayMap(x -> CAST((x.stage, x.visit, x.vid, x.started_at, x.start_record), visit_row),
                    arrayFilter(x -> NOT startsWith(x.vid, 'check/'), visits)) AS visits,
                CAST([], concat('Array(', start_row, ')')) AS starts
            FROM events.issue_timeline_rows FINAL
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
