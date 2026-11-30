
		with deltas as (
			select kind, model, matched, dead, items from search_coverage_deltas limit 100001
		),
		classes as (
			select kind, model, matched, dead, sum(items)::bigint as items
			from (select kind, model, matched, dead, items from search_coverage_counts
			      union all
			      select kind, model, matched, dead, items from deltas) kept
			group by kind, model, matched, dead
		)
		select (select count(*) from deltas), exists (select 1 from search_coverage_filled where id), counted.*
		from (select 'issue'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where matched and $1::text <> '' and model = $1::text), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (matched and $1::text <> '' and model = $1::text)), 0)::bigint as failed,
			       floor(extract(epoch from now() - least(
			(select waited_since from search_coverage_issues where not dead and has_text and not matched order by waited_since limit 1),
			(select min((select waited_since from search_coverage_issues where not dead and model = c.model and has_text and matched order by waited_since limit 1)) from classes c
			  where c.kind = 'issue' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text)))))::bigint as oldest
			from classes where kind = 'issue'
		union all select 'document_block'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where matched and $1::text <> '' and model = $1::text), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (matched and $1::text <> '' and model = $1::text)), 0)::bigint as failed,
			       floor(extract(epoch from now() - least(
			(select pending_since from embeddings where kind = 'document_block' and not dead and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)) order by pending_since limit 1),
			(select pending_since from embeddings where kind = 'document_block' and not dead and model is null and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1),
			(select min((select pending_since from embeddings where kind = 'document_block' and not dead and model = c.model and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1)) from classes c
			  where c.kind = 'document_block' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text)))))::bigint as oldest
			from classes where kind = 'document_block'
		union all select 'comment_block'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where matched and $1::text <> '' and model = $1::text), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (matched and $1::text <> '' and model = $1::text)), 0)::bigint as failed,
			       floor(extract(epoch from now() - least(
			(select pending_since from embeddings where kind = 'comment_block' and not dead and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)) order by pending_since limit 1),
			(select pending_since from embeddings where kind = 'comment_block' and not dead and model is null and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1),
			(select min((select pending_since from embeddings where kind = 'comment_block' and not dead and model = c.model and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1)) from classes c
			  where c.kind = 'comment_block' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text)))))::bigint as oldest
			from classes where kind = 'comment_block'
		union all select 'message_block'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where matched and $1::text <> '' and model = $1::text), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (matched and $1::text <> '' and model = $1::text)), 0)::bigint as failed,
			       floor(extract(epoch from now() - least(
			(select pending_since from embeddings where kind = 'message_block' and not dead and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)) order by pending_since limit 1),
			(select pending_since from embeddings where kind = 'message_block' and not dead and model is null and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1),
			(select min((select pending_since from embeddings where kind = 'message_block' and not dead and model = c.model and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1)) from classes c
			  where c.kind = 'message_block' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text)))))::bigint as oldest
			from classes where kind = 'message_block'
		union all select 'ask_part'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where matched and $1::text <> '' and model = $1::text), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (matched and $1::text <> '' and model = $1::text)), 0)::bigint as failed,
			       floor(extract(epoch from now() - least(
			(select pending_since from embeddings where kind = 'ask_part' and not dead and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)) order by pending_since limit 1),
			(select pending_since from embeddings where kind = 'ask_part' and not dead and model is null and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1),
			(select min((select pending_since from embeddings where kind = 'ask_part' and not dead and model = c.model and (kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash) order by pending_since limit 1)) from classes c
			  where c.kind = 'ask_part' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text)))))::bigint as oldest
			from classes where kind = 'ask_part'
		union all select 'component'::text, false, (coalesce(sum(items), 0))::bigint, 0::bigint, 0::bigint, null::bigint from classes where kind = 'component'
		union all select 'session'::text, false, (coalesce((select jsonb_array_length(sessions) from route_roster), 0))::bigint, 0::bigint, 0::bigint, null::bigint
		union all select 'document_version'::text, false, (coalesce(sum(items), 0))::bigint, 0::bigint, 0::bigint, null::bigint from classes where kind = 'document_version'
		union all select 'result'::text, false, (coalesce(sum(items), 0))::bigint, 0::bigint, 0::bigint, null::bigint from classes where kind = 'result'
		union all select 'handoff'::text, false, (coalesce(sum(items), 0))::bigint, 0::bigint, 0::bigint, null::bigint from classes where kind = 'handoff') counted