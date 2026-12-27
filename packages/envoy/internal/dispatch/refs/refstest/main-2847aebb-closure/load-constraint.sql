
		select id, made_by, made_at, state, visibility, project_key,
		       coalesce(held.attributes->>'standard', held.attributes->>'measurement', ''),
		       placed.to_id
		from graph_nodes held
		left join lateral (
			select newest.to_id from (
				select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = held.kind and t.from_id = held.id and t.kind = 'part_of'
					and t.to_kind = 'issue' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
			) newest
			where newest.asserted
			order by newest.to_id
			limit 1
		) placed on true
		where kind = $1 and id = any($2) and state <> $3 and /* visibility predicate: constraint */((held.visibility <> 'author' or coalesce(case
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
			select ('constraint')::text, (held.id)::text, null::text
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
