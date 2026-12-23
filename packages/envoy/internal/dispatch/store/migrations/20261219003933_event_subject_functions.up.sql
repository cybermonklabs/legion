-- 20261219003933_event_subject_functions.up.sql — the functions that compute an event's subject,
-- and the key triggers of events and of the rows keyed from their event.
--
-- An event's subject is the project it belongs to, or, for an event of no project, its owner and
-- the parties who read it beside every full member. A document event copies the document's
-- stored subject, falling back to placement and base owner only if the document is unfilled.
-- A copy expiry uses the event's stored subject, or derives it for an event written before 3k
-- that the fill has not reached. Neither fallback looks up people tied to a session.
--
-- - dispatch_subject_of_message takes a message's columns rather than its id, so a messages trigger
--   can call it for the row its own insert is writing.
-- - dispatch_subject_of_event gives the deployment an event of no owner whose payload names nothing
--   readable only for the kinds it names. An event of any other kind of no owner whose payload names
--   no session gets no owner by default: it is left unkeyed, the key census names it, and flip
--   slice 3's check refuses it, until this function names its kind
--   (store.TestOnlyTheNamedKindsOfNoOwnerFallToTheDeployment).
-- - The key triggers read an event's outer issue and any named child issue, or its document,
--   `for key share`. The issues (key, project_key) unique index makes a project move conflict
--   with that lock. Take the issue locks in key order, and read the subject in a separate
--   statement after the locks, so the second writer sees the first writer's commit.
-- - dispatch_lock_event_session takes, for an event whose key derives from a session, the advisory
--   lock on that session shared (pg_advisory_xact_lock_shared on hashtext('dispatch-session-key')
--   and the session's hashtext): a session's own event, and through dispatch_share_session_key
--   (20261218184331), as a document's own rows take it, an event of a conversation file and a
--   references.published event that names one. Both key triggers run it in a statement before any
--   other lock and before the one that reads the key, so a row reads its key after any placement
--   it waited on. A placement takes the same lock exclusive before writing (20261219002211)
--   and re-keys any event or expiry that committed first. Taking the shared lock before the
--   document's row lock keeps one order for every writer; the owner row locks do so too.
--   No writer appends an event to a conversation file today (an agent's workspace
--   document records no events, and events.lockEventOwner cannot scan its null project), so a
--   file's event comes only from a direct insert, which locks no file row before this trigger.
-- - dispatch_keys_from_event writes owner and parties only where its argument is 'owner':
--   project_access_changes holds a column named owner already, the project owner's login.
-- - dispatch_session_subject_of_event(project_key, issue_key, artifact_id, type, payload) is the
--   session an event is the session's own event of, as user_agent_state.updated is: for an event of
--   no owner column, the session its payload names (target session:<id>, else session_id), for every
--   kind but message.*, whose subject is its message's, and the kinds whose subject is the
--   deployment or a document. dispatch_document_reference_of_event, with the same arguments, is the
--   document a references.published event of no owner column names in its payload. Each reads no
--   row, so it is immutable and runs as its caller; they are the one place each payload rule is
--   written, for the key, the lock, the re-keys (20261219003940, 20261219003942), the indexes
--   (20261219003944, 20261219003945) and the key census.
--
-- Each other function runs as its owner (security definer) with search_path pinned to pg_catalog,
-- public, pg_temp, pg_temp last so a caller's temporary object is never found before a real one
-- (plan ledger H101), so it reads the true rows past every policy, and revokes EXECUTE from PUBLIC
-- and grants it to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). None casts a payload value it has not matched
-- first, so no payload can fail an insert.
--
-- This makes functions. Making one takes no table lock, and nothing calls one until the key
-- migrations after this one create their triggers. Rollback is an image rollback; the functions
-- stay with the columns they fill.

create function public.dispatch_child_issue_of_event(event_type text, event_payload jsonb) returns text
language sql immutable parallel safe
as $$
  select case when event_type in ('child.added', 'child.status', 'child.removed')
    then event_payload ->> 'child_key' end
$$;

create function public.dispatch_session_subject_of_event(event_project_key text, event_issue_key text, event_artifact_id uuid,
	event_type text, event_payload jsonb) returns text
