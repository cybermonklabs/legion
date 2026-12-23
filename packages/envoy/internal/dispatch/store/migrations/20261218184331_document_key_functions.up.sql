-- 20261218184331_document_key_functions.up.sql — the functions that compute a document's key, and
-- the key of each row a document owns, from the document's own columns.
--
-- A document's key is its subject_project, or, where it has no project, its owner and parties.
-- artifacts.project_key stays main's column: it builds the document's address (artifacts_ref_key,
-- 0071_agent_artifacts), so a conversation file, which artifacts_one_owner holds to a null
-- project_key, keeps its agent/<session>/<slug> address and no reader of project_key lists it as a
-- project's.
--
-- - dispatch_document_owner(project_key, session_id, parties) derives the project and owner
--   from the document's original ownership columns. The session lookup returns only its placement
--   or its session party, never a person tie. Once placed, a conversation file drops its own
--   session fallback and keeps all other stored parties, even though its project controls access.
--   A placed file with no remaining parties stores NULL. Both ownership columns null
--   means the document is gone: artifacts_one_owner gives every stored document a project or
--   session. A gone document's key is deployment with no parties. Only the five tables with no
--   foreign key to artifacts can hold a row of a gone document: one a later transaction writes
--   (a bump that folds a removed document's revisions, a racing index) or one stored before the key
--   migrations that the fill reaches. A removed document's revisions stay by design
--   (20261203165018: a key's revision is the sum of its rows' weights, and a key deleted and taken
--   again keeps rising from where it stood). It is the one place these rules are written:
--   every key trigger below, store.FillKeys' fills and censuses of the document tables call it.
-- - dispatch_share_session_key(project_key, session_id) takes, for a conversation file (no
--   project_key, a session_id), the advisory lock on its session shared
--   (pg_advisory_xact_lock_shared on hashtext('dispatch-session-key') and the session's hashtext),
--   which a placement takes exclusive (dispatch_lock_session_key, 20261219002211). Each key
--   trigger below calls it before reading the session's placement, so it reads the placement it
--   waited on, and a placement that waited on the insert re-keys the committed row
--   (dispatch_rekey_session_documents). Without it, a file or a
--   row of one written while its session is placed into a private project could commit the key
--   session:<id>, which every full member reads. Shared locks wait on no other shared lock. The
--   two triggers that lock the document's row (`for key share`) take the session-key lock first,
--   from an unlocked read of the row (a conversation file's session_id never changes, and it never
--   gains a project_key), so the session-key lock always comes before any lock on the file, the
--   order a placement takes them in (its exclusive lock, then its re-key's update of the file):
--   taken the other way, a placement that took the exclusive lock between the two would wait on
--   the row while the writer waited on the lock. The owner_lock read phase also takes the
--   session key before the write phase can take the file's row. The event append takes no
--   session key: a conversation file owns no events (api's artifactTarget.ownsEvents), and an
--   append to one fails at the scan of the file's null project_key, before it writes any row under
--   the file, so no key trigger takes the session's key while the append holds the file's row.
-- - dispatch_try_share_session_key(project_key, session_id) tries the same lock without waiting
--   and answers whether the transaction holds it, true for a document that is no conversation
--   file: owner_lock in try mode leaves out a file whose session a placement holds.
-- - dispatch_keys_of_artifact() sets the key from the file's own columns.
-- - dispatch_keys_from_artifact() takes the parent's parties as its source evidence and derives
--   placement from the parent's original project_key and session_id, read through artifact_id.
--   A read that finds no document leaves both ownership columns null. It reads the document
--   `for key share`, as a foreign key's check does, so a first insert and a move of the document's
--   issue serialize: the move's cascade writes the document's subject_project, a column of the
--   unique index artifacts_id_subject_project (20261218184403), so it takes the document's FOR
--   UPDATE lock, and an insert after the move reads the new project while a move after an
--   uncommitted insert waits for it, after which artifacts_rekey_children sees the row. It does
--   not need the parent's derived project or owner to have been filled.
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
--   reads the target it takes the target's locks (dispatch_share_item_targets), so it reads the
--   target after any write of the item, or placement of its session, that it waited on, and such
--   a write that waited on the reference re-reads it. They come after the citing document's row
--   lock: neither a re-read nor a placement of another session takes that row, and the citing
--   document's own session it locked first.
-- - dispatch_share_item_targets(kinds, ids) takes, for each distinct name among the items of the
--   list and in name order, its name lock shared through slice 2k's dispatch_share_item_name
--   (20261217062945; dispatch_item_name is the one name a citation and the write of the item both
--   lock, plan ledger H96), then the session-key lock shared on each conversation file the items
--   resolve through (2k's dispatch_share_item_session_keys), and answers true. The block index's
--   delete of the references a version dropped takes
--   it on every target the version names before it deletes a row (store.DeleteDroppedBlockRefs),
--   so an item's write that re-reads a dropped row cannot wait on that row while the version's
--   insert waits on the write's lock; and the fill's one-time pass over write_suggestions takes it
--   on each row's target and source before it reads them (dispatch_reread_write_suggestions,
--   20261219002220).
-- - dispatch_lock_item_names(kinds, ids) takes the name of each item of the list exclusive,
--   through the same dispatch_item_name, each name once and in order. An issue's insert, a
--   document's insert, rename and removal, and a project's insert take it on what they wrote
--   before they re-read its citations (20261218184401, 20261219002210, 20261219002218), so a
--   citation and the write of its target commit in one order: the citation first, and the
--   write's re-read sees it; or the write first, and the citation reads the target after it.
--
-- Each runs as its owner (security definer), so a key is read from the parent's true row and not
-- from what the writer's policy shows, with search_path pinned to pg_catalog, public, pg_temp:
-- pg_temp last, so no temporary object of the caller's is found first and run with the owner's
-- rights (plan ledger H101). Each revokes EXECUTE from PUBLIC, which the read login is part of, and
-- grants it to dispatch_app (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). A trigger's
-- function is not checked for EXECUTE when it fires, so every writer's insert runs it.
--
-- This makes functions. Making one takes no table lock, and nothing calls one until the key
-- migrations after this one create their triggers. Rollback is an image rollback; the functions
-- stay with the columns they fill.

create function public.dispatch_document_owner(document_project text, document_session text, document_parties text[] default null,
  out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select $1, null::text, $3 where $1 is not null
  union all
  select s.project_key, s.owner,
    case
      when $3 is null then s.parties
      when s.project_key is not null then nullif(array_remove($3, 'session:' || $2), '{}'::text[])
      when s.owner = any($3) then $3
      else s.parties || $3
    end
  from public.dispatch_session_owner($2) s where $1 is null and $2 is not null
  union all
  select null::text, 'deployment', '{}'::text[] where $1 is null and $2 is null
$$;
revoke execute on function public.dispatch_document_owner(text, text, text[]) from public;
grant execute on function public.dispatch_document_owner(text, text, text[]) to dispatch_app;

create function public.dispatch_share_session_key(document_project text, document_session text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if document_project is null and document_session is not null then
    perform pg_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext(document_session));
  end if;
end $$;
revoke execute on function public.dispatch_share_session_key(text, text) from public;
grant execute on function public.dispatch_share_session_key(text, text) to dispatch_app;

create function public.dispatch_try_share_session_key(document_project text, document_session text) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if document_project is null and document_session is not null then
    return pg_try_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext(document_session));
  end if;
  return true;
end $$;
revoke execute on function public.dispatch_try_share_session_key(text, text) from public;
grant execute on function public.dispatch_try_share_session_key(text, text) to dispatch_app;

create function public.dispatch_share_item_targets(item_kinds text[], item_ids text[]) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  item record;
begin
  for item in
    select distinct on (n.name_of) i.kind, i.id
    from unnest(item_kinds, item_ids) as i(kind, id)
    cross join lateral (select public.dispatch_item_name(i.kind, i.id) as name_of) n
    where n.name_of is not null
    order by n.name_of
  loop
    perform public.dispatch_share_item_name(item.kind, item.id);
  end loop;
  perform public.dispatch_share_item_session_keys(item_kinds, item_ids);
  return true;
end $$;
revoke execute on function public.dispatch_share_item_targets(text[], text[]) from public;
grant execute on function public.dispatch_share_item_targets(text[], text[]) to dispatch_app;

create function public.dispatch_lock_item_names(item_kinds text[], item_ids text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  item_name text;
begin
  for item_name in
    select distinct n.name_of
    from unnest(item_kinds, item_ids) as i(kind, id)
    cross join lateral (select public.dispatch_item_name(i.kind, i.id) as name_of) n
    where n.name_of is not null
    order by n.name_of
  loop
    perform pg_advisory_xact_lock(hashtext('dispatch-item-name'), hashtext(item_name));
  end loop;
end $$;
revoke execute on function public.dispatch_lock_item_names(text[], text[]) from public;
grant execute on function public.dispatch_lock_item_names(text[], text[]) to dispatch_app;

create function public.dispatch_keys_of_artifact() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_share_session_key(new.project_key, new.session_id);
  select k.project_key, k.owner, k.parties into new.subject_project, new.owner, new.parties
  from public.dispatch_document_owner(new.project_key, new.session_id, new.parties) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_artifact() from public;
grant execute on function public.dispatch_keys_of_artifact() to dispatch_app;

create function public.dispatch_keys_from_artifact() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  document_project text;
  document_session text;
  document_parties text[];
begin
  perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = new.artifact_id;
  select a.project_key, a.session_id, a.parties into document_project, document_session, document_parties
  from public.artifacts a where a.id = new.artifact_id
  for key share;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_document_owner(document_project, document_session, document_parties) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_artifact() from public;
grant execute on function public.dispatch_keys_from_artifact() to dispatch_app;

create function public.dispatch_keys_from_artifact_unlocked() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  document_project text;
  document_session text;
  document_parties text[];
begin
  select a.project_key, a.session_id, a.parties into document_project, document_session, document_parties
  from public.artifacts a where a.id = new.artifact_id;
  if document_project is null and document_session is not null then
    perform public.dispatch_share_session_key(document_project, document_session);
    select a.parties into document_parties from public.artifacts a where a.id = new.artifact_id;
  end if;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_document_owner(document_project, document_session, document_parties) k;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_artifact_unlocked() from public;
grant execute on function public.dispatch_keys_from_artifact_unlocked() to dispatch_app;

create function public.dispatch_keys_of_block_ref() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  document_project text;
  document_session text;
  document_parties text[];
begin
  perform public.dispatch_share_session_key(a.project_key, a.session_id) from public.artifacts a where a.id = new.artifact_id;
  select a.project_key, a.session_id, a.parties into document_project, document_session, document_parties
  from public.artifacts a where a.id = new.artifact_id
  for key share;
  select k.project_key, k.owner, k.parties into new.project_key, new.owner, new.parties
  from public.dispatch_document_owner(document_project, document_session, document_parties) k;
  perform public.dispatch_share_item_targets(array[new.to_kind], array[new.to_id]);
  new.target_project_key := public.dispatch_project_of_item(new.to_kind, new.to_id);
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_block_ref() from public;
grant execute on function public.dispatch_keys_of_block_ref() to dispatch_app;
