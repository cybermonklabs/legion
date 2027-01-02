-- events.issue_stage_figures counts an instant that several ended visits of one stage share once:
-- minutes is the length of the visits' union, and repeat_minutes what the visits numbered above 1 add
-- to those numbered 1. REFERENCE.md ("events.issue_stage_figures") says what each column holds.
--
-- events.stage_stats and events.issue_type_summaries take their hours and shares from the stored
-- segments, which do not overlap, so they read none of these minutes.
--
-- The statement can run again over what it made, and the view keeps its grants, by name.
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
GROUP BY project, issue_key, issue_type, stage;
