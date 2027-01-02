
	with recursive
	direct_roots as (
		select id as root_id, substr(target, length('session:') + 1) as session_id
		from messages
		where issue_key is null and in_reply_to is null and target like 'session:%'
		  and author->>'kind' = 'user' and lower(author->>'id') = $1
		  and ($3::text is null or target = 'session:' || $3::text)
	),
	direct_thread as (
		select m.id, m.author, m.created_at, direct_roots.root_id, direct_roots.session_id
		from messages m join direct_roots on m.in_reply_to = direct_roots.root_id
		union all
		select m.id, m.author, m.created_at, direct_thread.root_id, direct_thread.session_id
		from direct_thread
		join lateral (
			select id, author, created_at from messages where in_reply_to = direct_thread.id offset 0
		) m on true
	),
	-- $1 (canonical) keys user_agent_read and $2 (raw) keys user_agent_state: the deliberate
	-- asymmetry between 0048's convention and 0033's, which nothing here is free to swap. Swapping
	-- them is caught by TestAViewersRepliesCountAndClearWhateverTheCasingOfTheirLogin alone.
	-- That the Clear write stays raw is held by TestClearIsKeyedOnTheRawActorID; why it stays raw
	-- is held by neither that test nor any other, because canonicalising the write and this read
	-- together is self-consistent and green. The reason is the deploy: a Dispatch image predating
	-- user_agent_read wrote cleared_before under the raw actor id and must still read it back
	-- across a rolling deploy, which is rehearsed rather than tested (LEGION-301, #1533).
	direct_marks as (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       marked.read_through, cleared.cleared_before,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (
			select session_id, read_through from user_agent_read
			where login = $1 and ($3::text is null or session_id = $3::text)
		) marked
		full join (
			select session_id, cleared_before from user_agent_state
			where login = $2 and ($3::text is null or session_id = $3::text)
		) cleared on cleared.session_id = marked.session_id
	),
	every_unread_direct_reply as (
		select direct_thread.session_id, direct_thread.root_id,
		       direct_thread.id as reply_id, direct_thread.created_at, direct_thread.id, direct_thread.author
		from direct_thread
		left join direct_marks on direct_marks.session_id = direct_thread.session_id
		where direct_thread.author->>'kind' = 'session'
		  and direct_thread.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read
			where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = direct_thread.id
		  )
	),
	seen_conversations as materialized (
		with roots as (select distinct root_id from every_unread_direct_reply),
		held as materialized (
			select array_agg(r.root_id) as root_ids, r.parties
			from (select root_id, (select case when coalesce(cardinality(root_node.parties), 0) = 0
				or not (select public.dispatch_privacy_active() or public.dispatch_may_hide())
			then root_node.parties
			else root_node.parties || array(
				select distinct stands.party from (select (case when pg_input_is_valid(root_node.id, 'uuid') then (root_node.id)::uuid end) as id offset 0) first_message
				join messages began on began.id = first_message.id
				cross join lateral (values ('session:' || coalesce(nullif(began.author->'act'->>'session', ''), case when began.author->>'kind' = 'session' then nullif(began.author->>'id', '') end)),
					(case when began.target like 'session:_%' then began.target end),
					(case when began.target like 'session:_%' then 'reader:' || began.target end)) stands(party)
				where stands.party <> all(root_node.parties)
				order by stands.party) end
		from graph_nodes root_node
		where root_node.kind = 'message' and root_node.id = root_id::text)::text[] as parties from roots) r
			group by r.parties
		)
		select unnest(h.root_ids) as root_id from held h where /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any(h.parties)
				or ('session:' || ($4::jsonb->>'session')) = any(h.parties)
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality(h.parties), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(h.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(h.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($4::jsonb->>'session')) and ('reader:session:' || ($4::jsonb->>'session')) = any(h.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false) and (coalesce(($4::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($4::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($4::jsonb->>'person')) = any(h.parties), false) or exists (
						select 1 from unnest(h.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $4::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($4::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $4::jsonb)), false))
				offset 0))), false)
	),
	unread_direct_replies as (
		select unread.session_id, unread.root_id, unread.reply_id, unread.created_at
		from every_unread_direct_reply unread join seen_conversations seen on seen.root_id = unread.root_id
		where case when unread.author->>'id' = unread.session_id or (coalesce(($4::jsonb->>'all')::boolean, false) or coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false)) then /* project access: DirectProjectClause */ coalesce((coalesce(($4::jsonb->>'open')::boolean, false) or not exists (
		select from (select (case when pg_input_is_valid(unread.id::text, 'uuid') then (unread.id::text)::uuid end) as id offset 0) judged
		join messages placed on placed.id = judged.id
		where placed.project_key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (placed.project_key)), false)
		offset 0)), false)
			else (((coalesce(($4::jsonb->>'all')::boolean, false) or coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false)) or (select /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any(stated.parties)
				or ('session:' || ($4::jsonb->>'session')) = any(stated.parties)
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality(stated.parties), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(stated.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(stated.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($4::jsonb->>'session')) and ('reader:session:' || ($4::jsonb->>'session')) = any(stated.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false) and (coalesce(($4::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($4::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($4::jsonb->>'person')) = any(stated.parties), false) or exists (
						select 1 from unnest(stated.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $4::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($4::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $4::jsonb)), false))
				offset 0))), false) from (select (select case when coalesce(cardinality(post_node.parties), 0) = 0
				or not (select public.dispatch_privacy_active() or public.dispatch_may_hide())
			then post_node.parties
			else (
				with began as (
					select public.dispatch_conversation_first('message', (case when pg_input_is_valid(post_node.id, 'uuid') then (post_node.id)::uuid end)) as id offset 0
				), root as (
					select post.author, case when post.target like 'session:_%' then substr(post.target, 9) end as addressed from messages post where post.id = (select id from began)
				), named as (
					select coalesce(nullif(post_node.made_by->'act'->>'session', ''), case when post_node.made_by->>'kind' = 'session' then nullif(post_node.made_by->>'id', '') end) as session, true as wrote, true as reads
					union all
					select coalesce(nullif(author->'act'->>'session', ''), case when author->>'kind' = 'session' then nullif(author->>'id', '') end), true, false from root
					union all
					select addressed, false, true from root
				)
				select case when (select id from began) is null or exists (select from root) then post_node.parties || array(
					select distinct stands.party from named
					cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
					where named.session is not null and stands.holds and stands.party <> all(post_node.parties)
					order by stands.party) end) end
		from graph_nodes post_node
		where post_node.kind = 'message' and post_node.id = unread.id::text)::text[] as parties offset 0) stated)) and /* project access: DirectProjectClause */ coalesce((coalesce(($4::jsonb->>'open')::boolean, false) or not exists (
		select from (select (case when pg_input_is_valid(unread.id::text, 'uuid') then (unread.id::text)::uuid end) as id offset 0) judged
		join messages placed on placed.id = judged.id
		where placed.project_key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (placed.project_key)), false)
		offset 0)), false)) end
	),
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	),
	pinned as (
		select session_id, pinned_at from user_agent_pin
		where login = $1 and ($3::text is null or session_id = $3::text)
	)
	select coalesce(direct_marks.session_id, unread.session_id, pinned.session_id),
	       direct_marks.cleared_before, direct_marks.read_through,
	       coalesce(unread.unread, 0), pinned.pinned_at
	from direct_marks
	full join unread on unread.session_id = direct_marks.session_id
	full join pinned on pinned.session_id = coalesce(direct_marks.session_id, unread.session_id)
	order by 1
