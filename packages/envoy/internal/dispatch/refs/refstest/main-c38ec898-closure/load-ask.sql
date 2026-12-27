
		select k.id::text, k.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), k.question,
		       k.author, k.created_at, k.edited_at, edit.edited_by, doc.id::text, doc.issue_key, coalesce(doc.project_key, ''), doc.session_id, doc.slug, doc.kind, doc.is_primary,
		       case
		         when (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end) is not null then case when k.anchor->>'version' ~ '^[1-9][0-9]{0,8}$' then (k.anchor->>'version')::int end
		         when k.block_artifact_id is not null then case when first.known then first.version end
		         else k.written_version
		       end,
		       (select (select coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)::text from asks k left join artifacts ks on ks.id = (select issue_spec.id from artifacts issue_spec where issue_spec.issue_key = k.issue_key and issue_spec.is_primary)
			left join artifacts s on s.id = coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)
			where k.id = scope_source.id and /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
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
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true) and true) and /* visibility predicate: artifact */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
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
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = s.ref_key), true) and true)) as text_scope from (select k.id as id) scope_source), stored_row.stored_state, stored_row.stored_visibility
		from asks k
		left join lateral (select i.project_key from issues i where i.key = k.issue_key limit 1) i on true
		left join lateral (select a.project_key, a.slug, a.name from artifacts a where a.id = k.artifact_id limit 1) a on true
		left join lateral (
			select doc.id, doc.issue_key, doc.project_key, doc.session_id, doc.slug, doc.kind, doc.is_primary
			from artifacts doc where doc.id = case
			  when (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end) is not null then (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)
			  when k.block_artifact_id is not null then k.block_artifact_id
			  when k.kind = 'approval' then (k.approval->>'artifact_id')::uuid
			  else k.artifact_id
			end
			limit 1
		) doc on true
		left join lateral (
			select e.payload->'edited_by' as edited_by from events e
			where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and e.type = 'ask.edited'
			  and e.payload->>'id' = k.id::text
			order by e.id desc limit 1
		) edit on k.edited_at is not null
		left join lateral (
		select t.version, (t.version = 1 or exists (
		select 1 from document_indexed_versions i where i.artifact_id = t.artifact_id and i.version = t.version - 1
	)) as known,
		       v.authors, v.created_at
		from document_block_texts t
		left join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.version
		where t.artifact_id = k.block_artifact_id and t.block_id = k.block_id and t.text is not null
		order by t.version limit 1
	) first on true
		left join lateral (select stored_node.state as stored_state, /* the node's stored state and visibility */stored_node.visibility as stored_visibility from graph_nodes stored_node
		where stored_node.kind = 'ask' and stored_node.id = k.id::text
		offset 0) stored_row on true
		where k.id::text = any($1) and /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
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
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true) and true)