language sql immutable parallel safe
as $$
  select case
    when num_nonnulls(event_project_key, event_issue_key, event_artifact_id) > 0
      or event_type like 'message.%'
      or event_type in ('priority.updated', 'access_group.changed', 'github_repository.invalidated', 'references.published')
      then null
    when event_payload ->> 'target' like 'session:_%' then substr(event_payload ->> 'target', 9)
    else nullif(event_payload ->> 'session_id', '')
  end
$$;

create function public.dispatch_document_reference_of_event(event_project_key text, event_issue_key text, event_artifact_id uuid,
	event_type text, event_payload jsonb) returns uuid
language sql immutable parallel safe
as $$
  select case
    when num_nonnulls(event_project_key, event_issue_key, event_artifact_id) = 0 and event_type = 'references.published'
      and event_payload ->> 'artifact_id' ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
      then (event_payload ->> 'artifact_id')::uuid
  end
$$;

create function public.dispatch_subject_of_message(message_issue_key text, message_author jsonb, message_target text,
	message_in_reply_to uuid, out project_key text, out owner text, out parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  root_author jsonb := message_author;
  root_target text := message_target;
  parent uuid := message_in_reply_to;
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
  -- in_reply_to is set once at insert and names an older message, so the walk to the root ends,
  -- as main's own thread walk relies on (api.messageThreadCTE).
  while parent is not null loop
    select m.author, m.target, m.in_reply_to into found_author, found_target, found_parent
    from public.messages m where m.id = parent;
    exit when not found;
    root_author := found_author;
    root_target := found_target;
    parent := found_parent;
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
    select distinct party from unnest(array[author_party, 'session:' || target_session]) party
    where party is not null order by party);
end $$;
revoke execute on function public.dispatch_subject_of_message(text, jsonb, text, uuid) from public;
grant execute on function public.dispatch_subject_of_message(text, jsonb, text, uuid) to dispatch_app;

