-- events.stage_stats and events.issue_type_summaries read, of each stored visit and segment, only
-- the fields they count (INFRA-979: Dispatch's Legion board, which reads both over a project's last
-- 7 days as legion_dispatch_reader, failed from 2026-12-25 04:42Z).
--
-- Each joined `ARRAY JOIN visits AS v` or `ARRAY JOIN segments AS s` over every stored row of the
-- project, and ClickHouse reads an array joined so whole: every field of every element (a visit's
-- sessions, checks and hand-off text among them), whatever fields the view then names. So a read grew
-- with every visit and segment the project's issues ever had, at the width of the whole tuple, and
-- not with the window. After the history loads of 2026-12-25, the read of stage_stats over INFRA's
-- 7 days reached the role's 200,000,000 bytes (Code 307 at 192 MiB; 43 to 60 MiB on 2026-12-24), and
-- issue_type_summaries, which the board reads next, reads the visits twice more and stage_stats too.
--
-- Each view now joins the subcolumns of the fields it names (`ARRAY JOIN visits.stage AS stage`),
-- which ClickHouse reads alone: stage_stats 4 fields of a visit and 7 of a segment,
-- issue_type_summaries 5 of a visit. The rules and the columns do not change, and each part of a view
-- gives its aggregates the same rows as before. On a local store of one project's 3,000 issues with
-- 107,000 visits and 221,000 segments, most before the window, stage_stats read 175 MB before and
-- 20 MB now, and issue_type_summaries failed at 195 MiB before and reads 27 MB now; with a third of
-- that history, 60 MB and 7 MB, 150 MB and 10 MB.
--
-- A read still grows with the project's history, at the width of the fields it names. A time bound
-- stored in each row would not narrow it: the table is sorted by project and issue key, ClickHouse
-- reads whole granules of 256 rows, and an issue not done has a segment open to now, which every
-- window that ends now holds. On that store each of the project's 12 granules held such an issue, and
-- a read that filtered by a stored bound, with a minmax index on it, read the same bytes.

-- As 20261222030000_issue_timeline writes it, with the subcolumns above.
CREATE OR REPLACE VIEW events.stage_stats
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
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
    SELECT project, issue_type, 'stage' AS kind, stage AS segment, minutes AS length_minutes,
        CAST(NULL AS Nullable(Float64)) AS window_minutes
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN visits.issue_type AS issue_type, visits.stage AS stage, visits.ended_at AS ended_at, visits.minutes AS minutes
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
        AND ended_at >= since AND ended_at < until AND minutes IS NOT NULL
    UNION ALL
    SELECT project, issue_type, kind, segment,
        if(kind = 'wait' AND NOT open AND to_at >= since AND to_at < until, toNullable(minutes), NULL),
        toNullable(dateDiff('millisecond', greatest(from_at, since), least(if(open, as_of, to_at), until)) / 60000)
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN segments.issue_type AS issue_type, segments.kind AS kind, segments.segment AS segment, segments.minutes AS minutes,
        segments.from_at AS from_at, segments.to_at AS to_at, segments.open AS open
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND from_at < until AND if(open, as_of, to_at) > since
)
GROUP BY project, issue_type, kind, segment
HAVING ended > 0 OR hours > 0;

-- As 20261222150034_handoff_waits writes it, with the subcolumns above.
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
    SELECT project, issue_type, 'open', assumeNotNull(started_at), dateDiff('millisecond', assumeNotNull(started_at), as_of) / 60000, ''
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN visits.issue_type AS issue_type, visits.started_at AS started_at, visits.open AS open, visits.issue_done AS issue_done,
        visits.wait_at AS wait_at
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND open AND started_at IS NOT NULL AND NOT issue_done AND empty(wait_at)
    UNION ALL
    SELECT project, issue_type, 'waiting', until, 0, ''
    FROM events.issue_timeline_rows FINAL
    ARRAY JOIN visits.issue_type AS issue_type, visits.open AS open, visits.issue_done AS issue_done, visits.wait_at AS wait_at
    WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}
        AND open AND NOT issue_done AND notEmpty(wait_at)
    UNION ALL
    SELECT project, issue_type, 'share', until, share, concat(kind, ' ', segment)
    FROM events.stage_stats(issues = {issues:String}, since = since, until = until)
)
GROUP BY project, issue_type;
