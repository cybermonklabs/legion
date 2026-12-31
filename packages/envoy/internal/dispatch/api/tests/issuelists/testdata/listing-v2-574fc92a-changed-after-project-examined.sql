with recursive changed_candidates as (
		select i.*, 1 as examined, (case when false then 1 else 0 end) as passed
		from (select l.key, l.last_event_id
			from issue_last_event l
			where l.last_event_id > $2 and l.last_event_id <= $3 and l.project_key = any($1::text[])
			order by l.project_key, l.last_event_id, l.key
			limit 1) i
		union all
		select i.*, w.examined + 1, w.passed + (case when false then 1 else 0 end)
		from changed_candidates w
		cross join lateral (select l.key, l.last_event_id
			from issue_last_event l
			where (l.last_event_id, l.key) > (w.last_event_id, w.key) and l.last_event_id <= $3 and l.project_key = any($1::text[])
			order by l.project_key, l.last_event_id, l.key
			limit 1) i
		where w.examined < 1000
	)
	select count(*), coalesce(max(i.last_event_id), 0)
	from changed_candidates i
