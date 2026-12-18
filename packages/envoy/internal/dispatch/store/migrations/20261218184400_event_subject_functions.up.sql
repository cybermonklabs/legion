-- 20261218184400_event_subject_functions.up.sql — the functions that compute an event's subject,
-- and the key triggers of events and of the rows keyed from their event.
--
-- An event's subject is the project it belongs to, or, for an event of no project, its owner and
-- the parties who read it beside every full member. Each function reads only columns main holds
-- (events', issues', artifacts', messages', agent_sessions', session_owners'), never a key column a
-- key slice adds, so an event the fill has not reached, and a row keyed from it, still gets its true
-- subject.
--
-- - dispatch_subject_of_message(issue_key, author, target, in_reply_to) is a message's subject: an
--   issue's message is its issue's project. A direct message is its thread root's (up in_reply_to,
--   64 deep at most, as user_threads_message walks): the project of the root's author session, else
--   of its target session; else owned by the root's author, else by its target, else by the
--   deployment, with parties the root's author and target and each person session_owners ties
--   either session to. It takes the message's columns rather than its id, so a messages trigger can
--   call it for the row its own insert is writing.
-- - dispatch_subject_of_event(project_key, issue_key, artifact_id, type, payload) is an event's
--   subject: its project_key where set; else its issue's project; else its document's project, or a
--   conversation file's session's project or owner (dispatch_session_owner). An event of no owner
--   is the deployment's for priority.updated, access_group.changed and
--   github_repository.invalidated, which name no project; its payload document's for
--   references.published; its message's for message.*; else its payload session's, the one target
--   names, else session_id. An event of references.published, message.* or
--   user_agent_state.updated, the other kinds of no owner Dispatch writes (events.eventOwnerKey),
--   whose payload names no row it can read is the deployment's too. An event of any other kind of
--   no owner whose payload names no session, or of an issue or a document that is gone, is left
--   unkeyed, so the key census names it, flip slice 3's check refuses it, and no new kind of event
--   becomes readable to every full member unseen
--   (store.TestOnlyTheNamedKindsOfNoOwnerFallToTheDeployment).
-- - dispatch_keys_of_event() is events' key trigger. It reads an issue event's issue `for key share`,
--   as each issue-keyed key trigger does (20261217062945), so an insert and the issue's move
--   serialize and the move's re-key (20261218184406) sees the event.
-- - dispatch_keys_from_event() is the key trigger of a row whose event_id names its event
--   (outbox_role_copy_expiries, project_access_changes): project_key, and owner and parties where the
--   trigger's argument is 'owner', from that event's subject. project_access_changes holds a column
--   named owner already, the project owner's login, so the trigger writes owner columns only where
--   it is told the table's are the key's. It reads the event's issue `for key share` as above.
--
-- Each runs as its owner (security definer) with search_path pinned, so it reads the true rows past
-- every policy, and revokes EXECUTE from PUBLIC and grants it to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). None casts a payload value it has not matched
-- first, so no payload can fail an insert.
--
-- This makes functions. Making one takes no table lock, and nothing calls one until the key
-- migrations after this one create their triggers. Rollback is an image rollback; the functions
-- stay with the columns they fill.

