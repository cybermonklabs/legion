
			with scoped as materialized (select issue_key, actor from events where issue_key = any($1))
			select distinct issue_key, actor->>'id' from scoped where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null