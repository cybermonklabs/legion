with appended as (
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, published_at, issue_list)
			values ($1, $2, $3, coalesce(
				(select last_seq from issues where key = $1) + 1,
				(select last_seq from artifacts where id = $2) + 1,
				(select last_seq from projects where key = $3) + 1,
				0), $4, $5, $6, $7,
				case when $4 = 'message.withdrawn' then now() end, (select jsonb_build_object(
					'status', i.status,
					'labels', to_jsonb(i.labels),
					'assignee', i.assignee,
					'parent', i.parent_key)
				|| coalesce((select jsonb_build_object('resolved_priority', r.priority)
					|| case when r.ancestors is not null
						then jsonb_build_object('ancestors', r.ancestors) else '{}'::jsonb end
					from issue_resolved r
					where r.issue_key = i.key
					  and not $8::boolean),
					'{}'::jsonb)
				from issues i where i.key = $1))
			returning id, seq, created_at, null::jsonb as thread_logins, null::timestamptz as closed_at, issue_list
		), issue as (
			update issues set last_seq = appended.seq, last_event_at = appended.created_at, last_event_at_seq = appended.seq,
				updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = $1
		), artifact as (
			update artifacts set last_seq = appended.seq from appended where artifacts.id = $2
		), project as (
			update projects set last_seq = appended.seq from appended where projects.key = $3
		)
		select id, seq, created_at, thread_logins, closed_at, issue_list from appended
