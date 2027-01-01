create or replace function public.dispatch_lock_graph_inputs(
  node_kinds text[], node_ids text[], node_projects text[],
  tuple_from_kinds text[], tuple_from_ids text[], tuple_kinds text[],
  tuple_to_kinds text[], tuple_to_ids text[],
  ref_from_kinds text[], ref_from_ids text[], ref_to_kinds text[], ref_to_ids text[],
  document_ids uuid[], document_to_kinds text[], document_to_ids text[],
  ask_ids uuid[], ask_to_kinds text[], ask_to_ids text[],
  comment_ids uuid[], comment_to_kinds text[], comment_to_ids text[],
  message_ids uuid[], message_to_kinds text[], message_to_ids text[]
) returns void
language plpgsql volatile security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $graph_locks$
declare
  lock_input_session_id text;
  names_sessions boolean;
  names_agent_sessions boolean;
  names_artifacts boolean;
  names_asks boolean;
  names_comments boolean;
  names_check_results boolean;
  names_handoffs boolean;
  names_messages boolean;
  names_going_requests boolean;
  names_going_runs boolean;
  names_graph_nodes boolean;
begin
  select bool_or(input.names_sessions), bool_or(input.names_agent_sessions), bool_or(input.names_artifacts), bool_or(input.names_asks), bool_or(input.names_comments), bool_or(input.names_check_results), bool_or(input.names_handoffs), bool_or(input.names_messages), bool_or(input.names_going_requests), bool_or(input.names_going_runs), bool_or(input.names_graph_nodes)
  into names_sessions, names_agent_sessions, names_artifacts, names_asks, names_comments, names_check_results, names_handoffs, names_messages, names_going_requests, names_going_runs, names_graph_nodes
  from (
    select ((t.kind = 'session') and (t.id is not null)) as names_sessions,
      ((t.kind = 'session') and t.id is not null) as names_agent_sessions,
      ((t.kind in ('artifact', 'document'))) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      ((t.kind = 'ask') and t.id is not null) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%')) as names_asks,
      ((t.kind = 'comment') and t.id is not null) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%')) as names_comments,
      ((t.kind = 'result') and t.id is not null) as names_check_results,
      ((t.kind = 'handoff') and t.id is not null) as names_handoffs,
      ((t.kind = 'message') and t.id is not null) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%')) as names_messages,
      ((t.kind = 'interaction') and t.id is not null) as names_going_requests,
      ((t.kind = 'interaction') and t.id is not null) as names_going_runs,
      false as names_graph_nodes
    from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t
    union all
    select ((t.to_kind <> 'value') and (t.from_kind = 'session') and (t.from_id is not null)) or ((t.to_kind = 'session') and (t.to_id is not null)) or ((t.to_kind <> 'value') and ('session' = t.from_kind) and (t.from_id is not null)) or ((t.to_kind <> 'value') and (not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) or ((t.from_kind = 'interaction') and (t.to_kind = 'value') and ('session' = t.from_kind) and (t.from_id is not null)) as names_sessions,
      ((t.to_kind <> 'value') and (t.from_kind = 'session') and t.from_id is not null) or ((t.to_kind = 'session') and t.to_id is not null) as names_agent_sessions,
      ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) as names_asks,
      ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) as names_comments,
      ((t.to_kind = 'result') and t.to_id is not null) as names_check_results,
      ((t.to_kind = 'handoff') and t.to_id is not null) as names_handoffs,
      ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) as names_messages,
      false as names_going_requests,
      false as names_going_runs,
      ((t.to_kind <> 'value') and t.from_kind is not null and t.from_id is not null) or ((t.to_kind = 'value') and t.from_kind is not null and t.from_id is not null) or ((t.to_kind <> 'value') and (not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) and t.to_id is not null) or (t.from_kind is not null and t.from_id is not null) or ((t.from_kind = 'interaction') and (t.to_kind = 'value') and t.from_kind is not null and t.from_id is not null) as names_graph_nodes
    from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t
    union all
    select ((t.from_kind = 'session') and (t.from_id is not null)) or ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (t.from_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) as names_sessions,
      ((t.from_kind = 'session') and t.from_id is not null) or ((t.to_kind = 'session') and t.to_id is not null) as names_agent_sessions,
      ((t.from_kind in ('artifact', 'document'))) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) or ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      ((t.from_kind = 'ask') and t.from_id is not null) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'ask/%')) or ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) as names_asks,
      ((t.from_kind = 'comment') and t.from_id is not null) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'comment/%')) or ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) as names_comments,
      ((t.from_kind = 'result') and t.from_id is not null) or ((t.to_kind = 'result') and t.to_id is not null) as names_check_results,
      ((t.from_kind = 'handoff') and t.from_id is not null) or ((t.to_kind = 'handoff') and t.to_id is not null) as names_handoffs,
      ((t.from_kind = 'message') and t.from_id is not null) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'message/%')) or ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) as names_messages,
      false as names_going_requests,
      false as names_going_runs,
      (t.from_id is not null) or (t.to_id is not null) as names_graph_nodes
    from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t
    union all
    select ((t.to_kind = 'session') and (t.to_id is not null)) or ((not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) as names_sessions,
      ((t.to_kind = 'session') and t.to_id is not null) as names_agent_sessions,
      (t.artifact_id is not null) or ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) as names_asks,
      ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) as names_comments,
      ((t.to_kind = 'result') and t.to_id is not null) as names_check_results,
      ((t.to_kind = 'handoff') and t.to_id is not null) as names_handoffs,
      ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) as names_messages,
      false as names_going_requests,
      false as names_going_runs,
      ((not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) and t.to_id is not null) as names_graph_nodes
    from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t
    union all
    select ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) as names_sessions,
      ((t.to_kind = 'session') and t.to_id is not null) as names_agent_sessions,
      ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      (t.ask_id is not null) or ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) as names_asks,
      ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) as names_comments,
      ((t.to_kind = 'result') and t.to_id is not null) as names_check_results,
      ((t.to_kind = 'handoff') and t.to_id is not null) as names_handoffs,
      ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) as names_messages,
      false as names_going_requests,
      false as names_going_runs,
      (t.to_id is not null) as names_graph_nodes
    from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t
    union all
    select ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) as names_sessions,
      ((t.to_kind = 'session') and t.to_id is not null) as names_agent_sessions,
      ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) as names_asks,
      (t.comment_id is not null) or ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) as names_comments,
      ((t.to_kind = 'result') and t.to_id is not null) as names_check_results,
      ((t.to_kind = 'handoff') and t.to_id is not null) as names_handoffs,
      ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) as names_messages,
      false as names_going_requests,
      false as names_going_runs,
      (t.to_id is not null) as names_graph_nodes
    from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t
    union all
    select ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) as names_sessions,
      ((t.to_kind = 'session') and t.to_id is not null) as names_agent_sessions,
      ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) as names_artifacts,
      ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) as names_asks,
      ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) as names_comments,
      ((t.to_kind = 'result') and t.to_id is not null) as names_check_results,
      ((t.to_kind = 'handoff') and t.to_id is not null) as names_handoffs,
      (t.message_id is not null) or ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) as names_messages,
      false as names_going_requests,
      false as names_going_runs,
      (t.to_id is not null) as names_graph_nodes
    from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t
  ) input;
  if names_sessions then
  for lock_input_session_id in
    select distinct named.id from (
select (t.id)::text as id from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where t.kind = 'session' and t.id is not null
union all
select (t.from_id)::text as id from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where t.to_kind <> 'value' and t.from_kind = 'session' and t.from_id is not null and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)
union all
select (t.to_id)::text as id from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.from_id)::text as id from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where t.to_kind <> 'value' and 'session' = t.from_kind and t.from_id is not null
union all
select (t.to_id)::text as id from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where t.to_kind <> 'value' and not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) and 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
union all
select (t.from_id)::text as id from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where t.from_kind = 'interaction' and t.to_kind = 'value' and 'session' = t.from_kind and t.from_id is not null
union all
select (t.from_id)::text as id from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where t.from_kind = 'session' and t.from_id is not null
union all
select (t.to_id)::text as id from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.from_id)::text as id from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where 'session' = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and t.from_id is not null
union all
select (t.to_id)::text as id from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) and 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
    ) named where named.id is not null order by named.id
  loop
    perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share;
    if not found then
      perform pg_advisory_xact_lock_shared(1397052243, hashtext(lock_input_session_id));
    end if;
  end loop;
  end if;
  if names_agent_sessions then
  perform 1 from "public"."agent_sessions" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.id))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind <> 'value') and (t.from_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.to_id))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.from_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.to_id))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_artifacts then
  perform 1 from "public"."artifacts" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.id or p.id::text = t.id)))
