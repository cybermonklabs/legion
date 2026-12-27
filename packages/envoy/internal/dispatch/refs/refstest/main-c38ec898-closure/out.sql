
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
			select x.id, not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'comment' and hidden_node.id = x.id::text and /* visibility predicate: comment */hidden_node.visibility <> 'project' and not /* visibility predicate: comment */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) as visible from comments x where x.issue_key = $1
		),
		own_messages as (
			select x.id, not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'message' and hidden_node.id = x.id::text and /* visibility predicate: message */hidden_node.visibility <> 'project' and not /* visibility predicate: message */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) as visible from messages x where x.issue_key = $1
		),
		own_asks as (
			select x.id, not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'ask' and hidden_node.id = x.id::text and /* visibility predicate: ask */hidden_node.visibility <> 'project' and not /* visibility predicate: ask */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) as visible from asks x where x.issue_key = $1
		),
		sources (kind, id) as (
			select 'artifact', o.id::text from own_documents o where o.visible
			union all select 'comment', o.id::text from own_comments o where o.visible
			union all select 'message', o.id::text from own_messages o where o.visible
			union all select 'ask', o.id::text from own_asks o where o.visible
		),
		own (kind, id) as (
			select 'issue', $1::text
			union all select 'artifact', o.ref_key from own_documents o
			union all select s.kind, s.id from sources s where s.kind <> 'artifact'
		),
		block_links (from_kind, from_id, kind, to_kind, to_id, counts) as (
			select 'artifact', o.id::text, r.kind, r.to_kind, r.to_id, r.counts
			from own_documents o
			cross join lateral (
				select r.kind, r.to_kind, r.to_id,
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
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) as counts
				from block_refs r
				where r.artifact_id = o.id
				offset 0
			) r
			where o.visible
			union all
			select 'ask', o.id::text, r.kind, r.to_kind, r.to_id, r.counts
			from own_asks o
			cross join lateral (
				select r.kind, r.to_kind, r.to_id,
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
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) as counts
				from ask_block_refs r left join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
				where r.ask_id = o.id
				offset 0
			) r
			where o.visible
		),
		links (kind, to_kind, to_id, via_kind, via_id) as (
			select r.kind, r.to_kind, r.to_id, s.kind, s.id
			from sources s
			cross join lateral (
				select r.kind, r.to_kind, r.to_id from refs r
				where r.from_kind = s.kind and r.from_id = s.id
				offset 0
			) r
			where not exists (
				select 1 from block_links h
				where r.kind = 'mentions' and h.from_kind = s.kind and h.from_id = s.id
				  and h.to_kind = r.to_kind and h.to_id = r.to_id
			)
			union all
			select b.kind, b.to_kind, b.to_id, b.from_kind, b.from_id from block_links b where b.counts
		),
		far (node_kind, node_id, kind, via_kind, via_id, address) as (
			select coalesce(item_block.kind, case when r.to_kind = 'block' then 'artifact' else r.to_kind end),
				       coalesce(item_block.id, case when r.to_kind = 'block' then coalesce(split_part(block_target.node_id, '#', 1), block_target.ask_document) else r.to_id end), r.kind, r.via_kind, r.via_id, r.to_kind = 'artifact'
			from links r
			left join lateral (
				select coalesce(probe.node_id, case when moved.kind = 'block' then moved.id end) as node_id,
				       case when moved.kind = 'ask' then moved.id end as ask_id,
				       case when moved.kind = 'ask' then (
				           select asked_in.ref_key from asks moved_ask
				           join artifacts asked_in on asked_in.id = moved_ask.block_artifact_id
				           where moved_ask.id = moved.id::uuid) end as ask_document
				from (select (select d.node_id from document_blocks d where d.node_id = r.to_id limit 1) as node_id) probe
				left join lateral (
					select reach.kind, reach.id from moved_to_reach(r.to_id) reach where probe.node_id is null offset 0
				) moved on true
				where r.to_kind = 'block'
				offset 0
			) block_target on true
			left join lateral (
				select 'comment', b.comment_id::text from comment_blocks b
				where r.to_kind = 'comment_block' and b.node_id = r.to_id and b.position is not null
				union all
				select 'message', b.message_id::text from message_blocks b
				where r.to_kind = 'message_block' and b.node_id = r.to_id and b.position is not null
				union all
				select 'ask', b.ask_id::text from ask_blocks b
				where r.to_kind = 'ask_block' and b.node_id = r.to_id and b.position is not null
				limit 1
			) item_block (kind, id) on true
			where ((r.to_kind in ('artifact', 'block') and (r.to_kind = 'artifact' or block_target.node_id is not null or block_target.ask_document is not null)) or r.to_kind not in ('artifact', 'block'))
			  and (r.to_kind not in ('comment_block', 'message_block', 'ask_block') or item_block.id is not null)
			  and (r.to_kind <> 'block' or not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'block' and hidden_node.id = block_target.node_id and /* visibility predicate: block */hidden_node.visibility <> 'project' and not /* visibility predicate: block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)) and not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'ask' and hidden_node.id = block_target.ask_id and /* visibility predicate: ask */hidden_node.visibility <> 'project' and not /* visibility predicate: ask */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)) and true)))
			  and (r.to_kind not in ('comment_block', 'message_block', 'ask_block') or /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) and coalesce($2::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($2::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case r.to_kind when 'lens_block' then 'block' else r.to_kind end) and visible_node.id = r.to_id), true)))
		)
		select f.node_kind, f.node_id, array_agg(distinct f.kind order by f.kind),
		       (min(array[f.via_kind, f.via_id]))[1], (min(array[f.via_kind, f.via_id]))[2], case when f.node_kind = 'artifact' and bool_or(f.address) then block_moved_to(f.node_id) end
		from far f
		where not exists (select 1 from own x where x.kind = f.node_kind and x.id = f.node_id)
		group by f.node_kind, f.node_id
