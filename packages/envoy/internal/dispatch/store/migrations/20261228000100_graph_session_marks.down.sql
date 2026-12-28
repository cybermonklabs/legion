create or replace function public.agent_sessions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where (t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where (t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where ((t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id)) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null) or t.target_project_key is null);
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_key is null);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null) or t.target_project_key is null);
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_key is null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'session' and p.id = t.id) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'session' and p.id = t.id) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id)) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.session_id) and not (t.project_key is null and t.owner is null);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'session' and p.id = t.suggested_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.agent_sessions held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'events' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.events t, (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id');
end if;
if (new.id is distinct from old.id) and (started is null or 'events' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.events t, (select (old).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (old).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id');
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'session' and p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'session' and p.id = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'session' and p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'session' and p.id = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (started is null or 'session_owners' = any(started)) then
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'session_owners' = any(started)) then
update public.session_owners t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.session_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.agent_sessions_row_security_propagate() from public;
