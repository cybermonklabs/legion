create function public.dispatch_viewer_has_a_party() returns boolean
language sql stable parallel safe
set search_path = pg_catalog, public
return coalesce(public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
	or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0, false);

create function public.dispatch_message_party_visible(message_id uuid) returns boolean
language sql stable security definer
set search_path = pg_catalog, public
as $$
	select coalesce((select public.dispatch_message_visible(m.id, m.author, m.target, m.in_reply_to)
		from public.messages m where m.id = $1), false)
$$;

create function public.dispatch_node_source_visible(node_kind text, node_id text, source_project text, viewer_projects text[]) returns boolean
language sql stable security definer
set search_path = pg_catalog, public
as $$
	select coalesce((select case
		when n.project_key is not null then $4 @> array[n.project_key]
		when n.parties is not null then public.dispatch_party_visible(n.parties)
			and case when $3 is not null then $4 @> array[$3]
				else public.dispatch_message_source_visible(public.dispatch_uuid_of(target.id)) end
		else false end
		from public.graph_nodes n
		where n.kind = target.kind and n.id = target.id), false)
	from (select
		case when $1 = 'message' then $1 when $1 = 'message_block' then split_part(split_part($2, '#', 1), '/', 1) end as kind,
		case when $1 = 'message' then $2 when $1 = 'message_block' then split_part(split_part($2, '#', 1), '/', 2) end as id) target
$$;

create function public.dispatch_result_missing_visible(result_id text, issue_project text, check_project text) returns boolean
language sql stable security definer
set search_path = pg_catalog, public
as $$
	select coalesce((select ($2 is not null or public.dispatch_issue_visible(r.issue_key))
		and ($3 is not null or public.dispatch_issue_visible(r.check_issue_key))
		from public.check_results r where r.id = public.dispatch_uuid_of($1)), false)
$$;

create function public.dispatch_event_session_visible(event_id bigint) returns boolean
language sql stable security definer
set search_path = pg_catalog, public
as $$
	select coalesce((select public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%'
		then substr(e.payload->>'target', 9) else e.payload->>'session_id' end)
		from public.events e where e.id = $1), false)
$$;

create function public.dispatch_block_address_visible(node_id text, viewer_projects text[]) returns boolean
language sql stable security definer
set search_path = pg_catalog, public
as $$
	select case when $2 is null then exists (
		select 1 from (select seen.artifact_id from public.document_blocks seen where seen.node_id = $1 offset 0) k
		where public.dispatch_artifact_visible(k.artifact_id))
	else exists (
		select 1
		from (select distinct seen.artifact_id from public.document_blocks seen where seen.node_id = $1 offset 0) k
		join public.artifacts a on a.id = k.artifact_id
		left join public.issues i on i.key = a.issue_key
		where coalesce(case
			when a.rule_project is not null then $2 @> array[a.rule_project]
			when a.issue_key is not null then $2 @> array[i.project_key]
			when a.project_key is not null then $2 @> array[a.project_key]
			else public.dispatch_party_visible(array['session:' || a.session_id]) end, false)) end
$$;

create function public.dispatch_ref_from_visible(kind text, id text) returns boolean
language sql stable security definer cost 0.0001
set search_path = pg_catalog, public
as $$
	select coalesce(case $1
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of($2))
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of($2))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of($2))
		when 'artifact' then public.dispatch_artifact_visible(public.dispatch_uuid_of($2))
		else public.dispatch_viewer_open() end, false)
$$;

create function public.dispatch_ref_to_visible(kind text, id text, viewer_projects text[]) returns boolean
language sql stable security definer cost 0.0001
set search_path = pg_catalog, public
as $$
	select coalesce(case $1
		when 'issue' then public.dispatch_issue_visible($2)
		when 'artifact' then coalesce((
			select public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id)
			from public.artifacts seen where seen.ref_key = $2), false)
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of($2))
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of($2))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of($2))
		when 'block' then public.dispatch_block_address_visible($2, $3)
		when 'component' then public.dispatch_sees_project(split_part($2, '/', 1))
		when 'comment_block' then public.dispatch_comment_visible(public.dispatch_uuid_of(split_part(split_part($2, '#', 1), '/', 2)))
		when 'ask_block' then public.dispatch_ask_visible(public.dispatch_uuid_of(split_part(split_part($2, '#', 1), '/', 2)))
		when 'message_block' then public.dispatch_message_id_visible(public.dispatch_uuid_of(split_part(split_part($2, '#', 1), '/', 2)))
		when 'result' then public.dispatch_node_visible('result', $2, null, null)
		else public.dispatch_viewer_open() end, false)
$$;

create or replace function public.dispatch_ref_visible(p_from_kind text, p_from_id text, p_to_kind text, p_to_id text) returns boolean
language plpgsql stable security definer cost 0.0001
set search_path = pg_catalog, public
as $$
begin
	if not public.dispatch_ref_from_visible(p_from_kind, p_from_id) then
		return false;
	end if;
	return public.dispatch_ref_to_visible(p_to_kind, p_to_id, public.dispatch_viewer_projects());
end
$$;
