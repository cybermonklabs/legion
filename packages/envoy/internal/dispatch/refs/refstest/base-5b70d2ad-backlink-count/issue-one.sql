select to_id, count(*)::int from (select r.to_id from (with candidates as materialized (
		select r.to_id, r.from_kind, r.from_id, r.kind from refs r
		where r.to_kind = 'issue' and r.to_id = $1 and r.from_kind = any($2)
	), held as materialized (select 'artifact'::text as from_kind, artifact_id::text as from_id, to_id
		from block_refs where to_kind = 'issue' and to_id = $1
union all
select 'comment', comment_id::text, to_id from comment_block_refs where to_kind = 'issue' and to_id = $1
union all
select 'message', message_id::text, to_id from message_block_refs where to_kind = 'issue' and to_id = $1
union all
select 'ask', ask_id::text, to_id from ask_block_refs where to_kind = 'issue' and to_id = $1)
	select r.to_id, r.from_kind, r.from_id from candidates r where r.kind <> 'mentions'
	union all
	select r.to_id, r.from_kind, r.from_id from candidates r
	where r.kind = 'mentions' and not exists (
		select 1 from held h where h.from_kind = r.from_kind and h.from_id = r.from_id and h.to_id = r.to_id
	)
	offset 0) r where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) and coalesce($3::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($3::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case r.from_kind when 'lens_block' then 'block' else r.from_kind end) and visible_node.id = case r.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = r.from_id) else r.from_id end), true)) union all select r.to_id from block_refs r
			where r.to_kind = 'issue' and r.to_id = $1 and (r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and r.node_kind is null and /* visibility predicate: block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'block' and visible_node.id = r.from_node), true) and true) union all select edge.to_id from (
		with related as materialized (select r.to_id, r.from_id, r.kind from (select distinct on (t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C") t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.to_kind = 'issue' and t.to_id = $1 and t.from_kind = 'block' collate "C" and t.kind <> 'in_document' and t.kind <> 'part_of'
			order by t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C", t.seq desc) r where r.asserted and (r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id)))
		select side.to_id, bool_or(side.stated) and bool_or(side.carried) as stands,
			bool_or(bool_or(side.live)) over (partition by side.from_id collate "C") as live
		from (
			select related.to_id, related.from_id, related.kind, true as stated, false as carried, false as live
			from related
			union all
			select projected.to_id, projected.node_address, projected.kind, false, true, false
			from block_refs projected
			where projected.to_kind = 'issue' and projected.to_id = $1
				and projected.node_kind = 'block'
			union all
			select null, live.id, null, false, false, true
			from graph_nodes live
			where live.kind = 'block' and live.id = any (array(select related.from_id from related))
				and live.state <> 'gone' and /* visibility predicate: block */((live.visibility <> 'author' or coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or live.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)) and true)
		) side
		group by side.from_id collate "C", side.to_id, side.kind
	) edge where edge.stands and edge.live union all select r.to_id from (
		with links as materialized (
			select r.to_id, r.comment_id, r.block_id, r.from_node from comment_block_refs r
			where r.to_kind = 'issue' and r.to_id = $1
		), current_blocks as materialized (
			select b.comment_id, b.block_id from comment_blocks b
			where b.position is not null and b.comment_id = any(array(select comment_id from links))
			and b.block_id = any(array(select distinct block_id from links))
			and ((b.comment_id, b.block_id) in (select comment_id, block_id from links)) is true
		)
		select r.to_id from links r join current_blocks b
			on b.comment_id = r.comment_id and b.block_id = r.block_id
		where r.from_node not in (select hidden.id from graph_nodes hidden
		where hidden.kind = 'comment_block' and /* visibility predicate: comment_block */hidden.visibility <> 'project'
		and not (/* visibility predicate: comment_block */((hidden.visibility <> 'author' or coalesce(case
		when coalesce(hidden.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden.made_by->>'owner') else hidden.made_by->>'owner' end)
		when hidden.made_by->>'kind' = 'user' and coalesce(hidden.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden.made_by->>'id') else hidden.made_by->>'id' end)
		when coalesce(hidden.made_by->>'id', '') <> ''
		     and (coalesce(hidden.made_by->>'kind', '') <> 'session' or hidden.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden.made_by->>'kind', ''), 'id', case when coalesce(hidden.made_by->>'kind', '') = 'person' then user_threads_login(hidden.made_by->>'id') else hidden.made_by->>'id' end)
		when coalesce(hidden.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden.made_by->>'service') else hidden.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)) and true))
		and hidden.id = any(array(select from_node from links)))
	) r union all select r.to_id from message_block_refs r join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
			where r.to_kind = 'issue' and r.to_id = $1 and b.position is not null and /* visibility predicate: message_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message_block' and visible_node.id = r.from_node), true) and true) union all select r.to_id from ask_block_refs r join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
			where r.to_kind = 'issue' and r.to_id = $1 and b.position is not null and /* visibility predicate: ask_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask_block' and visible_node.id = r.from_node), true) and true) union all select i.parent_key from issues i where i.parent_key is not null and i.parent_key = $1 and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true) and true) union all select l.target_key from issue_links l where l.kind = 'blocked_by' and l.target_key = $1 and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = l.issue_key), true) and true) union all select a.issue_key from artifacts a where a.issue_key is not null and a.issue_key = $1 and /* visibility predicate: artifact */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = a.ref_key), true) and true) union all select r.to_id from (select distinct on (t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C") t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of' and t.from_kind in ('constraint', 'lens')
			and (case when t.from_kind = 'block' and (t.from_id like 'lens/%') then 'lens_block' else t.from_kind end) in ('constraint', 'lens')
			order by t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C", t.seq desc) r where r.asserted and exists (select 1 from graph_nodes live
		where live.kind = r.from_kind and live.id = r.from_id and live.state <> 'gone'
			and /* visibility predicate: the row's own kind */((live.visibility <> 'author' or (case when (case when live.kind = 'block' and (live.id like 'lens/%') then 'lens_block' else live.kind end) in ('interaction') then (case when live.kind = 'interaction' and live.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or live.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) and coalesce($3::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(live.made_by->>'id', '') <> '' or coalesce(live.made_by->>'owner', '') <> '' or coalesce(live.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', coalesce(live.made_by->>'id', ''), 'owner', live.made_by->'owner', 'service', live.made_by->'service') = ($3::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or live.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) end)) and not (case when (case when live.kind = 'block' and (live.id like 'lens/%') then 'lens_block' else live.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		then exists (with recursive stale_walk (kind, id, below) as (
			select (live.kind)::text, (live.id)::text, null::text
			union
			select placed.to_kind, placed.to_id, case when stale_walk.kind = 'lens' then stale_walk.id end
			from stale_walk
			cross join lateral (
				select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = (case stale_walk.kind when 'lens_block' then 'block' else stale_walk.kind end) and t.from_id = stale_walk.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
			) placed
			where (case when stale_walk.kind = 'block' and (stale_walk.id like 'lens/%') then 'lens_block' else stale_walk.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		)
		select 1 from stale_walk stale_foot
		cross join lateral (
			select stale_lens.attributes->>'artifact_id' as recorded
			from graph_nodes stale_lens
			where stale_lens.kind = 'lens' and stale_lens.id = stale_foot.below
			offset 0
		) stale_lens
		where (case when stale_foot.kind = 'block' and (stale_foot.id like 'lens/%') then 'lens_block' else stale_foot.kind end) not in ('constraint', 'lens', 'lens_block', 'risk')
		  and stale_lens.recorded is not null
		  and (select stale_row.id::text from artifacts stale_row
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded) else false end))
		offset 0)) edge (to_id) group by to_id
