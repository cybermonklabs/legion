
		select id, made_by, made_at, state, visibility, coalesce(attributes->>'words', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and /* visibility predicate: lens_kind */((held.visibility <> 'author' or coalesce(case
		when coalesce(held.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(held.made_by->>'owner') else held.made_by->>'owner' end)
		when held.made_by->>'kind' = 'user' and coalesce(held.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(held.made_by->>'id') else held.made_by->>'id' end)
		when coalesce(held.made_by->>'id', '') <> ''
		     and (coalesce(held.made_by->>'kind', '') <> 'session' or held.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(held.made_by->>'kind', ''), 'id', case when coalesce(held.made_by->>'kind', '') = 'person' then user_threads_login(held.made_by->>'id') else held.made_by->>'id' end)
		when coalesce(held.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(held.made_by->>'service') else held.made_by->>'service' end)
	end = jsonb_build_object('kind', ($4::jsonb -> 'author')->>'kind', 'id', case when ($4::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($4::jsonb -> 'author')->>'id') else ($4::jsonb -> 'author')->>'id' end), false)) and true)
