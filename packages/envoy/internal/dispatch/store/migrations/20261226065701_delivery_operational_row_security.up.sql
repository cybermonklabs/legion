-- Delivery operations keep server-owned records behind their declared request boundaries.
create or replace function public.agent_sessions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id');
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'session' and p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'session' and p.id = t.id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id);
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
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
create or replace function public.artifact_versions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.artifacts t, (select (new).*) p where t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id) order by t.id for update of t;
end if;
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.artifact_id is distinct from old.artifact_id or new.number is distinct from old.number or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.artifact_versions held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.artifact_id is distinct from old.artifact_id or new.number is distinct from old.number) and (started is null or 'artifacts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.artifact_id is distinct from old.artifact_id or new.number is distinct from old.number or new.id is distinct from old.id) then
  perform 1 from public.artifacts t, (select (new).*) p where t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id) order by t.id for update of t;
end if;
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
end if;
if (new.artifact_id is distinct from old.artifact_id or new.number is distinct from old.number) and (started is null or 'artifacts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.artifact_id is distinct from old.artifact_id or new.number is distinct from old.number or new.id is distinct from old.id) then
  perform 1 from public.artifacts t, (select (old).*) p where t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id) order by t.id for update of t;
end if;
update public.artifacts t set "subject_project" = t."subject_project" from (select (old).*) p where t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_version_forms' = any(started)) then
update public.artifact_version_forms t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.version_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_version_forms' = any(started)) then
update public.artifact_version_forms t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.version_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.artifact_versions_row_security_propagate() from public;
create or replace function public.artifacts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text]) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text]);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then return null; end if;
  perform 1 from public.artifacts held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.created_at, t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.created_at, t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (new).*) p where p.id = t.check_artifact_id order by t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (old).*) p where p.id = t.check_artifact_id order by t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id) and t.from_id = any(array[p.ref_key, p.id::text])) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1) and split_part(t.from_id, '#', 1) collate "C" = p.ref_key and t.from_id collate "C" >= p.ref_key and t.from_id collate "C" < p.ref_key || '$') or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id) and t.from_id = any(array[p.ref_key, p.id::text])) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1) and split_part(t.from_id, '#', 1) collate "C" = p.ref_key and t.from_id collate "C" >= p.ref_key and t.from_id collate "C" < p.ref_key || '$') or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.artifact_id) or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.artifact_id) or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
