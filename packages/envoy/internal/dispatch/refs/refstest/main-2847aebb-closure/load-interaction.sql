
		select id, made_by, made_at, state, visibility, project_key, coalesce(attributes->>'words', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and /* visibility predicate: interaction */((held.visibility <> 'author' or coalesce((coalesce(held.made_by->>'id', '') <> '' or coalesce(held.made_by->>'owner', '') <> '' or coalesce(held.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(held.made_by->>'kind', ''), 'id', coalesce(held.made_by->>'id', ''), 'owner', held.made_by->'owner', 'service', held.made_by->'service') = ($4::jsonb - 'author'::text), false)) and true)