create function public.dispatch_subject_of_event(event_project_key text, event_issue_key text, event_artifact_id uuid,
	event_type text, event_payload jsonb, out subject_project text, out subject_owner text, out subject_parties text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  uuid_form constant text := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
  named_document uuid;
  named_message text;
  named_session text;
begin
  if event_type in ('child.added', 'child.status', 'child.removed') then
    subject_project := coalesce(
      (select i.project_key from public.issues i where i.key = event_payload ->> 'child_key'),
      (select p.key from public.projects p where p.key = substring(event_payload ->> 'child_key' from '^(.*)-[^-]*$')));
    if subject_project is not null then
      return;
    end if;
  end if;
  if event_project_key is not null then
    subject_project := event_project_key;
    return;
  end if;
  if event_issue_key is not null then
    subject_project := (select i.project_key from public.issues i where i.key = event_issue_key);
    return;
  end if;
  if event_artifact_id is not null then
    select a.subject_project, a.owner, a.parties into subject_project, subject_owner, subject_parties
    from public.artifacts a where a.id = event_artifact_id;
    if found and subject_project is null and subject_owner is null then
      select k.project_key, k.owner, k.parties into subject_project, subject_owner, subject_parties
      from public.artifacts a cross join lateral public.dispatch_document_owner(a.project_key, a.session_id, a.parties) k
      where a.id = event_artifact_id;
    end if;
    return;
  end if;
  if event_type in ('priority.updated', 'access_group.changed', 'github_repository.invalidated') then
    subject_owner := 'deployment';
    subject_parties := '{}';
    return;
  end if;
  named_message := coalesce(event_payload ->> 'message_id', event_payload ->> 'id');
  named_document := public.dispatch_document_reference_of_event(null, null, null, event_type, event_payload);
  if named_document is not null then
    select s.subject_project, s.subject_owner, s.subject_parties into subject_project, subject_owner, subject_parties
    from public.dispatch_subject_of_event(null, null, named_document, null, null) s;
  elsif event_type like 'message.%' and named_message ~* uuid_form then
    select s.project_key, s.owner, s.parties into subject_project, subject_owner, subject_parties
    from public.messages m
    cross join lateral public.dispatch_subject_of_message(m.issue_key, m.author, m.target, m.in_reply_to) s
    where m.id = named_message::uuid;
  end if;
  -- A message.* event whose message row is not found takes the session its payload names: the
  -- narrower audience, as the rule before this one gave such an event (the target session's
  -- content visibility), where the deployment would open it to every full member. No release
  -- deletes a message, and a message's events follow its own re-key (slice 6k). A
  -- references.published event of a document that is gone names no session, so it falls to the
  -- deployment below.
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

create function public.dispatch_lock_event_session(event_project_key text, event_issue_key text, event_artifact_id uuid,
	event_type text, event_payload jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  document uuid;
  session text;
begin
  document := coalesce(event_artifact_id,
    public.dispatch_document_reference_of_event(event_project_key, event_issue_key, event_artifact_id, event_type, event_payload));
  if document is not null then
    perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = document;
  else
    session := public.dispatch_session_subject_of_event(event_project_key, event_issue_key, event_artifact_id, event_type,
      event_payload);
    if session is not null then
      perform public.dispatch_share_session_key(null, session);
    end if;
  end if;
end $$;
revoke execute on function public.dispatch_lock_event_session(text, text, uuid, text, jsonb) from public;
grant execute on function public.dispatch_lock_event_session(text, text, uuid, text, jsonb) to dispatch_app;

create function public.dispatch_keys_of_event() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  issue_project text;
  child_key text := public.dispatch_child_issue_of_event(new.type, new.payload);
begin
  perform public.dispatch_lock_event_session(new.project_key, new.issue_key, new.artifact_id, new.type, new.payload);
  if child_key is not null then
    select max(i.project_key) filter (where i.key = new.issue_key) into issue_project
    from (
      select i.key, i.project_key from public.issues i
      where i.key in (new.issue_key, child_key)
      order by i.key for key share
    ) i;
  elsif new.issue_key is not null then
    select i.project_key into issue_project from public.issues i where i.key = new.issue_key for key share;
  end if;
  if new.artifact_id is not null then
    perform 1 from public.artifacts a where a.id = new.artifact_id for key share;
  end if;
  select s.subject_project, s.subject_owner, s.subject_parties
  into new.subject_project, new.subject_owner, new.subject_parties
  from public.dispatch_subject_of_event(coalesce(new.project_key, issue_project), new.issue_key, new.artifact_id, new.type,
    new.payload) s;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_event() from public;
grant execute on function public.dispatch_keys_of_event() to dispatch_app;

create function public.dispatch_keys_from_event() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  event_project text;
  event_owner text;
  event_parties text[];
  event_is_direct_message boolean;
begin
  perform public.dispatch_lock_event_session(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload)
  from public.events e where e.id = new.event_id;
  perform 1 from public.events e join public.issues i
    on i.key in (e.issue_key, public.dispatch_child_issue_of_event(e.type, e.payload))
  where e.id = new.event_id
  order by i.key for key share of i;
  perform 1 from public.events e join public.artifacts a on a.id = e.artifact_id
  where e.id = new.event_id
  for key share of a;
  select e.subject_project, e.subject_owner, e.subject_parties,
    e.type like 'message.%' and num_nonnulls(e.project_key, e.issue_key, e.artifact_id) = 0
  into event_project, event_owner, event_parties, event_is_direct_message
  from public.events e where e.id = new.event_id;
  -- A direct message's copy can be written before the event's first fill. Lock its unfilled
  -- event so the later copy fill sees it, or read the stored subject if the event fill won.
  if event_is_direct_message and event_project is null and event_owner is null then
    select e.subject_project, e.subject_owner, e.subject_parties into event_project, event_owner, event_parties
    from public.events e where e.id = new.event_id for share;
  end if;
  if found and event_project is null and event_owner is null then
    select s.subject_project, s.subject_owner, s.subject_parties into event_project, event_owner, event_parties
    from public.events e
    cross join lateral public.dispatch_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) s
    where e.id = new.event_id;
  end if;
  new.project_key := event_project;
  if tg_nargs > 0 and tg_argv[0] = 'owner' then
    new.owner := event_owner;
    new.parties := event_parties;
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_event() from public;
grant execute on function public.dispatch_keys_from_event() to dispatch_app;
