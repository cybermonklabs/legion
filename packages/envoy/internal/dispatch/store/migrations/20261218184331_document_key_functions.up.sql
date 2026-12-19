-- 20261218184331_document_key_functions.up.sql — the functions that compute a document's key, and
-- the key of each row a document owns, from the document's own columns.
--
-- A document's key is its subject_project, or, where it has no project, its owner and parties.
-- artifacts.project_key stays main's column: it builds the document's address (artifacts_ref_key,
-- 0071_agent_artifacts), so a conversation file, which artifacts_one_owner holds to a null
-- project_key, keeps its agent/<session>/<slug> address and no reader of project_key lists it as a
-- project's.
--
-- - dispatch_document_owner(project_key, session_id) is a document's key from those two columns of
--   its row: an issue's or a project's document (project_key set) its project_key; a conversation
--   file its session's key (dispatch_session_owner, 20261217062945): the session's project, else
--   owner session:<id> with its parties. Both null means the document is gone, since
--   artifacts_one_owner gives every stored document a project_key or a session_id; then the key is
--   owner deployment with no parties, read by nobody. Only the five tables main gives no foreign key
--   to artifacts can hold a row of a gone document: one a later transaction writes for its id (a
--   bump that folds a removed document's revisions, a racing index) or one stored before the key
--   migrations that the fill reaches. A removed document's revisions stay by design
--   (20261203165018: a key's revision is the sum of its rows' weights, and a key deleted and taken
--   again keeps rising from where it stood). It is the one place these rules are written:
--   every key trigger below, store.FillKeys' fills and censuses of the document tables call it.
-- - dispatch_share_session_key(project_key, session_id) takes, for a conversation file (no
--   project_key, a session_id), the advisory lock on its session shared
--   (pg_advisory_xact_lock_shared on hashtext('dispatch-session-key') and the session's hashtext),
--   which a placement and a tie take exclusive (dispatch_lock_session_key, 20261219002211). Each
--   key trigger below calls it in a statement before the one that reads the session's key, so it
--   reads that key after any placement or tie it waited on, and a placement or tie that waited on
--   the insert re-keys the committed row (dispatch_rekey_session_documents). Without it, a file or a
--   row of one written while its session is placed into a private project could commit the key
--   session:<id>, which every full member reads. Shared locks wait on no other shared lock. The
--   two triggers that lock the document's row (`for key share`) take the session-key lock first,
--   from an unlocked read of the row (a conversation file's session_id never changes, and it never
--   gains a project_key), so the session-key lock always comes before any lock on the file, the
--   order a placement takes them in (its exclusive lock, then its re-key's update of the file):
--   taken the other way, a placement that took the exclusive lock between the two would wait on
--   the row while the writer waited on the lock. store.lockOwnerRows, which takes a document's row
--   as its owner, calls it before that row too. An event's append (events.lockEventOwner) takes no
--   session key: a conversation file owns no events (api's artifactTarget.ownsEvents), and an
--   append to one fails at the scan of the file's null project_key, before it writes any row under
--   the file, so no key trigger takes the session's key while the append holds the file's row.
-- - dispatch_try_share_session_key(project_key, session_id) tries the same lock without waiting
--   and answers whether the transaction holds it, true for a document that is no conversation
--   file: the owner lock's level that skips (store.ownerRowsArtifactsTry) leaves out a file whose
--   session a placement or tie holds, rather than wait or write under it.
-- - dispatch_keys_of_artifact() sets a document's subject_project, owner and parties from its own
--   project_key and session_id.
-- - dispatch_keys_from_artifact() sets project_key, owner and parties of a row a document owns from
--   that document's project_key and session_id, read through the row's artifact_id, which every
--   document table names so; a read that finds no document leaves both null. It reads the document
--   `for key share`, as a foreign key's check does, so a first insert and a move of the document's
--   issue serialize: the move's cascade writes the document's subject_project, a column of the
--   unique index artifacts_id_subject_project (20261218184403), so it takes the document's FOR
--   UPDATE lock, and an insert after the move reads the new project while a move after an
--   uncommitted insert waits for it, after which artifacts_rekey_children sees the row. It never
--   reads the document's own key columns, so a row written under a document the fill has not
--   reached yet still gets its true key.
-- - dispatch_keys_from_artifact_unlocked() does the same without the lock, for
--   question_document_revisions and question_version_revisions, as
--   dispatch_keys_from_issue_unlocked (20261217062945) does for its tables: main gives those two
--   tables no foreign key to artifacts, so no writer of them locks the document, and a bump writes
--   them during a document's removal before it takes the document's node, where a lock on the
--   document's row breaks the store's lock order (api's
--   TestEveryObjectNodeWriterTakesTheStoreLockOrder). A revision written while its document's
--   issue moves by hand can so keep the old key, which the key census counts.
-- - dispatch_keys_of_block_ref() does what dispatch_keys_from_artifact does, for block_refs, and
--   sets its target_project_key to the project of the item the reference names
--   (dispatch_project_of_item(to_kind, to_id)), null for an item that holds no project. Before it
--   reads the target it takes the target's name lock shared (dispatch_share_item_name), then the
--   session-key lock shared on the conversation file the target resolves through
--   (dispatch_share_item_session_keys), so it reads the target after any write of the item, or
--   placement of its session, that it waited on, and such a write that waited on the reference
--   re-reads it. Both come after the citing document's row lock: neither a re-read nor a placement
--   of another session takes that row, and the citing document's own session it locked first.
-- - dispatch_keys_of_write_suggestion(), slice 2k's (20261217062945), is replaced to take the same
--   two locks for its target, and the session-key lock on the conversation file its source
--   resolves through (the document its ask is on), after 2k's issue locks and before it reads
--   either key.
-- - dispatch_session_of_item(item_kind, item_id) is the session of the conversation file an item
--   resolves through, as dispatch_project_of_item reads its project: a document by id or address,
--   a block of one, an ask or a comment on one with no issue project, or a block of either; null
--   for any other item. dispatch_share_item_session_keys(kinds, ids) takes the session-key lock
--   shared on the sessions of those items, each once and in id order, so two writers that lock two
--   sessions take them in one order.
-- - dispatch_item_name(item_kind, item_id) is the one name a citation and the write of the item
--   it names both lock (plan ledger H96): issue:<key>; document:<address> or document:<id>, as the
--   citation names the document; document:<address> for a block, <address>#<block>; and
--   project:<KEY> for a component, <KEY>/…; null for an item named by an id made with it, which
--   no citation names before it exists. dispatch_share_item_name takes its advisory lock
--   (hashtext('dispatch-item-name') and the name's hashtext) shared, and dispatch_lock_item_names
--   takes each of a list of names exclusive, each once and in order. An issue's insert, a
--   document's insert, rename and removal, and a project's insert take it on what they wrote
--   before they re-read its citations (20261218184401, 20261219002210, 20261219002218), so a
--   citation and the write of its target commit in one order: the citation first, and the
--   write's re-read sees it; or the write first, and the citation reads the target after it.
--
-- Each runs as its owner (security definer), so a key is read from the parent's true row and not
-- from what the writer's policy shows, with search_path pinned to pg_catalog, public. Each revokes
-- EXECUTE from PUBLIC, which the read login is part of, and grants it to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). A trigger's function is not checked for
-- EXECUTE when it fires, so every writer's insert runs it.
--
-- This makes functions. Making one takes no table lock, and nothing calls one until the key
-- migrations after this one create their triggers. Rollback is an image rollback; the functions
-- stay with the columns they fill.

create function public.dispatch_document_owner(document_project text, document_session text,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public
as $$
  select $1, null::text, null::text[] where $1 is not null
  union all
  select s.project_key, s.owner, s.parties from public.dispatch_session_owner($2) s where $1 is null and $2 is not null
  union all
  select null::text, 'deployment', '{}'::text[] where $1 is null and $2 is null
$$;
revoke execute on function public.dispatch_document_owner(text, text) from public;
grant execute on function public.dispatch_document_owner(text, text) to dispatch_app;

create function public.dispatch_share_session_key(document_project text, document_session text) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  if document_project is null and document_session is not null then
    perform pg_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext(document_session));
  end if;
end $$;
revoke execute on function public.dispatch_share_session_key(text, text) from public;
grant execute on function public.dispatch_share_session_key(text, text) to dispatch_app;

create function public.dispatch_try_share_session_key(document_project text, document_session text) returns boolean
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  if document_project is null and document_session is not null then
    return pg_try_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext(document_session));
  end if;
  return true;
end $$;
revoke execute on function public.dispatch_try_share_session_key(text, text) from public;
grant execute on function public.dispatch_try_share_session_key(text, text) to dispatch_app;

create function public.dispatch_session_of_item(item_kind text, item_id text) returns text
language plpgsql stable security definer set search_path = pg_catalog, public
as $$
declare
  item uuid;
begin
  if item_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    item := item_id::uuid;
  end if;
  case item_kind
    when 'document', 'artifact' then
      if item is not null then
        return (select a.session_id from public.artifacts a where a.id = item and a.project_key is null);
      end if;
      return (select a.session_id from public.artifacts a where a.ref_key = item_id and a.project_key is null);
    when 'ask' then
      return (select public.dispatch_session_of_item('document', k.artifact_id::text)
        from public.asks k left join public.issues i on i.key = k.issue_key
        where k.id = item and i.project_key is null);
    when 'comment' then
      return (select public.dispatch_session_of_item('document', c.artifact_id::text)
        from public.comments c left join public.issues i on i.key = c.issue_key
        where c.id = item and i.project_key is null);
    when 'block', 'document_block' then
      return public.dispatch_session_of_item('document', split_part(item_id, '#', 1));
    when 'comment_block' then
      return public.dispatch_session_of_item('comment', split_part(item_id, '#', 1));
    when 'ask_block', 'ask_part' then
      return public.dispatch_session_of_item('ask', split_part(item_id, '#', 1));
    else
      return null;
  end case;
end $$;
revoke execute on function public.dispatch_session_of_item(text, text) from public;
grant execute on function public.dispatch_session_of_item(text, text) to dispatch_app;

create function public.dispatch_share_item_session_keys(item_kinds text[], item_ids text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  locked_session text;
begin
  for locked_session in
    select distinct s.session_id
    from unnest(item_kinds, item_ids) as i(kind, id)
    cross join lateral (select public.dispatch_session_of_item(i.kind, i.id) as session_id) s
    where s.session_id is not null
    order by s.session_id
  loop
    perform pg_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext(locked_session));
  end loop;
end $$;
revoke execute on function public.dispatch_share_item_session_keys(text[], text[]) from public;
grant execute on function public.dispatch_share_item_session_keys(text[], text[]) to dispatch_app;

create function public.dispatch_item_name(item_kind text, item_id text) returns text
language sql immutable security definer set search_path = pg_catalog, public
as $$
  select case
    when $1 = 'issue' then 'issue:' || $2
    when $1 in ('document', 'artifact') then 'document:' ||
      case when $2 ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then $2::uuid::text else $2 end
    when $1 in ('block', 'document_block') then 'document:' || split_part($2, '#', 1)
    when $1 = 'component' then 'project:' || split_part($2, '/', 1)
  end
$$;
revoke execute on function public.dispatch_item_name(text, text) from public;
grant execute on function public.dispatch_item_name(text, text) to dispatch_app;

create function public.dispatch_share_item_name(item_kind text, item_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  item_name text := public.dispatch_item_name(item_kind, item_id);
begin
  if item_name is not null then
    perform pg_advisory_xact_lock_shared(hashtext('dispatch-item-name'), hashtext(item_name));
  end if;
end $$;
revoke execute on function public.dispatch_share_item_name(text, text) from public;
grant execute on function public.dispatch_share_item_name(text, text) to dispatch_app;

create function public.dispatch_lock_item_names(item_names text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  item_name text;
begin
  for item_name in select distinct n.listed from unnest(item_names) as n(listed) where n.listed is not null order by n.listed loop
    perform pg_advisory_xact_lock(hashtext('dispatch-item-name'), hashtext(item_name));
  end loop;
end $$;
revoke execute on function public.dispatch_lock_item_names(text[]) from public;
grant execute on function public.dispatch_lock_item_names(text[]) to dispatch_app;

create function public.dispatch_keys_of_artifact() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  perform public.dispatch_share_session_key(new.project_key, new.session_id);
  select k.project_key, k.owner, k.parties into new.subject_project, new.owner, new.parties
  from public.dispatch_document_owner(new.project_key, new.session_id) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_artifact() from public;
grant execute on function public.dispatch_keys_of_artifact() to dispatch_app;

create function public.dispatch_keys_from_artifact() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  document_project text;
  document_session text;
begin
  perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = new.artifact_id;
  select a.project_key, a.session_id into document_project, document_session
  from public.artifacts a where a.id = new.artifact_id
  for key share;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_document_owner(document_project, document_session) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_artifact() from public;
grant execute on function public.dispatch_keys_from_artifact() to dispatch_app;

create function public.dispatch_keys_from_artifact_unlocked() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  document_project text;
  document_session text;
begin
  select a.project_key, a.session_id into document_project, document_session
  from public.artifacts a where a.id = new.artifact_id;
  perform public.dispatch_share_session_key(document_project, document_session);
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_document_owner(document_project, document_session) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_artifact_unlocked() from public;
grant execute on function public.dispatch_keys_from_artifact_unlocked() to dispatch_app;

create function public.dispatch_keys_of_block_ref() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  document_project text;
  document_session text;
begin
  perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = new.artifact_id;
  select a.project_key, a.session_id into document_project, document_session
  from public.artifacts a where a.id = new.artifact_id
  for key share;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_document_owner(document_project, document_session) k;
  perform public.dispatch_share_item_name(new.to_kind, new.to_id);
  perform public.dispatch_share_item_session_keys(array[new.to_kind], array[new.to_id]);
  new.target_project_key := public.dispatch_project_of_item(new.to_kind, new.to_id);
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_block_ref() from public;
grant execute on function public.dispatch_keys_of_block_ref() to dispatch_app;

create or replace function public.dispatch_keys_of_write_suggestion() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  perform 1 from public.issues i
  where i.key in (new.source_issue_key, new.suggested_issue_key,
      (select k.issue_key from public.asks k where k.id = new.source_ask_id),
      case when new.suggested_kind = 'issue' then new.suggested_id end)
  order by i.key
  for key share;
  perform public.dispatch_share_item_name(new.suggested_kind, new.suggested_id);
  perform public.dispatch_share_item_session_keys(array['document', 'ask', new.suggested_kind],
    array[new.source_artifact_id::text, new.source_ask_id::text, new.suggested_id]);
  new.project_key := public.dispatch_project_of_suggestion_source(
    new.source_issue_key, new.source_artifact_id, new.source_ask_id);
  new.target_project_key := public.dispatch_project_of_item(new.suggested_kind, new.suggested_id);
  return new;
end $$;