update public.document_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
update public.document_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) and t.owner_key = p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) and t.owner_key = p.id::text;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_artifact_id) or (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and t.suggested_id = any(array[p.ref_key, p.id::text])) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_artifact_id) or (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and t.suggested_id = any(array[p.ref_key, p.id::text])) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$');
end if;
end if;
return null;
end
$$;
revoke all on function public.artifacts_row_security_propagate() from public;
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.comments p, (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
end if;
if (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'ask' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.from_id collate "C" >= 'ask/' || p.id::text and t.from_id collate "C" < 'ask/' || p.id::text || '0') or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'ask' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.from_id collate "C" >= 'ask/' || p.id::text and t.from_id collate "C" < 'ask/' || p.id::text || '0') or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.ask_id) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.ask_id) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text;
end if;
if (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_followers' = any(started)) then
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'ask/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'ask/' || p.id::text;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace function public.check_results_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.check_results held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'result' and p.id::text = t.from_id) or (t.to_kind = 'result' and p.id::text = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'result' and p.id::text = t.from_id) or (t.to_kind = 'result' and p.id::text = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'result' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'result' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'result' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'result' and p.id::text = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.result_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.check_results_row_security_propagate() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.comments p, (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
end if;
if (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'comment' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.from_id collate "C" >= 'comment/' || p.id::text and t.from_id collate "C" < 'comment/' || p.id::text || '0') or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'comment' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.from_id collate "C" >= 'comment/' || p.id::text and t.from_id collate "C" < 'comment/' || p.id::text || '0') or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.comment_id) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.comment_id) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text;
end if;
if (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'comment/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'comment/' || p.id::text;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.components_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.components held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'component' and p.project_key || '/' || p.id = t.from_id) or (t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id);
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'component' and p.project_key || '/' || p.id = t.from_id) or (t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.components_row_security_propagate() from public;
create or replace function public.definitions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project is distinct from old.project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.definitions held where held.ctid = new.ctid for update;
  if old.project is null and old.owner is null and (new.project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'define' and 'define:' || p.id::text = t.text_key;
end if;
if (new.id is distinct from old.id) and (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (old).*) p where t.source = 'define' and 'define:' || p.id::text = t.text_key;
end if;
end if;
return null;
end
$$;
revoke all on function public.definitions_row_security_propagate() from public;
create or replace function public.delivery_pull_requests_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.delivery_pull_requests held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
end if;
end if;
return null;
end
$$;
revoke all on function public.delivery_pull_requests_row_security_propagate() from public;
create or replace function public.delivery_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.delivery_runs held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref;
end if;
if (started is null or 'delivery_run_jobs' = any(started)) then
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_jobs' = any(started)) then
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (started is null or 'delivery_run_warnings' = any(started)) then
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_warnings' = any(started)) then
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.delivery_runs_row_security_propagate() from public;
create or replace function public.events_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.events held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'outbox_role_copy_expiries' = any(started)) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'outbox_role_copy_expiries' = any(started)) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
end if;
if (started is null or 'project_access_changes' = any(started)) then
update public.project_access_changes t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'project_access_changes' = any(started)) then
update public.project_access_changes t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
end if;
if (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'event' and p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (old).*) p where t.source = 'event' and p.id = t.event_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.events_row_security_propagate() from public;
create or replace function public.going_plan_rows_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.plan is distinct from old.plan or new.row is distinct from old.row or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.going_plan_rows held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_plan_landings' = any(started)) then
update public.going_plan_landings t set "project_key" = t."project_key" from (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan and p.row = t.row;
end if;
if (new.plan is distinct from old.plan or new.row is distinct from old.row or new.run_id is distinct from old.run_id) and (started is null or 'going_plan_landings' = any(started)) then
update public.going_plan_landings t set "project_key" = t."project_key" from (select (old).*) p where p.run_id = t.run_id and p.plan = t.plan and p.row = t.row;
end if;
end if;
return null;
end
$$;
revoke all on function public.going_plan_rows_row_security_propagate() from public;
create or replace function public.going_plans_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.plan is distinct from old.plan or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.going_plans held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_plan_rows' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.plan is distinct from old.plan or new.run_id is distinct from old.run_id) then
  perform 1 from public.going_plan_rows t, (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan order by t.run_id, t.plan, t.row for update of t;
end if;
update public.going_plan_rows t set "project_key" = t."project_key" from (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan;
end if;
if (new.plan is distinct from old.plan or new.run_id is distinct from old.run_id) and (started is null or 'going_plan_rows' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.plan is distinct from old.plan or new.run_id is distinct from old.run_id) then
  perform 1 from public.going_plan_rows t, (select (old).*) p where p.run_id = t.run_id and p.plan = t.plan order by t.run_id, t.plan, t.row for update of t;
end if;
update public.going_plan_rows t set "project_key" = t."project_key" from (select (old).*) p where p.run_id = t.run_id and p.plan = t.plan;
end if;
end if;
return null;
end
$$;
revoke all on function public.going_plans_row_security_propagate() from public;
create or replace function public.going_request_posts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.going_requests p, (select (new).*) t where p.id = t.request_id order by p.id for update of p;
end if;
update public.going_requests p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.request_id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.request_id is distinct from old.request_id) then return null; end if;
  perform 1 from public.going_request_posts held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.request_id is distinct from old.request_id) then
  perform 1 from public.going_requests p, (select (new).*) t where p.id = t.request_id order by p.id for update of p;
end if;
update public.going_requests p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.request_id;
if (new.request_id is distinct from old.request_id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.request_id is distinct from old.request_id) then
  perform 1 from public.going_requests p, (select (old).*) t where p.id = t.request_id order by p.id for update of p;
end if;
update public.going_requests p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.request_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.going_request_posts_row_security_propagate() from public;
create or replace function public.going_requests_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.going_requests held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.request_id;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.request_id;
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.request_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.going_requests_row_security_propagate() from public;
create or replace function public.going_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.going_runs held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_plans' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
  perform 1 from public.going_plans t, (select (new).*) p where p.id = t.run_id order by t.run_id, t.plan for update of t;
end if;
update public.going_plans t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_plans' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
  perform 1 from public.going_plans t, (select (old).*) p where p.id = t.run_id order by t.run_id, t.plan for update of t;
end if;
update public.going_plans t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.run_id;
end if;
if (started is null or 'going_run_events' = any(started)) then
update public.going_run_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_run_events' = any(started)) then
update public.going_run_events t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.run_id;
end if;
if (started is null or 'going_run_steps' = any(started)) then
update public.going_run_steps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_run_steps' = any(started)) then
update public.going_run_steps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.run_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.going_runs_row_security_propagate() from public;
create or replace function public.graph_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if new.kind = 'lens_kind' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind' and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if new.kind = 'lens_kind' then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind' and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if new.kind = 'lens_kind' then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind' and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if new.kind = 'lens_kind' then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind' and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if new.kind = 'lens_kind' then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind' and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if new.kind = 'lens_kind' then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind' and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.graph_nodes held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'workflow_tuples' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then
  perform 1 from (select t.* from public.workflow_tuples t, (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) t, public.workflow_nodes p where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then
  perform 1 from (select t.* from public.workflow_tuples t, (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) t, public.workflow_nodes p where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for no key update of p;
end if;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id and t.from_kind <> 'value' and t.from_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end));
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id and t.from_kind <> 'value' and t.from_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end));
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end));
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end));
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id and t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id and t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
end if;
return null;
end
$$;
revoke all on function public.graph_nodes_row_security_propagate() from public;
create or replace function public.handoffs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.handoffs held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'handoff' and p.id::text = t.from_id) or (t.to_kind = 'handoff' and p.id::text = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'handoff' and p.id::text = t.from_id) or (t.to_kind = 'handoff' and p.id::text = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'handoff' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'handoff' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'handoff' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'handoff' and p.id::text = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.handoffs_row_security_propagate() from public;
create or replace function public.issues_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'issue' and p.key = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
end if;
return null;
end
$$;
revoke all on function public.issues_row_security_propagate() from public;
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
end if;
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (old).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where p.in_reply_to = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'message' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.from_id collate "C" >= 'message/' || p.id::text and t.from_id collate "C" < 'message/' || p.id::text || '0') or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'message' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.from_id collate "C" >= 'message/' || p.id::text and t.from_id collate "C" < 'message/' || p.id::text || '0') or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.message_id) or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.message_id) or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'message/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'message/' || p.id::text;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
create or replace function public.priority_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.priority_nodes held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'priority_tuples' = any(started)) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where (p.kind = t.from_kind and p.id = t.from_id and (t.to_kind <> 'value' or t.to_kind = 'value')) or (p.kind = t.to_kind and p.id = t.to_id and t.to_kind <> 'value');
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'priority_tuples' = any(started)) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where (p.kind = t.from_kind and p.id = t.from_id and (t.to_kind <> 'value' or t.to_kind = 'value')) or (p.kind = t.to_kind and p.id = t.to_id and t.to_kind <> 'value');
end if;
end if;
return null;
end
$$;
revoke all on function public.priority_nodes_row_security_propagate() from public;
create or replace function public.projects_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where (p.key = t.project_key) or (t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'))) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (p.key = t.project_key) or (t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.')));
end if;
return null;
end
$$;
revoke all on function public.projects_row_security_propagate() from public;
create or replace function public.pull_request_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo or new.head_sha is distinct from old.head_sha) then return null; end if;
  perform 1 from public.pull_request_heads held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo or new.head_sha is distinct from old.head_sha) then
  perform 1 from public.delivery_runs t, (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo or new.head_sha is distinct from old.head_sha) then
  perform 1 from public.delivery_runs t, (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha))) or (lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha))) or (lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_heads_row_security_propagate() from public;
create or replace function public.request_key_steps_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.request_keys p set "subject_project" = p."subject_project" from (select (new).*) t where p.login = t.login and p.idempotency_key = t.idempotency_key;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login) then return null; end if;
  perform 1 from public.request_key_steps held where held.ctid = new.ctid for update;
