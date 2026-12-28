-- A stage's minutes count each instant of the stage once (INFRA-979 row 57). events.issue_stage_figures
-- added up the minutes of every ended visit of a stage, so where two visits of one stage of an
-- issue overlap in time it counted the overlap twice: in the week of 2026-12-21, LINUX-2281's
-- implementer read 950.9 minutes, where its visits 1 and 6 overlap by 2.66 hours and Dispatch's
-- step runs sum to 791.4.
--
--   - minutes is the length of the union of the stage's ended visits: the visits sorted by start,
--     each adding only the time past the latest end before it. A visit inside another adds
--     nothing, visits that do not overlap add up as before, and each stage of an issue takes its
--     own union, so visits of two stages that overlap count in both.
--   - repeat_minutes is the time the repeat visits add to the first visit: minutes less the first
--     visit's own, so an overlap of the first visit and a repeat counts once, in the first.
--   - visits, open_visits, send_backs, repeat_visits and open_since are as before: two visits that
--     overlap are still two visits, each with its own start, end and records.
--
-- The other views that read the stored visits or segments add up no visits: events.issue_segment_figures
-- and events.stage_stats' hours and share add up the stored segments (events.issue_intervals), which
-- cut each issue's open time into pieces that do not overlap, so each instant is in one segment.
-- events.stage_stats' ended, p50_minutes and p90_minutes take each visit's own length, and
-- events.issue_type_summaries counts open visits and their ages. They do not change.
-- events.issue_stage_figures_public reads this view by name and keeps its columns.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW, which keeps the view's
-- grants, by name.
CREATE OR REPLACE VIEW events.issue_stage_figures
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
GROUP BY project, issue_key, issue_type, stage;
