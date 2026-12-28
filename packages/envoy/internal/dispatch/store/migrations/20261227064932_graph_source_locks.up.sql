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
as $graph_locks$
declare
  lock_input_session_id text;
begin
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'session') and (t.id is not null))
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind <> 'value') and (t.from_kind = 'session') and (t.from_id is not null)) or ((t.to_kind = 'session') and (t.to_id is not null)) or ((t.to_kind <> 'value') and ('session' = t.from_kind) and (t.from_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null))
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'session') and (t.from_id is not null)) or ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (t.from_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null))
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null))
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null))
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null))
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null))
  ) then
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
) t where 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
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
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where t.to_kind = 'session' and t.to_id is not null
union all
select (t.to_id)::text as id from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null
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
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'session') and t.id is not null)
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind <> 'value') and (t.from_kind = 'session') and t.from_id is not null) or ((t.to_kind = 'session') and t.to_id is not null)
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'session') and t.from_id is not null) or ((t.to_kind = 'session') and t.to_id is not null)
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and t.to_id is not null)
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and t.to_id is not null)
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and t.to_id is not null)
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'session') and t.to_id is not null)
  ) then
  perform 1 from "public"."agent_sessions" p
  join (
    select distinct "id" from (
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."agent_sessions" p on ((p.id = t.id)) where ((t.kind = 'session'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id))) where ((t.to_kind <> 'value') and (t.from_kind = 'session'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.to_id)) where ((t.to_kind = 'session'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.from_id)) where ((t.from_kind = 'session'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.to_id)) where ((t.to_kind = 'session'))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.to_id)) where ((t.to_kind = 'session'))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.to_id)) where ((t.to_kind = 'session'))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.to_id)) where ((t.to_kind = 'session'))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."agent_sessions" p on ((p.id = t.to_id)) where ((t.to_kind = 'session'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind in ('artifact', 'document'))) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind in ('artifact', 'document'))) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) or ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where (t.artifact_id is not null) or ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind in ('artifact', 'document'))) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
  ) then
  perform 1 from "public"."artifacts" p
  join (
    select distinct "id" from (
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."artifacts" p on (((p.ref_key = t.id or p.id::text = t.id))) where ((t.kind in ('artifact', 'document')))
union all
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.id, '#', 1))) where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id))) where ((t.to_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.from_id or p.id::text = t.from_id))) where ((t.from_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.from_id, '#', 1))) where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id))) where ((t.to_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.id = t.artifact_id)) where (true)
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id))) where ((t.to_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id))) where ((t.to_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id))) where ((t.to_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."artifacts" p on (((p.ref_key = t.to_id or p.id::text = t.to_id))) where ((t.to_kind in ('artifact', 'document')))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."artifacts" p on ((p.ref_key = split_part(t.to_id, '#', 1))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'ask') and t.id is not null) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%'))
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'ask') and t.from_id is not null) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'ask/%')) or ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where (t.ask_id is not null) or ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'ask') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
  ) then
  perform 1 from "public"."asks" p
  join (
    select distinct "id" from (
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."asks" p on ((p.id::text = t.id)) where ((t.kind = 'ask'))
union all
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.id, '#', 1), '/', 2))) where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'ask'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.from_id)) where ((t.from_kind = 'ask'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2))) where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'ask/%'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'ask'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'ask'))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id = t.ask_id)) where (true)
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'ask'))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'ask'))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'ask'))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."asks" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'comment') and t.id is not null) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%'))
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'comment') and t.from_id is not null) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'comment/%')) or ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where (t.comment_id is not null) or ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'comment') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
  ) then
  perform 1 from "public"."comments" p
  join (
    select distinct "id" from (
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."comments" p on ((p.id::text = t.id)) where ((t.kind = 'comment'))
union all
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.id, '#', 1), '/', 2))) where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'comment'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.from_id)) where ((t.from_kind = 'comment'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2))) where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'comment/%'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'comment'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'comment'))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'comment'))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id = t.comment_id)) where (true)
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'comment'))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'comment'))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."comments" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'result') and t.id is not null)
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'result') and t.to_id is not null)
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'result') and t.from_id is not null) or ((t.to_kind = 'result') and t.to_id is not null)
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'result') and t.to_id is not null)
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'result') and t.to_id is not null)
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'result') and t.to_id is not null)
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'result') and t.to_id is not null)
  ) then
  perform 1 from "public"."check_results" p
  join (
    select distinct "created_at", "id" from (
select p."created_at", p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."check_results" p on ((p.id::text = t.id)) where ((t.kind = 'result'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'result'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.from_id)) where ((t.from_kind = 'result'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'result'))
union all
select p."created_at", p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'result'))
union all
select p."created_at", p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'result'))
union all
select p."created_at", p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'result'))
union all
select p."created_at", p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."check_results" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'result'))
    ) candidates
  ) lock_input_keys using ("created_at", "id")
  order by p."created_at", p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'component') and t.id is not null)
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'component') and t.to_id is not null)
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'component') and t.from_id is not null) or ((t.to_kind = 'component') and t.to_id is not null)
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'component') and t.to_id is not null)
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'component') and t.to_id is not null)
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'component') and t.to_id is not null)
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'component') and t.to_id is not null)
  ) then
  perform 1 from "public"."components" p
  join (
    select distinct "project_key", "id" from (
select p."project_key", p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.id)) where ((t.kind = 'component'))
union all
select p."project_key", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.to_id)) where ((t.to_kind = 'component'))
union all
select p."project_key", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.from_id)) where ((t.from_kind = 'component'))
union all
select p."project_key", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.to_id)) where ((t.to_kind = 'component'))
union all
select p."project_key", p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.to_id)) where ((t.to_kind = 'component'))
union all
select p."project_key", p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.to_id)) where ((t.to_kind = 'component'))
union all
select p."project_key", p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.to_id)) where ((t.to_kind = 'component'))
union all
select p."project_key", p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."components" p on ((p.project_key || '/' || p.id = t.to_id)) where ((t.to_kind = 'component'))
    ) candidates
  ) lock_input_keys using ("project_key", "id")
  order by p."project_key", p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'handoff') and t.id is not null)
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'handoff') and t.to_id is not null)
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'handoff') and t.from_id is not null) or ((t.to_kind = 'handoff') and t.to_id is not null)
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff') and t.to_id is not null)
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff') and t.to_id is not null)
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff') and t.to_id is not null)
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where ((t.to_kind = 'handoff') and t.to_id is not null)
  ) then
  perform 1 from "public"."handoffs" p
  join (
    select distinct "id" from (
select p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."handoffs" p on ((p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end))) where ((t.kind = 'handoff'))
union all
select p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end))) where ((t.to_kind = 'handoff'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.from_id) and (p.id = (case when (t.from_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.from_id)::uuid end))) where ((t.from_kind = 'handoff'))
union all
select p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end))) where ((t.to_kind = 'handoff'))
union all
select p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end))) where ((t.to_kind = 'handoff'))
union all
select p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end))) where ((t.to_kind = 'handoff'))
union all
select p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end))) where ((t.to_kind = 'handoff'))
union all
select p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."handoffs" p on ((p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end))) where ((t.to_kind = 'handoff'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t where ((t.kind = 'message') and t.id is not null) or ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%'))
union all
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where ((t.from_kind = 'message') and t.from_id is not null) or ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'message/%')) or ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where (t.message_id is not null) or ((t.to_kind = 'message') and t.to_id is not null) or ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
  ) then
  perform 1 from "public"."messages" p
  join (
    select distinct "created_at", "id" from (
select p."created_at", p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."messages" p on ((p.id::text = t.id)) where ((t.kind = 'message'))
union all
select p."created_at", p."id" from (
select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.id, '#', 1), '/', 2))) where ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.from_id)) where ((t.from_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2))) where ((t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
union all
select p."created_at", p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id = t.message_id)) where (true)
union all
select p."created_at", p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = t.to_id)) where ((t.to_kind = 'message'))
union all
select p."created_at", p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."messages" p on ((p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))) where ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%'))
    ) candidates
  ) lock_input_keys using ("created_at", "id")
  order by p."created_at", p."id"
  for key share of p;
  end if;
  if exists (
select from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t where ((t.to_kind <> 'value') and t.from_kind is not null and t.from_id is not null) or ((t.to_kind = 'value') and t.from_kind is not null and t.from_id is not null) or (t.to_id is not null) or (t.from_kind is not null and t.from_id is not null)
union all
select from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t where (t.from_id is not null) or (t.to_id is not null)
union all
select from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t where (t.to_id is not null)
union all
select from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t where (t.to_id is not null)
union all
select from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t where (t.to_id is not null)
union all
select from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t where (t.to_id is not null)
  ) then
  perform 1 from "public"."graph_nodes" p
  join (
    select distinct "kind", "id" from (
select p."kind", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = t.from_kind) and (p.id = t.from_id)) where ((t.to_kind <> 'value'))
union all
select p."kind", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = t.from_kind) and (p.id = t.from_id)) where ((t.to_kind = 'value'))
union all
select p."kind", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)) where (true)
union all
select p."kind", p."id" from (
select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = t.from_kind) and (p.id = t.from_id)) where (true)
union all
select p."kind", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (p.id = t.from_id)) where (true)
union all
select p."kind", p."id" from (
select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)) where (true)
union all
select p."kind", p."id" from (
select input.artifact_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)) where (true)
union all
select p."kind", p."id" from (
select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)) where (true)
union all
select p."kind", p."id" from (
select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)) where (true)
union all
select p."kind", p."id" from (
select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)
) t join "public"."graph_nodes" p on ((p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)) where (true)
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
