
		select d.node_id, d.block_id, d.excerpt, d.text_sha256, d.changed_version, d.changed_at, changed.authors,
		       a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary, first.version, first.known, first.authors, first.created_at, stored_visible.stored_state, stored_visible.stored_visibility
		from document_blocks d
		cross join lateral (
			select a.id, a.issue_key, a.project_key, a.session_id, a.slug, a.kind, a.is_primary
			from artifacts a where a.id = d.artifact_id
				and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = a.id and deletion.deleted_at is not null)
			limit 1
		) a
		left join lateral (
			select changed.authors from artifact_versions changed
			where changed.artifact_id = d.artifact_id and changed.number = d.changed_version limit 1
		) changed on true
		left join lateral (
		select t.version, (t.version = 1 or exists (
		select 1 from document_indexed_versions i where i.artifact_id = t.artifact_id and i.version = t.version - 1
	)) as known,
		       v.authors, v.created_at
		from document_block_texts t
		left join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.version
		where t.artifact_id = d.artifact_id and t.block_id = d.block_id and t.text is not null
		order by t.version limit 1
	) first on true
		left join lateral (
			select stored_visible_node.state as stored_state, /* the node's stored state and visibility */stored_visible_node.visibility as stored_visibility, /* visibility predicate: block */((stored_visible_node.visibility <> 'author' or coalesce(case
		when coalesce(stored_visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(stored_visible_node.made_by->>'owner') else stored_visible_node.made_by->>'owner' end)
		when stored_visible_node.made_by->>'kind' = 'user' and coalesce(stored_visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(stored_visible_node.made_by->>'id') else stored_visible_node.made_by->>'id' end)
		when coalesce(stored_visible_node.made_by->>'id', '') <> ''
		     and (coalesce(stored_visible_node.made_by->>'kind', '') <> 'session' or stored_visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(stored_visible_node.made_by->>'kind', ''), 'id', case when coalesce(stored_visible_node.made_by->>'kind', '') = 'person' then user_threads_login(stored_visible_node.made_by->>'id') else stored_visible_node.made_by->>'id' end)
		when coalesce(stored_visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(stored_visible_node.made_by->>'service') else stored_visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true) as seen
			from graph_nodes stored_visible_node
			where stored_visible_node.kind = 'block' and stored_visible_node.id = d.node_id
			offset 0
		) stored_visible on true
		where d.node_id = any((select $1::text[])::text[]) and d.artifact_id = any(array(select named.id from artifacts named where named.ref_key = any((select $3::text[])::text[]))) and coalesce(stored_visible.seen, true)
