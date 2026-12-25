with recursive
	spec as (
		select issue_key from artifacts where id = $1 and is_primary
	),
	scoped_asks as (
		select k.id from asks k left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary
		where (coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $1
		       or k.artifact_id = $1
		       or k.issue_key in (select issue_key from spec))
		  and coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id) = $1
	),
	scoped_comments(id) as (
		select c.id from comments c left join asks k on k.id = c.ask_id left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary
		left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary
		where (c.anchor->>'artifact_id')::uuid = $1 and (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) = $1
		       or (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) is null and c.reply_to is null and cs.id = $1))
		union
		select c.id from comments c left join asks k on k.id = c.ask_id left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary
		left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary
		where c.artifact_id = $1 and (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) = $1
		       or (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) is null and c.reply_to is null and cs.id = $1))
		union
		select c.id from scoped_asks ka
		join comments c on c.ask_id = ka.id left join asks k on k.id = c.ask_id left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary
		left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary
		where (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) = $1
		       or (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) is null and c.reply_to is null and cs.id = $1))
		union
		select c.id from spec
		join comments c on c.issue_key = spec.issue_key left join asks k on k.id = c.ask_id left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary
		left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary
		where (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) = $1
		       or (coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) is null and c.reply_to is null and cs.id = $1))
		union
		select c.id from scoped_comments p
		join comments c on c.reply_to = p.id left join asks k on k.id = c.ask_id left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary
		where coalesce((case when pg_input_is_valid(c.anchor->>'artifact_id', 'uuid') then (c.anchor->>'artifact_id')::uuid end), c.artifact_id, coalesce(k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end), k.artifact_id, ks.id)) is null
	)
	select kind, id::text from (
		select 'artifact' as kind, id from artifacts where id = $1
		union all
		select 'ask', id from scoped_asks
		union all
		select 'comment', id from scoped_comments
		union all
		select 'message', m.id from messages m where m.issue_key in (select issue_key from spec)
	) sources
	order by kind, id
