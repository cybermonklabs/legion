-- Recognize only the same UUID shapes as the event subject reader, without casting arbitrary payloads.
create function public.dispatch_message_event_id(kind text, payload jsonb) returns uuid
language sql immutable parallel safe as $$
  select case when $1 like 'message.%' and coalesce($2->>'message_id', $2->>'id')
    ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'
    then coalesce($2->>'message_id', $2->>'id')::uuid end
$$;

create or replace function public.dispatch_lock_event_session(event_project_key text, event_issue_key text, event_artifact_id uuid,
    event_type text, event_payload jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  document uuid;
  session text;
  message uuid := public.dispatch_message_event_id(event_type, event_payload);
begin
  if message is not null then
    perform public.dispatch_lock_message(message);
  end if;
  document := coalesce(event_artifact_id,
    public.dispatch_document_reference_of_event(event_project_key, event_issue_key, event_artifact_id, event_type, event_payload));
  if document is not null then
    perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = document;
  else
    session := public.dispatch_session_subject_of_event(event_project_key, event_issue_key, event_artifact_id, event_type, event_payload);
    if session is not null then
      perform public.dispatch_share_session_key(null, session);
    elsif message is not null and not exists (select from public.messages where id = message) then
      perform public.dispatch_share_session_key(null, case when event_payload->>'target' like 'session:_%'
        then substring(event_payload->>'target' from 9) else nullif(event_payload->>'session_id', '') end);
    end if;
  end if;
end $$;

create or replace function public.dispatch_subject_of_event(event_project_key text, event_issue_key text, event_artifact_id uuid,
    event_type text, event_payload jsonb, out subject_project text, out subject_owner text, out subject_parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  named_document uuid;
  named_message uuid;
  named_session text;
begin
  if event_type in ('child.added', 'child.status', 'child.removed') then
    subject_project := coalesce(
      (select i.project_key from public.issues i where i.key = event_payload ->> 'child_key'),
      (select p.key from public.projects p where p.key = substring(event_payload ->> 'child_key' from '^(.*)-[^-]*$')));
    if subject_project is not null then return; end if;
  end if;
  if event_project_key is not null then
    subject_project := event_project_key;
    return;
  end if;
  if event_issue_key is not null then
    select i.project_key into subject_project from public.issues i where i.key = event_issue_key;
    return;
  end if;
  named_document := coalesce(event_artifact_id,
    public.dispatch_document_reference_of_event(null, null, null, event_type, event_payload));
  if named_document is not null then
    select a.subject_project, a.owner, a.parties into subject_project, subject_owner, subject_parties
    from public.artifacts a where a.id = named_document;
    if found and subject_project is null and subject_owner is null then
      select k.project_key, k.owner, k.parties into subject_project, subject_owner, subject_parties
      from public.artifacts a cross join lateral public.dispatch_document_owner(a.project_key, a.session_id, a.parties) k
      where a.id = named_document;
    end if;
    if event_artifact_id is not null then return; end if;
  end if;
  named_message := public.dispatch_message_event_id(event_type, event_payload);
  if named_message is not null then
    select k.project_key, k.owner, k.parties into subject_project, subject_owner, subject_parties
    from public.dispatch_message_owner(named_message) k;
  end if;
  if subject_project is null and subject_owner is null then
    named_session := case when event_payload->>'target' like 'session:_%' then substring(event_payload->>'target' from 9)
      else nullif(event_payload->>'session_id', '') end;
    if named_session is not null then
      select o.project_key, o.owner, o.parties into subject_project, subject_owner, subject_parties
      from public.dispatch_session_owner(named_session) o;
    end if;
  end if;
  if subject_project is null and subject_owner is null and event_type in ('priority.updated', 'access_group.changed',
      'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted',
      'message.delivery', 'message.edited', 'message.withdrawn', 'references.published', 'user_agent_state.updated') then
    subject_owner := 'deployment';
    subject_parties := '{}';
  end if;
end $$;

create or replace function public.dispatch_project_of_item(item_kind text, item_id text) returns text
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare item uuid;
begin
  if item_id ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then item := item_id::uuid; end if;
  case item_kind
    when 'issue' then return (select i.project_key from public.issues i where i.key = item_id);
    when 'document', 'artifact' then
      if item is not null then
        return (select coalesce(a.project_key, s.project_key) from public.artifacts a
          left join public.agent_sessions s on s.id = a.session_id where a.id = item);
      end if;
      return (select coalesce(a.project_key, s.project_key) from public.artifacts a
        left join public.agent_sessions s on s.id = a.session_id where a.ref_key = item_id);
    when 'ask' then return (select coalesce(i.project_key, public.dispatch_project_of_item('document', k.artifact_id::text))
      from public.asks k left join public.issues i on i.key = k.issue_key where k.id = item);
    when 'comment' then return (select coalesce(i.project_key, public.dispatch_project_of_item('document', c.artifact_id::text))
      from public.comments c left join public.issues i on i.key = c.issue_key where c.id = item);
    when 'message' then return (select k.project_key from public.dispatch_message_owner(item) k);
    when 'block', 'document_block' then return public.dispatch_project_of_item('document', split_part(item_id, '#', 1));
    when 'comment_block' then return public.dispatch_project_of_item('comment', split_part(item_id, '#', 1));
    when 'ask_block', 'ask_part' then return public.dispatch_project_of_item('ask', split_part(item_id, '#', 1));
    when 'message_block' then return public.dispatch_project_of_item('message', split_part(item_id, '#', 1));
    when 'component' then return (select p.key from public.projects p where p.key = split_part(item_id, '/', 1));
    when 'result', 'check_result' then return (select i.project_key from public.check_results r join public.issues i on i.key = r.issue_key where r.id = item);
    else return null;
  end case;
end $$;

-- Extend the shared 4k/5k target helper rather than taking another lock after it. Every
-- conversation file and every direct-message root in a single call uses the same id order.
create or replace function public.dispatch_share_item_session_keys(item_kinds text[], item_ids text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare locked_session text;
begin
  for locked_session in
    with items as (select * from unnest(item_kinds, item_ids) as i(kind, id)),
    sessions as (
      select public.dispatch_session_of_item(i.kind, i.id) from items i
      union
      select s.id from items i join public.messages m on m.id = case
        when i.kind in ('message', 'message_block') and split_part(i.id, '#', 1)
          ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then split_part(i.id, '#', 1)::uuid end
      cross join lateral public.dispatch_message_sessions(m.author, m.target, m.in_reply_to) s(id)
      where m.issue_key is null)
    select session_id from sessions as s(session_id) where session_id is not null order by session_id
  loop
    perform public.dispatch_share_session_key(null, locked_session);
  end loop;
end $$;

create or replace function public.dispatch_search_term_queue_owner(source_kind text, source_issue text, source_artifact uuid, source_item uuid,
    out project_key text, out owner text, out parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if source_issue is not null then
    select i.project_key into project_key from public.issues i where i.key = source_issue;
  elsif source_artifact is not null then
    select k.project_key, k.owner, k.parties into project_key, owner, parties
    from public.artifacts a cross join lateral public.dispatch_document_owner(a.project_key, a.session_id) k where a.id = source_artifact;
  elsif source_kind = 'message' then
    select k.project_key, k.owner, k.parties into project_key, owner, parties from public.dispatch_message_owner(source_item) k;
  end if;
end $$;

create or replace function public.dispatch_keys_of_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  -- A nested enqueue already holds its source row. The placement will re-key it after the writer commits.
  if pg_trigger_depth() = 1 then
    if new.issue_key is not null then
      perform 1 from public.issues i where i.key = new.issue_key for key share;
    elsif new.artifact_id is not null then
      perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = new.artifact_id;
      perform 1 from public.artifacts a where a.id = new.artifact_id for key share;
    elsif new.kind = 'message' then
      perform public.dispatch_lock_message(new.item_id);
    end if;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_search_term_queue_owner(new.kind, new.issue_key, new.artifact_id, new.item_id) k;
  return new;
end $$;
