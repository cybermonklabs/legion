
		with own_documents as (
			select a.id, a.ref_key, not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'artifact' and hidden_node.id = a.ref_key and /* visibility predicate: artifact */hidden_node.visibility <> 'project' and not /* visibility predicate: artifact */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) as visible
			from artifacts a where a.issue_key = $1
		),
		own_comments as (
			select x.id from comments x where x.issue_key = $1 and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'comment' and hidden_node.id = x.id::text and /* visibility predicate: comment */hidden_node.visibility <> 'project' and not /* visibility predicate: comment */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
		),
		own_messages as (
			select x.id from messages x where x.issue_key = $1 and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'message' and hidden_node.id = x.id::text and /* visibility predicate: message */hidden_node.visibility <> 'project' and not /* visibility predicate: message */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
		),
		own_asks as (
			select x.id from asks x where x.issue_key = $1 and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'ask' and hidden_node.id = x.id::text and /* visibility predicate: ask */hidden_node.visibility <> 'project' and not /* visibility predicate: ask */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
		),
		targets (kind, id) as (
			select 'issue', $1::text where not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'issue' and hidden_node.id = $1::text and /* visibility predicate: issue */hidden_node.visibility <> 'project' and not /* visibility predicate: issue */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
			union all
			select 'artifact', o.ref_key from own_documents o where o.visible
			union all
			select 'block', d.node_id from own_documents o join document_blocks d on d.artifact_id = o.id
			where o.visible and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'block' and hidden_node.id = d.node_id and /* visibility predicate: block */hidden_node.visibility <> 'project' and not /* visibility predicate: block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
			union all
			select 'comment', o.id::text from own_comments o
			union all
			select 'comment_block', b.node_id
			from own_comments o
			cross join lateral (
				select b.node_id from comment_blocks b
				where b.comment_id = o.id and b.position is not null
				offset 0
			) b
			where not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'comment_block' and hidden_node.id = b.node_id and /* visibility predicate: comment_block */hidden_node.visibility <> 'project' and not /* visibility predicate: comment_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
			union all
			select 'message', o.id::text from own_messages o
			union all
			select 'message_block', b.node_id
			from own_messages o
			cross join lateral (
				select b.node_id from message_blocks b
				where b.message_id = o.id and b.position is not null
				offset 0
			) b
			where not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'message_block' and hidden_node.id = b.node_id and /* visibility predicate: message_block */hidden_node.visibility <> 'project' and not /* visibility predicate: message_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
			union all
			select 'ask', o.id::text from own_asks o
			union all
			select 'ask_block', b.node_id
			from own_asks o
			cross join lateral (
				select b.node_id from ask_blocks b
				where b.ask_id = o.id and b.position is not null
				offset 0
			) b
			where not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'ask_block' and hidden_node.id = b.node_id and /* visibility predicate: ask_block */hidden_node.visibility <> 'project' and not /* visibility predicate: ask_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
		),
		keys (kind, ids) as (
			select t.kind, array_agg(t.id) from targets t where t.kind not in ('block', 'comment_block', 'message_block', 'ask_block') group by t.kind
		),
		ranges (kind, low, high, via_kind, via_id) as (
			select 'block', o.ref_key || '#', o.ref_key || '$', 'artifact', o.ref_key from own_documents o where o.visible
			union all
			select 'comment_block', 'comment/' || o.id::text || '#', 'comment/' || o.id::text || '$', 'comment', o.id::text from own_comments o
			union all
			select 'message_block', 'message/' || o.id::text || '#', 'message/' || o.id::text || '$', 'message', o.id::text from own_messages o
			union all
			select 'ask_block', 'ask/' || o.id::text || '#', 'ask/' || o.id::text || '$', 'ask', o.id::text from own_asks o
		),
		block_links (from_kind, from_id, kind, to_kind, to_id, counts, via_kind, via_id) as (
			select r.*, r.to_kind, r.to_id
			from keys k
			cross join lateral (
				select 'artifact', r.artifact_id::text, r.kind, r.to_kind, r.to_id,
					(r.kind = 'mentions' or r.kind = any($3::text[])) and (case when r.node_kind is null
		then r.to_types is null or block_ref_listed(r.to_types, r.to_id)
		else r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_node, r.kind), r.to_id) end) and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'block' and hidden_node.id = r.from_node and /* visibility predicate: block */hidden_node.visibility <> 'project' and not /* visibility predicate: block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from block_refs r
				where r.to_kind = k.kind and r.to_id = any(k.ids)
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			union all
			select r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select 'artifact', r.artifact_id::text, r.kind, r.to_kind, r.to_id,
					(r.kind = 'mentions' or r.kind = any($3::text[])) and (case when r.node_kind is null
		then r.to_types is null or block_ref_listed(r.to_types, r.to_id)
		else r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_node, r.kind), r.to_id) end) and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'block' and hidden_node.id = r.from_node and /* visibility predicate: block */hidden_node.visibility <> 'project' and not /* visibility predicate: block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from block_refs r
				where r.to_kind in ('block', 'comment_block', 'message_block', 'ask_block') and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)
			union all
			select r.*, r.to_kind, r.to_id
			from keys k
			cross join lateral (
				select 'comment', r.comment_id::text, r.kind, r.to_kind, r.to_id,
					b.position is not null and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'comment_block' and hidden_node.id = r.from_node and /* visibility predicate: comment_block */hidden_node.visibility <> 'project' and not /* visibility predicate: comment_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from comment_block_refs r left join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
				where r.to_kind = k.kind and r.to_id = any(k.ids)
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			union all
			select r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select 'comment', r.comment_id::text, r.kind, r.to_kind, r.to_id,
					b.position is not null and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'comment_block' and hidden_node.id = r.from_node and /* visibility predicate: comment_block */hidden_node.visibility <> 'project' and not /* visibility predicate: comment_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from comment_block_refs r left join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
				where r.to_kind in ('block', 'comment_block', 'message_block', 'ask_block') and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)
			union all
			select r.*, r.to_kind, r.to_id
			from keys k
			cross join lateral (
				select 'message', r.message_id::text, r.kind, r.to_kind, r.to_id,
					b.position is not null and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'message_block' and hidden_node.id = r.from_node and /* visibility predicate: message_block */hidden_node.visibility <> 'project' and not /* visibility predicate: message_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from message_block_refs r left join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
				where r.to_kind = k.kind and r.to_id = any(k.ids)
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			union all
			select r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select 'message', r.message_id::text, r.kind, r.to_kind, r.to_id,
					b.position is not null and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'message_block' and hidden_node.id = r.from_node and /* visibility predicate: message_block */hidden_node.visibility <> 'project' and not /* visibility predicate: message_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from message_block_refs r left join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
				where r.to_kind in ('block', 'comment_block', 'message_block', 'ask_block') and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)
			union all
			select r.*, r.to_kind, r.to_id
			from keys k
			cross join lateral (
				select 'ask', r.ask_id::text, r.kind, r.to_kind, r.to_id,
					b.position is not null and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'ask_block' and hidden_node.id = r.from_node and /* visibility predicate: ask_block */hidden_node.visibility <> 'project' and not /* visibility predicate: ask_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from ask_block_refs r left join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
				where r.to_kind = k.kind and r.to_id = any(k.ids)
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			union all
			select r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select 'ask', r.ask_id::text, r.kind, r.to_kind, r.to_id,
					b.position is not null and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'ask_block' and hidden_node.id = r.from_node and /* visibility predicate: ask_block */hidden_node.visibility <> 'project' and not /* visibility predicate: ask_block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true))
				from ask_block_refs r left join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
				where r.to_kind in ('block', 'comment_block', 'message_block', 'ask_block') and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id, counts)
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)
		),
		links (from_kind, from_id, kind, via_kind, via_id) as (
			select r.from_kind, r.from_id, r.kind, r.via_kind, r.via_id
			from (
				select r.*, r.to_kind, r.to_id
			from keys k
			cross join lateral (
				select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id
				from refs r
				where r.to_kind = k.kind and r.to_id = any(k.ids)
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id)
				union all
				select r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id
				from refs r
				where r.to_kind in ('block', 'comment_block', 'message_block', 'ask_block') and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (from_kind, from_id, kind, to_kind, to_id)
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)
			) r (from_kind, from_id, kind, to_kind, to_id, via_kind, via_id)
			where not exists (
				select 1 from block_links h
				where r.kind = 'mentions' and h.from_kind = r.from_kind and h.from_id = r.from_id
				  and h.to_kind = r.to_kind and h.to_id = r.to_id
			)
			union all
			select b.from_kind, b.from_id, b.kind, b.via_kind, b.via_id from block_links b where b.counts
		),
		far (node_kind, node_id, kind, via_kind, via_id) as (
			select r.node_kind, r.node_id, r.kind, r.via[1], r.via[2]
			from (
				select l.from_kind, case when l.from_kind = 'artifact' then src.ref_key else l.from_id end, l.kind, l.via
				from (
					select l.from_kind, l.from_id, l.kind, min(array[l.via_kind, l.via_id])
					from links l
					group by l.from_kind, l.from_id, l.kind
				) l (from_kind, from_id, kind, via)
				left join lateral (
					select a.ref_key from artifacts a where l.from_kind = 'artifact' and a.id::text = l.from_id limit 1
				) src on true
			) r (node_kind, node_id, kind, via)
			where r.node_id is not null
		)
		select f.node_kind, f.node_id, array_agg(distinct f.kind order by f.kind),
		       (min(array[f.via_kind, f.via_id]))[1], (min(array[f.via_kind, f.via_id]))[2], null::text
		from far f
		where not exists (select 1 from targets x where x.kind not in ('block', 'comment_block', 'message_block', 'ask_block') and x.kind = f.node_kind and x.id = f.node_id)
		  and (f.node_kind not in ('block', 'comment_block', 'message_block', 'ask_block') or not exists (select 1 from targets b where b.kind = f.node_kind and b.id = f.node_id))
		group by f.node_kind, f.node_id
