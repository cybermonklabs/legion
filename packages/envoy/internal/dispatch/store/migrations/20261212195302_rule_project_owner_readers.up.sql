CREATE OR REPLACE FUNCTION public.dispatch_ask_matches(query tsquery, project text)
 RETURNS TABLE(id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select k.id from public.asks k
	left join public.issues i on i.key = k.issue_key
	left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	where k.search @@ $1 and ($2 = '' or coalesce(i.project_key, a.project_key) = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or case when k.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[k.rule_project] else public.dispatch_issue_or_document_visible(k.issue_key, k.artifact_id) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_comment_matches(query tsquery, project text)
 RETURNS TABLE(id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select c.id from public.comments c
	left join public.issues i on i.key = c.issue_key
	left join public.artifacts a on a.id = c.artifact_id
	where c.search @@ $1 and ($2 = '' or coalesce(i.project_key, a.project_key) = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or case when c.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[c.rule_project] else public.dispatch_issue_or_document_visible(c.issue_key, c.artifact_id) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_document_matches(query tsquery, project text)
 RETURNS TABLE(artifact_id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select v.artifact_id from public.document_search v
	join public.artifacts a on a.id = v.artifact_id
	where v.search @@ $1 and ($2 = '' or a.project_key = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or a.project_key = any((select public.dispatch_viewer_sees())::text[])
			or case when a.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[a.rule_project] else public.dispatch_artifact_row_visible(a.issue_key, a.project_key, a.session_id) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_document_version_event(document uuid, version integer)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
    select found.id
    from public.artifacts a
    cross join lateral (
        (select e.id from public.events e
         where e.type = 'artifact.version' and e.payload->>'artifact_id' = a.id::text
           and e.payload->'version'->>'number' = $2::integer::text
           and (e.issue_key = a.issue_key or e.artifact_id = a.id)
         order by e.id desc limit 1)
        union all
        (select e.id from public.events e
         where $2 = 1 and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = a.id::text
           and (e.issue_key = a.issue_key or e.artifact_id = a.id)
         order by e.id desc limit 1)
        union all
        (select e.id from public.events e
         where $2 = 1 and a.is_primary and e.type = 'issue.created' and e.issue_key = a.issue_key
         order by e.id desc limit 1)
    ) found
    where a.id = $1 and ((select public.dispatch_caller_reads_every_row())
        or case when a.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[a.rule_project] else public.dispatch_artifact_visible(a.id) end)
    order by found.id desc limit 1
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_issue_links_at_url(spellings text[])
 RETURNS TABLE(url text)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select l.url from public.issue_external_links l
	where lower(l.url) = any($1)
		and ((select public.dispatch_caller_reads_every_row())
			or case when l.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[l.rule_project] else public.dispatch_issue_visible(l.issue_key) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_issue_message_matches(query tsquery, project text)
 RETURNS TABLE(id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select m.id from public.messages m
	join public.issues i on i.key = m.issue_key
	where m.search @@ $1 and ($2 = '' or i.project_key = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (m.rule_project is not null or (m.issue_key is null and m.source_project is not null))
			then (select public.dispatch_viewer_projects()) @> array_remove(array[m.rule_project, case when m.issue_key is null then m.source_project end], null)
				and (m.issue_key is not null or public.dispatch_message_visible(m.id, m.author, m.target, m.in_reply_to))
			else public.dispatch_message_row_visible(m.id, m.issue_key, m.author, m.target, m.in_reply_to) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_open_approval_asks(documents text[])
 RETURNS TABLE(id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select k.id from public.asks k
	where k.kind = 'approval' and k.state = 'open'
		and jsonb_path_query_array(k.approval, '$.documents[*].artifact_id') ?| $1
		and ((select public.dispatch_caller_reads_every_row())
			or case when k.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[k.rule_project] else public.dispatch_issue_or_document_visible(k.issue_key, k.artifact_id) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_person_answer_events(login text)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.id from public.events e
	where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
		and public.user_threads_login(e.actor->>'id') = $1
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
				and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
			else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_person_ask_replies(login text)
 RETURNS TABLE(id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select c.id from public.comments c
	where c.ask_id is not null and c.author->>'kind' = 'user'
		and public.user_threads_login(c.author->>'id') = $1
		and ((select public.dispatch_caller_reads_every_row())
			or case when c.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[c.rule_project] else public.dispatch_issue_or_document_visible(c.issue_key, c.artifact_id) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_person_direct_roots(login text, session text)
 RETURNS TABLE(id uuid)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select m.id from public.messages m
	where m.issue_key is null and m.in_reply_to is null and m.target like 'session:%'
		and m.author->>'kind' = 'user' and lower(m.author->>'id') = $1
		and ($2 is null or m.target = 'session:' || $2)
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (m.rule_project is not null or (m.issue_key is null and m.source_project is not null))
			then (select public.dispatch_viewer_projects()) @> array_remove(array[m.rule_project, case when m.issue_key is null then m.source_project end], null)
				and (m.issue_key is not null or public.dispatch_message_visible(m.id, m.author, m.target, m.in_reply_to))
			else public.dispatch_message_row_visible(m.id, m.issue_key, m.author, m.target, m.in_reply_to) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_person_words_to(topic text, since timestamp with time zone)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.id from public.events e
	where e.actor->>'kind' = 'user'
		and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		and e.created_at >= $2
		and e.published_destinations @> array[$1]
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
				and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
			else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_person_words_to_at_cut(topic text, since timestamp with time zone, cut timestamp with time zone)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.id from public.events e
	where e.actor->>'kind' = 'user'
		and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		and e.created_at >= $2 and e.created_at <= $3
		and e.published_destinations @> array[$1]
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
				and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
			else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_pull_request_head_of(repository text, pull integer)
 RETURNS TABLE(repo text, number integer)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select h.repo, h.number from public.pull_request_heads h
	where lower(h.repo) = lower($1) and h.number = $2
		and ((select public.dispatch_caller_reads_every_row())
			or case when h.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[h.rule_project] else public.dispatch_issue_or_repo_visible(h.issue_key, h.repo) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_pull_request_heads_at_commit(repository text, head_commit text)
 RETURNS TABLE(repo text, number integer)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select h.repo, h.number from public.pull_request_heads h
	where lower(h.repo) = lower($1) and h.head_sha = $2
		and ((select public.dispatch_caller_reads_every_row())
			or case when h.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[h.rule_project] else public.dispatch_issue_or_repo_visible(h.issue_key, h.repo) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_pull_request_heads_in_repo(repository text)
 RETURNS TABLE(repo text, number integer)
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public'
AS $function$
    select h.repo, h.number from public.pull_request_heads h
    where lower(h.repo) = lower($1) and h.state = 'open'
        and ((select public.dispatch_caller_reads_every_row())
            or case when h.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[h.rule_project] else public.dispatch_issue_or_repo_visible(h.issue_key, h.repo) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_pull_request_heads_merged_from(repository text, branch text)
 RETURNS TABLE(repo text, number integer)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select h.repo, h.number from public.pull_request_heads h
	where lower(h.repo) = lower($1) and h.head_ref = $2 and h.state = 'merged'
		and ((select public.dispatch_caller_reads_every_row())
			or case when h.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[h.rule_project] else public.dispatch_issue_or_repo_visible(h.issue_key, h.repo) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_session_failed_deliveries(session text, since timestamp with time zone)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.id from public.events e
	where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		and e.created_at >= $2
		and e.type = 'message.delivery' and e.payload->>'state' = 'failed'
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
				and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
			else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_session_failed_deliveries_at_cut(session text, since timestamp with time zone, cut timestamp with time zone)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.id from public.events e
	where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		and e.created_at >= $2 and e.created_at <= $3
		and e.type = 'message.delivery' and e.payload->>'state' = 'failed'
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
				and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
			else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_session_last_event(session text)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.id from public.events e
	where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
				and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
			else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
	order by e.created_at desc limit 1
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_decision_actor_relations(node_kind text, node_id text, relation text)
 RETURNS TABLE(kind text, id text)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
    select held.to_kind, held.to_id
    from (
        select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
        from public.graph_tuples t
        where $1 in ('block', 'ask') and $3 in ('decided_by', 'authored_by')
            and t.from_kind = $1 and t.from_id = $2 and t.kind = $3
            and t.to_kind in ('session', 'person')
            and exists (select 1 from public.graph_nodes n
                where n.kind = $1 and n.id = $2
                    and ((select current_setting('role', true) is distinct from 'dispatch_app')
                        or (case when (select public.dispatch_viewer_projects()) is not null and n.project_key is not null then (select public.dispatch_viewer_projects()) @> array[n.project_key] else public.dispatch_node_visible(n.kind, n.id, n.project_key, n.parties) end
                            and (n.visibility <> 'author' or coalesce(
                                public.dispatch_graph_author(n.made_by) =
                                public.dispatch_graph_author(public.dispatch_viewer_credential()), false)))))
        order by t.to_kind, t.to_id, t.seq desc
    ) held
    where held.asserted
    order by held.seq desc limit 1
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_issues_naming_blocker(target text, cut timestamp with time zone)
 RETURNS TABLE(issue_key text)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select kept.issue_key from (
		select found.issue_key, found.project_key, found.artifact_id, found.type, found.payload,
			found.rule_project, found.source_rule_project from (
			select e.issue_key, e.created_at, e.project_key, e.artifact_id, e.type, e.payload,
				e.rule_project, e.source_rule_project from public.events e
			where e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.payload->'blocked_by' @> jsonb_build_array($1::text)
			offset 0) found
		where found.created_at <= $2
		offset 0) kept
	where (select public.dispatch_caller_reads_every_row())
		or case when (select public.dispatch_viewer_projects()) is not null and (kept.rule_project is not null or kept.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[kept.rule_project, kept.source_rule_project], null)
				and (kept.source_rule_project is null or public.dispatch_session_content_visible(case when kept.payload->>'target' like 'session:%' then substr(kept.payload->>'target', 9) else kept.payload->>'session_id' end))
			else public.dispatch_event_row_visible(kept.project_key, kept.issue_key, kept.artifact_id, kept.type, kept.payload) end
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_issues_naming_parent(parent text, cut timestamp with time zone)
 RETURNS TABLE(issue_key text)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 10
 SET search_path TO 'pg_catalog', 'public'
AS $function$
	select e.issue_key from public.events e
	where e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.payload->>'parent' = $1 and e.created_at <= $2
		and ((select public.dispatch_caller_reads_every_row())
			or case when (select public.dispatch_viewer_projects()) is not null and (e.rule_project is not null or e.source_rule_project is not null)
				then (select public.dispatch_viewer_projects()) @> array_remove(array[e.rule_project, e.source_rule_project], null)
					and (e.source_rule_project is null or public.dispatch_session_content_visible(case when e.payload->>'target' like 'session:%' then substr(e.payload->>'target', 9) else e.payload->>'session_id' end))
				else public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) end)
$function$;

CREATE OR REPLACE FUNCTION public.dispatch_post_created_event(post text, kind text)
 RETURNS TABLE(id bigint)
 LANGUAGE sql
 STABLE PARALLEL SAFE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
	select created.id from (
		select e.id, e.project_key, e.issue_key, e.artifact_id, e.type, e.payload,
			e.rule_project, e.source_rule_project
		from public.events e
		where $2 = 'comment.created' and e.type = 'comment.created' and e.payload->>'id' = $1
		union all
		select e.id, e.project_key, e.issue_key, e.artifact_id, e.type, e.payload,
			e.rule_project, e.source_rule_project
		from public.events e
		where $2 = 'message.created' and e.type = 'message.created' and e.payload->>'id' = $1
	) created
	where case when (select public.dispatch_viewer_projects()) is not null and (created.rule_project is not null or created.source_rule_project is not null)
			then (select public.dispatch_viewer_projects()) @> array_remove(array[created.rule_project, created.source_rule_project], null)
				and (created.source_rule_project is null or public.dispatch_session_content_visible(case when created.payload->>'target' like 'session:%' then substr(created.payload->>'target', 9) else created.payload->>'session_id' end))
			else public.dispatch_event_row_visible(created.project_key, created.issue_key,
				created.artifact_id, created.type, created.payload) end
	order by created.id desc limit 1
$function$;