union all
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.id, '#', 1)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1)))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.from_id or p.id::text = t.from_id)))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.from_id, '#', 1)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1)))
union all
select p."id" from (select distinct t."artifact_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t) t join "public"."artifacts" p on ((p.id = t.artifact_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1)))
union all
select p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1)))
union all
select p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1)))
union all
select p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document')))) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id)))
union all
select p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1)))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_asks then
  perform 1 from "public"."asks" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.id))
union all
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.from_id))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."ask_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t) t join "public"."asks" p on ((p.id = t.ask_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.to_id))
union all
select p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_comments then
  perform 1 from "public"."comments" p
  join (
    select distinct "created_at", "id" from (
select p."created_at", p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.id))
union all
select p."created_at", p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.from_id))
union all
select p."created_at", p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."comment_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t) t join "public"."comments" p on ((p.id = t.comment_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'comment'))) t join "public"."comments" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
    ) candidates
  ) lock_input_keys using ("created_at", "id")
  order by p."created_at", p."id"
  for key share of p;
  end if;
  if names_check_results then
  perform 1 from "public"."check_results" p
  join (
    select distinct "created_at", "id" from (
select p."created_at", p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.from_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'result'))) t join "public"."check_results" p on ((p.id::text = t.to_id))
    ) candidates
  ) lock_input_keys using ("created_at", "id")
  order by p."created_at", p."id"
  for key share of p;
  end if;
  if names_handoffs then
  perform 1 from "public"."handoffs" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)))
