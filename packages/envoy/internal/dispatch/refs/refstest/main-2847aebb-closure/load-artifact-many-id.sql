
		select a.id::text, a.ref_key, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.name, a.kind, a.is_primary,
		       a.created_by, a.created_at, latest.authors, latest.created_at, deletion.deleted_at, deletion.deleted_by, stored_row.stored_state, stored_row.stored_visibility, retirement.retired is not null
		from artifacts a
		left join lateral (
			select v.authors, v.created_at from artifact_versions v
			where v.artifact_id = a.id order by v.number desc limit 1
		) latest on true
		left join lateral (
			select true as retired from artifact_retirements r where r.artifact_id = a.id limit 1
		) retirement on true
		left join lateral (
			select d.deleted_at, d.deleted_by from artifact_deletions d where d.artifact_id = a.id limit 1
		) deletion on true
		left join lateral (select stored_node.state as stored_state, /* the node's stored state and visibility */stored_node.visibility as stored_visibility from graph_nodes stored_node
		where stored_node.kind = 'artifact' and stored_node.id = a.ref_key
		offset 0) stored_row on true
		where a.id::text = any($1) and /* visibility predicate: artifact */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = a.ref_key), true) and true)