update public.request_keys p set "subject_project" = p."subject_project" from (select (new).*) t where p.login = t.login and p.idempotency_key = t.idempotency_key;
if (new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login) then
update public.request_keys p set "subject_project" = p."subject_project" from (select (old).*) t where p.login = t.login and p.idempotency_key = t.idempotency_key;
end if;
end if;
return null;
end
$$;
revoke all on function public.request_key_steps_row_security_propagate() from public;
create or replace function public.search_text_versions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.search_text_versions held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'search_text_versions_spec' = any(started)) then
update public.search_text_versions_spec t set "project_key" = t."project_key" from (select (new).*) p where p.kind = 'issue' and p.id = t.id and p.event_seq = t.event_seq;
end if;
if (new.event_seq is distinct from old.event_seq or new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'search_text_versions_spec' = any(started)) then
update public.search_text_versions_spec t set "project_key" = t."project_key" from (select (old).*) p where p.kind = 'issue' and p.id = t.id and p.event_seq = t.event_seq;
end if;
end if;
return null;
end
$$;
revoke all on function public.search_text_versions_row_security_propagate() from public;
create or replace function public.workflow_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.workflow_nodes held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (p.kind = t.from_kind and p.id = t.from_id and (t.to_kind <> 'value' or t.to_kind = 'value')) or (p.kind = t.to_kind and p.id = t.to_id and t.to_kind <> 'value');
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (p.kind = t.from_kind and p.id = t.from_id and (t.to_kind <> 'value' or t.to_kind = 'value')) or (p.kind = t.to_kind and p.id = t.to_id and t.to_kind <> 'value');
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_nodes_row_security_propagate() from public;
create or replace function public.workflow_tuples_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.workflow_nodes p, (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then return null; end if;
  perform 1 from public.workflow_tuples held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
  perform 1 from public.workflow_nodes p, (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
if (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
  perform 1 from public.workflow_nodes p, (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_tuples_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.agent_sessions for each row execute function public.agent_sessions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifact_versions for each row execute function public.artifact_versions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifacts for each row execute function public.artifacts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.asks for each row execute function public.asks_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.check_results for each row execute function public.check_results_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.comments for each row execute function public.comments_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.components for each row execute function public.components_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.definitions for each row execute function public.definitions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.delivery_pull_requests for each row execute function public.delivery_pull_requests_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.delivery_runs for each row execute function public.delivery_runs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.events for each row execute function public.events_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_plan_rows for each row execute function public.going_plan_rows_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_plans for each row execute function public.going_plans_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_request_posts for each row execute function public.going_request_posts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_requests for each row execute function public.going_requests_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_runs for each row execute function public.going_runs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.graph_nodes for each row execute function public.graph_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.handoffs for each row execute function public.handoffs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert on public.issues for each row execute function public.issues_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.messages for each row execute function public.messages_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.priority_nodes for each row execute function public.priority_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert on public.projects for each row execute function public.projects_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.pull_request_heads for each row execute function public.pull_request_heads_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.request_key_steps for each row execute function public.request_key_steps_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.search_text_versions for each row execute function public.search_text_versions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_nodes for each row execute function public.workflow_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_tuples for each row execute function public.workflow_tuples_row_security_propagate();
alter view "public"."ci_receipt_uncovered" set (security_invoker = true);
alter view "public"."ci_repair_needs" set (security_invoker = true);
alter table only "public"."delivery_changes_pending" enable row level security;
create policy dispatch_row_security on "public"."delivery_changes_pending" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."delivery_changes_pending" from dispatch_app;
create policy dispatch_other_roles on "public"."delivery_changes_pending" using (not (select public.dispatch_request_role()));
alter table only "public"."delivery_session_group_members" enable row level security;
create policy dispatch_row_security on "public"."delivery_session_group_members" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."delivery_session_group_members" from dispatch_app;
create policy dispatch_other_roles on "public"."delivery_session_group_members" using (not (select public.dispatch_request_role()));
alter table only "public"."delivery_session_groups" enable row level security;
create policy dispatch_row_security on "public"."delivery_session_groups" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."delivery_session_groups" from dispatch_app;
create policy dispatch_other_roles on "public"."delivery_session_groups" using (not (select public.dispatch_request_role()));
alter table only "public"."delivery_settings" enable row level security;
create policy dispatch_row_security on "public"."delivery_settings" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."delivery_settings" from dispatch_app;
create policy dispatch_other_roles on "public"."delivery_settings" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_judgements" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_judgements" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_bot_judgements" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_bot_judgements" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_marks" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_marks" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_bot_marks" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_bot_marks" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_outcome_claims" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_outcome_claims" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_bot_outcome_claims" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_bot_outcome_claims" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_staging_claims" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_staging_claims" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_bot_staging_claims" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_bot_staging_claims" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_staging_prefixes" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_staging_prefixes" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_bot_staging_prefixes" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_bot_staging_prefixes" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_tree_claims" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_tree_claims" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_bot_tree_claims" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_bot_tree_claims" using (not (select public.dispatch_request_role()));
alter view "public"."merge_window_current_file_lists" set (security_invoker = true);
alter table only "public"."merge_window_passes" enable row level security;
create policy dispatch_row_security on "public"."merge_window_passes" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_window_passes" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_window_passes" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_window_queues" enable row level security;
create policy dispatch_row_security on "public"."merge_window_queues" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_window_queues" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_window_queues" using (not (select public.dispatch_request_role()));
alter table only "public"."pull_request_deploys" enable row level security;
create policy dispatch_row_security on "public"."pull_request_deploys" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."pull_request_deploys" from dispatch_app;
create policy dispatch_other_roles on "public"."pull_request_deploys" using (not (select public.dispatch_request_role()));
alter view "public"."pull_request_serving_window_checks" set (security_invoker = true);
alter table only "public"."pull_request_texts" enable row level security;
create policy dispatch_row_security on "public"."pull_request_texts" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."pull_request_texts" from dispatch_app;
create policy dispatch_other_roles on "public"."pull_request_texts" using (not (select public.dispatch_request_role()));

alter function public.issue_facts_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issue_filings_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_bot_index_staging_prefixes() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_facts_changed(), public.issue_filings_changed(),
    public.merge_bot_index_staging_prefixes(),
    public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz)
from public, dispatch_app, dispatch_row_limited;