union all
select p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.from_id) and (p.id = (case when (t.from_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.from_id)::uuid end)))
union all
select p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)))
union all
select p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)))
union all
select p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)))
union all
select p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)))
union all
select p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff'))) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_messages then
  perform 1 from "public"."messages" p
  join (
    select distinct "created_at", "id" from (
select p."created_at", p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.id))
union all
select p."created_at", p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.from_id))
union all
select p."created_at", p."id" from (select distinct t."from_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
union all
select p."created_at", p."id" from (select distinct t."message_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t) t join "public"."messages" p on ((p.id = t.message_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'message'))) t join "public"."messages" p on ((p.id::text = t.to_id))
union all
select p."created_at", p."id" from (select distinct t."to_id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)))
    ) candidates
  ) lock_input_keys using ("created_at", "id")
  order by p."created_at", p."id"
  for key share of p;
  end if;
  if names_going_requests then
  perform 1 from "public"."going_requests" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'interaction'))) t join "public"."going_requests" p on ((p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_going_runs then
  perform 1 from "public"."going_runs" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'interaction'))) t join "public"."going_runs" p on ((p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_graph_nodes then
  perform 1 from "public"."graph_nodes" p
  join (
    select distinct "kind", "id" from (
select p."kind", p."id" from (select distinct t."from_id", t."from_kind" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t) t join "public"."graph_nodes" p on ((p.kind = t.from_kind) and (p.id = t.from_id))
union all
select p."kind", p."id" from (select distinct t."to_id", t."to_kind" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind <> 'value') and (not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))))) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id))
union all
select p."kind", p."id" from (select distinct t."from_id", t."from_kind" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t) t join "public"."graph_nodes" p on ((p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (p.id = t.from_id))
union all
select p."kind", p."id" from (select distinct t."to_id", t."to_kind" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id))
union all
select p."kind", p."id" from (select distinct t."to_id", t."to_kind" from (
select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))))) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id))
union all
select p."kind", p."id" from (select distinct t."to_id", t."to_kind" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id))
union all
select p."kind", p."id" from (select distinct t."to_id", t."to_kind" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id))
union all
select p."kind", p."id" from (select distinct t."to_id", t."to_kind" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id))
    ) candidates
  ) lock_input_keys using ("kind", "id")
  order by p."kind", p."id"
  for key share of p;
  end if;
end;

$graph_locks$;
revoke all on function public.dispatch_lock_graph_inputs(
  text[], text[], text[], text[], text[], text[], text[], text[],
  text[], text[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[]
) from public;
grant execute on function public.dispatch_lock_graph_inputs(
  text[], text[], text[], text[], text[], text[], text[], text[],
  text[], text[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[]
) to dispatch_app;
do $reader_grant$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_lock_graph_inputs(
  text[], text[], text[], text[], text[], text[], text[], text[],
  text[], text[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[]
) from dispatch_reader;
  end if;
end
$reader_grant$;