create function public.dispatch_subject_of_message(message_issue_key text, message_author jsonb, message_target text,
	message_in_reply_to uuid, out project_key text, out owner text, out parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public
as $$
declare
  root_author jsonb := message_author;
  root_target text := message_target;
  parent uuid := message_in_reply_to;
  depth integer := 0;
  found_author jsonb;
  found_target text;
  found_parent uuid;
  author_session text;
  target_session text;
  author_party text;
begin
  if message_issue_key is not null then
    project_key := (select i.project_key from public.issues i where i.key = message_issue_key);
    return;
  end if;
  while parent is not null and depth < 64 loop
    select m.author, m.target, m.in_reply_to into found_author, found_target, found_parent
    from public.messages m where m.id = parent;
    exit when not found;
    root_author := found_author;
    root_target := found_target;
    parent := found_parent;
    depth := depth + 1;
  end loop;
  author_session := case when root_author ->> 'kind' = 'session' then nullif(root_author ->> 'id', '') end;
  author_party := case root_author ->> 'kind'
    when 'session' then 'session:' || author_session
    when 'user' then 'person:' || nullif(root_author ->> 'id', '') end;
  target_session := case when root_target like 'session:_%' then substr(root_target, 9) end;
  project_key := coalesce(
    (select a.project_key from public.agent_sessions a where a.id = author_session),
    (select a.project_key from public.agent_sessions a where a.id = target_session));
  if project_key is not null then
    return;
  end if;
  owner := coalesce(author_party, 'session:' || target_session, 'deployment');
  parties := array(
    select party from unnest(array[author_party, 'session:' || target_session]) party where party is not null
    union
    select 'person:' || o.login from public.session_owners o where o.session_id in (author_session, target_session)
    order by 1);
end $$;
revoke execute on function public.dispatch_subject_of_message(text, jsonb, text, uuid) from public;
grant execute on function public.dispatch_subject_of_message(text, jsonb, text, uuid) to dispatch_app;

create function public.dispatch_subject_of_event(event_project_key text, event_issue_key text, event_artifact_id uuid,
	event_type text, event_payload jsonb, out subject_project text, out subject_owner text, out subject_parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public
as $$
declare
  uuid_form constant text := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
  document_session text;
  named_message text;
  named_session text;
begin
  if event_project_key is not null then
    subject_project := event_project_key;
    return;
  end if;
  if event_issue_key is not null then
    subject_project := (select i.project_key from public.issues i where i.key = event_issue_key);
    return;
  end if;
  if event_artifact_id is not null then
    select a.project_key, a.session_id into subject_project, document_session
    from public.artifacts a where a.id = event_artifact_id;
    if subject_project is null and document_session is not null then
      select o.project_key, o.owner, o.parties into subject_project, subject_owner, subject_parties
      from public.dispatch_session_owner(document_session) o;
    end if;
    return;
  end if;
  if event_type in ('priority.updated', 'access_group.changed', 'github_repository.invalidated') then
    subject_owner := 'deployment';
    subject_parties := '{}';
    return;
  end if;
  named_message := coalesce(event_payload ->> 'message_id', event_payload ->> 'id');
  if event_type = 'references.published' and event_payload ->> 'artifact_id' ~* uuid_form then
    select s.subject_project, s.subject_owner, s.subject_parties into subject_project, subject_owner, subject_parties
    from public.dispatch_subject_of_event(null, null, (event_payload ->> 'artifact_id')::uuid, null, null) s;
  elsif event_type like 'message.%' and named_message ~* uuid_form then
    select s.project_key, s.owner, s.parties into subject_project, subject_owner, subject_parties
    from public.messages m
    cross join lateral public.dispatch_subject_of_message(m.issue_key, m.author, m.target, m.in_reply_to) s
    where m.id = named_message::uuid;
  end if;
  if subject_project is null and subject_owner is null then
    named_session := case when event_payload ->> 'target' like 'session:_%' then substr(event_payload ->> 'target', 9)
      else nullif(event_payload ->> 'session_id', '') end;
    if named_session is not null then
      select o.project_key, o.owner, o.parties into subject_project, subject_owner, subject_parties
      from public.dispatch_session_owner(named_session) o;
    end if;
  end if;
  if subject_project is null and subject_owner is null and event_type in ('message.accepted', 'message.answered',
      'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn',
      'references.published', 'user_agent_state.updated') then
    subject_owner := 'deployment';
    subject_parties := '{}';
  end if;
end $$;
revoke execute on function public.dispatch_subject_of_event(text, text, uuid, text, jsonb) from public;
grant execute on function public.dispatch_subject_of_event(text, text, uuid, text, jsonb) to dispatch_app;

create function public.dispatch_keys_of_event() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  perform 1 from public.issues i where i.key = new.issue_key for key share;
  select s.subject_project, s.subject_owner, s.subject_parties
  into new.subject_project, new.subject_owner, new.subject_parties
  from public.dispatch_subject_of_event(new.project_key, new.issue_key, new.artifact_id, new.type, new.payload) s;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_event() from public;
grant execute on function public.dispatch_keys_of_event() to dispatch_app;

create function public.dispatch_keys_from_event() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  event_project text;
  event_owner text;
  event_parties text[];
begin
  perform 1 from public.events e join public.issues i on i.key = e.issue_key
  where e.id = new.event_id
  for key share of i;
  select s.subject_project, s.subject_owner, s.subject_parties into event_project, event_owner, event_parties
  from public.events e
  cross join lateral public.dispatch_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) s
  where e.id = new.event_id;
  new.project_key := event_project;
  if tg_nargs > 0 and tg_argv[0] = 'owner' then
    new.owner := event_owner;
    new.parties := event_parties;
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_event() from public;
grant execute on function public.dispatch_keys_from_event() to dispatch_app;
