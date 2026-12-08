-- The fixed query of the backlink count's queue: the age, in whole milliseconds at the report's
-- time $2, of the oldest mark that the count definition $1 has not acknowledged, which is the oldest
-- of its oldest raw mark it has not taken, in the shared inbox or in its own queue, and its oldest
-- issue mark, and 0 when it owes none. It reads no other definition's queue rows.
-- refs/backlink_report.go embeds it and runs it in the report's own snapshot and at the same time
-- as its own computation of that age, with which it shares no code, and records both ages in one
-- row of backlink_count_reports, so a row whose two ages differ shows that one of them is wrong.
select coalesce(floor(extract(epoch from $2::timestamptz - least((select min(m.at) from public.backlink_marks m), (select min(q.at) from public.backlink_mark_queue q where q.definition_id = $1), (select min(i.at) from public.backlink_issue_marks i where i.definition_id = $1))) * 1000), 0)::bigint as oldest_mark_age_ms;
