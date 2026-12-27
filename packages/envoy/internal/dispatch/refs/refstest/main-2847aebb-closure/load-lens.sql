
		select held.id, held.made_by, held.made_at, state, visibility, held.project_key, coalesce(nullif(held.attributes->>'verdict', ''), (
			select kind_node.attributes->>'words'
			from (
				select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = held.kind and t.from_id = held.id and t.kind = 'has_kind'
					and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
			) chosen
			join graph_nodes kind_node on kind_node.kind = chosen.to_kind and kind_node.id = chosen.to_id
			where chosen.asserted and chosen.to_kind = 'lens_kind' and kind_node.state <> 'gone'
				and /* visibility predicate: lens_kind */((kind_node.visibility <> 'author' or coalesce(case
		when coalesce(kind_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(kind_node.made_by->>'owner') else kind_node.made_by->>'owner' end)
		when kind_node.made_by->>'kind' = 'user' and coalesce(kind_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(kind_node.made_by->>'id') else kind_node.made_by->>'id' end)
		when coalesce(kind_node.made_by->>'id', '') <> ''
		     and (coalesce(kind_node.made_by->>'kind', '') <> 'session' or kind_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(kind_node.made_by->>'kind', ''), 'id', case when coalesce(kind_node.made_by->>'kind', '') = 'person' then user_threads_login(kind_node.made_by->>'id') else kind_node.made_by->>'id' end)
		when coalesce(kind_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(kind_node.made_by->>'service') else kind_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($4::jsonb -> 'author')->>'kind', 'id', case when ($4::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($4::jsonb -> 'author')->>'id') else ($4::jsonb -> 'author')->>'id' end), false)) and true)
			order by chosen.to_id
			limit 1), ''),
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_kind end,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_id end,
		       (with recursive standing (kind, id) as (
			select (placed.to_kind)::text, (placed.to_id)::text
			union
			select placed.to_kind, placed.to_id
			from standing
			cross join lateral (
				select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = (case standing.kind when 'lens_block' then 'block' else standing.kind end) and t.from_id = standing.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
			) placed
			where (case when standing.kind = 'block' and (standing.id like 'lens/%') then 'lens_block' else standing.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		)
		select (case standing.kind
			when 'issue' then standing.id
			when 'artifact' then (select owner_document.issue_key from artifacts owner_document where owner_document.ref_key = standing.id)
			when 'result' then (select owner_result.check_issue_key from check_results owner_result where owner_result.id::text = standing.id) when 'comment' then (select owner_item.issue_key from comments owner_item where owner_item.id::text = standing.id) when 'message' then (select owner_item.issue_key from messages owner_item where owner_item.id::text = standing.id) when 'ask' then (select owner_item.issue_key from asks owner_item where owner_item.id::text = standing.id)
			else case when standing.kind in ('block', 'comment_block', 'message_block', 'ask_block') then case when split_part(standing.id, '#', 1) like 'comment/%' then (select owner_item.issue_key from comments owner_item where owner_item.id::text = split_part(split_part(standing.id, '#', 1), '/', 2)) when split_part(standing.id, '#', 1) like 'message/%' then (select owner_item.issue_key from messages owner_item where owner_item.id::text = split_part(split_part(standing.id, '#', 1), '/', 2)) when split_part(standing.id, '#', 1) like 'ask/%' then (select owner_item.issue_key from asks owner_item where owner_item.id::text = split_part(split_part(standing.id, '#', 1), '/', 2))
				else (select owner_document.issue_key from artifacts owner_document where owner_document.ref_key = split_part(standing.id, '#', 1)) end end
		end)
		from standing
		where (case when standing.kind = 'block' and (standing.id like 'lens/%') then 'lens_block' else standing.kind end) not in ('constraint', 'lens', 'lens_block', 'risk')
		limit 1), pinned.id::text, pinned.issue_key, coalesce(pinned.project_key, ''), pinned.session_id, pinned.slug, pinned.kind, pinned.is_primary, pinned.item_issue_key, pinned.item_project, pinned.item_slug, pinned.block_id, pinned.version
		from graph_nodes held
		left join lateral (
			select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = held.kind and t.from_id = held.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
		) placed on true
		left join lateral (
			select parent_row.state as state_held from graph_nodes parent_row
			where parent_row.kind = (case placed.to_kind when 'lens_block' then 'block' else placed.to_kind end) and parent_row.id = placed.to_id
			offset 0
		) placed_parent on true
		left join lateral (
			select pinned_document.id, pinned_document.issue_key, pinned_document.project_key, pinned_document.session_id,
			pinned_document.slug, pinned_document.kind, pinned_document.is_primary,
			null::text as item_issue_key, null::text as item_project, null::text as item_slug,
			case when placed.to_kind = 'block' then substr(placed.to_id, length(pinned_document.ref_key) + 2) end as block_id, pinned_at.version
		from artifacts pinned_document
		cross join lateral (
			select case
				when placed.to_kind = 'artifact'
					or exists (select 1 from document_blocks held_block where held_block.node_id = placed.to_id)
				then case when exists (select 1 from artifact_retirements r where r.artifact_id = pinned_document.id) then (select max(last_version.number) from artifact_versions last_version where last_version.artifact_id = pinned_document.id) end
				else (select max(indexed.version) from document_indexed_versions indexed
		where indexed.artifact_id = pinned_document.id and indexed.version < (select max(removal.version) from document_block_texts removal
		where removal.artifact_id = pinned_document.id and removal.block_id = substr(placed.to_id, length(pinned_document.ref_key) + 2) and removal.text is null))
			end as version
		) pinned_at
		where placed.to_kind in ('artifact', 'block')
			and pinned_document.ref_key = case when placed.to_kind = 'artifact' then placed.to_id
				else split_part(placed.to_id, '#', 1) end
			and pinned_at.version is not null
		union all
		select null::uuid, null::text, null::text, null::text, null::text, null::text, null::boolean,
			pinned_item.issue_key, coalesce(pinned_issue.project_key, pinned_on.project_key, ''), coalesce(pinned_on.slug, ''),
			null::text, pinned_removal.revision - 1
		from comment_blocks pinned_item_block
		join comments pinned_item on pinned_item.id = pinned_item_block.comment_id
		left join issues pinned_issue on pinned_issue.key = pinned_item.issue_key
		left join artifacts pinned_on on pinned_on.id = pinned_item.artifact_id
		cross join lateral (
			select (select max(removal.revision) from comment_block_texts removal
		where removal.comment_id = pinned_item_block.comment_id and removal.block_id = pinned_item_block.block_id and removal.text is null) as revision
		) pinned_removal
		where placed.to_kind in ('block', 'comment_block')
			and pinned_item_block.node_id = placed.to_id and pinned_item_block.position is null
			and pinned_removal.revision > 1
		union all
		select null::uuid, null::text, null::text, null::text, null::text, null::text, null::boolean,
			pinned_item.issue_key, coalesce(pinned_issue.project_key, pinned_on.project_key, ''), coalesce(pinned_on.slug, ''),
			null::text, pinned_removal.revision - 1
		from ask_blocks pinned_item_block
		join asks pinned_item on pinned_item.id = pinned_item_block.ask_id
		left join issues pinned_issue on pinned_issue.key = pinned_item.issue_key
		left join artifacts pinned_on on pinned_on.id = pinned_item.artifact_id
		cross join lateral (
			select (select max(removal.revision) from ask_block_texts removal
		where removal.ask_id = pinned_item_block.ask_id and removal.block_id = pinned_item_block.block_id and removal.text is null) as revision
		) pinned_removal
		where placed.to_kind in ('block', 'ask_block')
			and pinned_item_block.node_id = placed.to_id and pinned_item_block.position is null
			and pinned_removal.revision > 1
		) pinned on true
		where held.kind = $1 and held.id = any($2) and held.state <> $3 and /* visibility predicate: lens */((held.visibility <> 'author' or coalesce(case
		when coalesce(held.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(held.made_by->>'owner') else held.made_by->>'owner' end)
		when held.made_by->>'kind' = 'user' and coalesce(held.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(held.made_by->>'id') else held.made_by->>'id' end)
		when coalesce(held.made_by->>'id', '') <> ''
		     and (coalesce(held.made_by->>'kind', '') <> 'session' or held.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(held.made_by->>'kind', ''), 'id', case when coalesce(held.made_by->>'kind', '') = 'person' then user_threads_login(held.made_by->>'id') else held.made_by->>'id' end)
		when coalesce(held.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(held.made_by->>'service') else held.made_by->>'service' end)
	end = jsonb_build_object('kind', ($4::jsonb -> 'author')->>'kind', 'id', case when ($4::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($4::jsonb -> 'author')->>'id') else ($4::jsonb -> 'author')->>'id' end), false)) and not exists (with recursive stale_walk (kind, id, below) as (
			select ('lens')::text, (held.id)::text, null::text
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
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded))
