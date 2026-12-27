
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_revision, b.changed_at, b.removed_at,
		       t.id::text, t.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), coalesce(b.made_by, t.author),
		       b.type, stored_visible.stored_state, stored_visible.stored_visibility, null::timestamptz, null::timestamptz, null::jsonb
		from ask_blocks b
		join asks t on t.id = b.ask_id
		left join issues i on i.key = t.issue_key
		left join artifacts a on a.id = t.artifact_id
		left join lateral (
			select stored_visible_node.state as stored_state, /* the node's stored state and visibility */stored_visible_node.visibility as stored_visibility, /* visibility predicate: ask_block */((stored_visible_node.visibility <> 'author' or coalesce(case
		when coalesce(stored_visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(stored_visible_node.made_by->>'owner') else stored_visible_node.made_by->>'owner' end)
		when stored_visible_node.made_by->>'kind' = 'user' and coalesce(stored_visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(stored_visible_node.made_by->>'id') else stored_visible_node.made_by->>'id' end)
		when coalesce(stored_visible_node.made_by->>'id', '') <> ''
		     and (coalesce(stored_visible_node.made_by->>'kind', '') <> 'session' or stored_visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(stored_visible_node.made_by->>'kind', ''), 'id', case when coalesce(stored_visible_node.made_by->>'kind', '') = 'person' then user_threads_login(stored_visible_node.made_by->>'id') else stored_visible_node.made_by->>'id' end)
		when coalesce(stored_visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(stored_visible_node.made_by->>'service') else stored_visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)) and true) as seen
			from graph_nodes stored_visible_node
			where stored_visible_node.kind = 'ask_block' and stored_visible_node.id = b.node_id
			offset 0
		) stored_visible on true
		where b.node_id = any($1) and ($2 or b.position is not null)
		and coalesce(stored_visible.seen, true)
