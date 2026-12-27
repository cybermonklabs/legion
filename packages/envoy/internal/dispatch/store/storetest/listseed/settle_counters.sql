
	with issue_top as (
		update issues i set last_seq = e.seq, last_event_at = e.created_at, last_event_at_seq = e.seq
		from (select distinct on (issue_key) issue_key, seq, created_at from events
		      where issue_key in (select key from issues where project_key in ('LS', 'LT'))
		      order by issue_key, seq desc) e
		where e.issue_key = i.key
		returning 1
	), artifact_top as (
		update artifacts a set last_seq = e.top
		from (select artifact_id, max(seq) as top from events
		      where artifact_id in (select id from artifacts where project_key in ('LS', 'LT'))
		      group by artifact_id) e
		where e.artifact_id = a.id
		returning 1
	)
	update projects p set last_seq = e.top
	from (select project_key, max(seq) as top from events where project_key in ('LS', 'LT') group by project_key) e
	where e.project_key = p.key