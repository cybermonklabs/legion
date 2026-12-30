-- A project's partition of meaning_vectors holds only copies every reader of that project may
-- read: a copy leaves its partition with its owner, deleted in the hiding write's own transaction,
-- not by a later repair. The hiding writes are a post's soft delete (comments.deleted_at,
-- messages.deleted_at), a hard delete of an issue, an artifact, a comment, a message or an ask,
-- and a document's deleted mark (artifact_deletions, written by a release before this one's hard
-- delete). No route moves an item between projects, and no searchable kind takes a node reserved
-- for its author (refs' registry: only interaction, lens, lens_block, risk and constraint can hold
-- one), so those writes are every write that takes a copy from a reader of its partition. The
-- owner repair queue stays for what hides nothing: a re-embed, an undelete, a document's cleared
-- mark, and a move a route might add, which meaning_vectors_owner_changed still queues.
--
-- The delete leaves each deleted copy's entry dead in the partition's graph until a vacuum's index
-- pass or a rebuild removes it: an owner of N copies leaves exactly N dead entries. That
-- is the delete of a row every reader of the partition could read until then, the same entries a
-- twin that deleted the row at the same step holds, so it changes no reader's results by what
-- they may not read.
--
-- Each hiding trigger is a constraint trigger, deferred to the writer's commit, so the delete is
-- the transaction's last write to the owner's copies: by then a soft delete has also deleted the
-- post's windows (refs.TombstoneItem), whose own trigger deleted their copies after the rows'
-- locks, the order the embed worker takes them in (an embeddings row, then its copy). Run inside
-- the soft delete's UPDATE instead, the delete took a copy's lock before the windows' and could
-- deadlock with a worker writing one of the post's vectors. At the commit the trigger takes the
-- owner's advisory key exclusively, the key the sync and the fill hold in shared and exclusive
-- mode, so a sync already in flight commits its copy first and the delete removes it, and a sync
-- after it waits for the commit and then finds the owner hidden. It deletes through the owner
-- index (meaning_vectors_owner_idx (kind, owner_id)) in the partition of the project the owner
-- had, under a custom plan that prunes to that partition alone; an owner whose issue or document
-- went first in the same transaction is deleted from every partition by the same index.
set local lock_timeout = '500ms';

-- A document marked deleted (artifact_deletions) is no owner, so no sync, fill or repair copies it.
-- Nor is a comment that Dispatch's status rule wrote (author parent-status-rule): it names issues of
-- other projects, which a reader of its own project may not read and is not shown, and its vector is
-- made from the whole text, so a copy would let those words choose what that reader's walk finds.
create or replace function public.meaning_vectors_owner(p_kind text, p_id text)
returns table (owner_id text, project_key text, author_kind text)
language sql stable as $$
  with owner as (
    select split_part(p_id, '#', 1) as key,
           case when split_part(split_part(p_id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then split_part(split_part(p_id, '#', 1), '/', 2)::uuid end as item_id,
           case when split_part(p_id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then split_part(p_id, '#', 1)::uuid end as artifact_id
  )
  select i.key, i.project_key, i.created_by ->> 'kind'
    from public.issues i where p_kind = 'issue' and i.key = p_id
  union all
  select a.id::text, a.project_key, a.created_by ->> 'kind'
    from owner o join public.artifacts a on a.id = o.artifact_id
   where p_kind = 'document_block' and a.kind = 'doc' and a.project_key is not null
     and not exists (select 1 from public.artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
  union all
  select c.id::text, coalesce(i.project_key, a.project_key), c.author ->> 'kind'
    from owner o join public.comments c on c.id = o.item_id
    left join public.issues i on i.key = c.issue_key
    left join public.artifacts a on a.id = c.artifact_id
   where p_kind = 'comment_block' and o.key = 'comment/' || c.id::text
     and coalesce(i.project_key, a.project_key) is not null and c.deleted_at is null
     and (c.author ->> 'kind' = 'system' and c.author ->> 'id' = 'parent-status-rule') is not true
  union all
  select m.id::text, i.project_key, m.author ->> 'kind'
    from owner o join public.messages m on m.id = o.item_id
    join public.issues i on i.key = m.issue_key
   where p_kind = 'message_block' and o.key = 'message/' || m.id::text and m.deleted_at is null
  union all
  select k.id::text, coalesce(i.project_key, a.project_key), k.author ->> 'kind'
    from owner o join public.asks k on k.id = o.item_id
    left join public.issues i on i.key = k.issue_key
    left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where p_kind = 'ask_part' and o.key = 'ask/' || k.id::text
     and coalesce(i.project_key, a.project_key) is not null
$$;


-- meaning_vectors_delete_copies deletes the copies of kind p_kind of the owners p_owners (their
-- owner_id) after taking each owner's advisory key exclusively, the key meaning_vectors_sync holds
-- shared and the fill tries exclusively: in the partition of p_project where it is named, and in
-- every partition where it is null. Each delete reads the owner index (meaning_vectors_owner_idx,
-- (kind, owner_id)); its plan is custom, so a named project's delete prunes to its partition at
-- plan time and locks no other. p_owner_keys are the owners' window keys as the advisory key names
-- them (split_part(window id, '#', 1): an issue's key, a document's id, comment/<id>,
-- message/<id>, ask/<id>), in the order of p_owners.
create function public.meaning_vectors_delete_copies(p_project text, p_kind text, p_owners text[], p_owner_keys text[])
returns void
language plpgsql set plan_cache_mode = force_custom_plan as $$
begin
  if coalesce(cardinality(p_owners), 0) = 0 then
    return;
  end if;
  perform pg_advisory_xact_lock(hashtextextended('meaning_vectors:' || p_kind || '/' || k.key, 0))
     from unnest(p_owner_keys) as k(key) order by k.key;
  if p_project is null then
    delete from public.meaning_vectors where kind = p_kind and owner_id = any(p_owners);
  else
    delete from public.meaning_vectors where project_key = p_project and kind = p_kind and owner_id = any(p_owners);
  end if;
end;
$$;


-- meaning_vectors_owner_hidden deletes, at the hiding write's commit, the copies of the owner it
-- hid: an issue's own (its comments, messages and asks go before it, each by its own row's
-- trigger, since their keys refer to it), a document's own, and a post's own. It deletes from the
-- partition of the project the owner had, read as the trigger runs, and from every partition where
-- that project can no longer be read: a post whose issue or document went first in the same
-- transaction. An owner of no project, a post on an agent conversation's file or a direct message,
-- has no copy, and nothing is deleted.
--
-- It runs as its owner, as the document mark's two functions below do. With the writer's rights it
-- would miss each copy, issue or document that a row policy hides from the writer, and no error would
-- say so.
create function public.meaning_vectors_owner_hidden() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_project text;
  v_found boolean;
begin
  case tg_table_name
    when 'issues' then
      if old.project_key is not null then
        perform public.meaning_vectors_delete_copies(old.project_key, 'issue', array[old.key], array[old.key]);
      end if;
    when 'artifacts' then
      if old.kind = 'doc' and old.project_key is not null then
        perform public.meaning_vectors_delete_copies(old.project_key, 'document_block', array[old.id::text], array[old.id::text]);
      end if;
    when 'comments' then
      select coalesce(i.project_key, a.project_key), i.key is not null or a.id is not null into v_project, v_found
        from (select) s left join public.issues i on i.key = old.issue_key left join public.artifacts a on a.id = old.artifact_id;
      if v_project is not null or not v_found then
        perform public.meaning_vectors_delete_copies(v_project, 'comment_block', array[old.id::text], array['comment/' || old.id::text]);
      end if;
    when 'messages' then
      select i.project_key, old.issue_key is null or i.key is not null into v_project, v_found
        from (select) s left join public.issues i on i.key = old.issue_key;
      if v_project is not null or not v_found then
        perform public.meaning_vectors_delete_copies(v_project, 'message_block', array[old.id::text], array['message/' || old.id::text]);
      end if;
    when 'asks' then
      select coalesce(i.project_key, a.project_key), i.key is not null or a.id is not null into v_project, v_found
        from (select) s left join public.issues i on i.key = old.issue_key
        left join public.artifacts a on a.id = coalesce(old.artifact_id, old.block_artifact_id);
      if v_project is not null or not v_found then
        perform public.meaning_vectors_delete_copies(v_project, 'ask_part', array[old.id::text], array['ask/' || old.id::text]);
      end if;
  end case;
  return null;
end;
$$;
revoke all on function public.meaning_vectors_owner_hidden() from public;

-- The hiding writes' triggers - each hard delete, and a post's soft delete - are created in the six
-- migrations after this one, one existing table each (20261222230002 to 20261222230007), so that
-- no migration holds SHARE ROW EXCLUSIVE on one owner table while it waits for another, and a
-- write waits behind a migration for at most its lock_timeout
-- (TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders). A hide that commits after
-- this migration and before its table's trigger deletes no copy here; the repair that
-- meaning_vectors_owner_changed still queues for it until migration 20261222230008 deletes its
-- copies.


-- A document's deleted mark makes it no owner (meaning_vectors_owner): the mark deletes its copies
-- at its commit, as a hard delete does; the mark's clear queues the repair that copies its windows
-- again.
create function public.meaning_vectors_document_marked() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.meaning_vectors_delete_copies(a.project_key, 'document_block', array[a.id::text], array[a.id::text])
     from public.artifacts a where a.id = new.artifact_id and a.kind = 'doc';
  return null;
end;
$$;
revoke all on function public.meaning_vectors_document_marked() from public;
create function public.meaning_vectors_document_unmarked() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if not exists (select 1 from public.artifact_deletions d where d.artifact_id = old.artifact_id and d.deleted_at is not null) then
    perform public.meaning_vectors_queue_owner_if_source('document_block', old.artifact_id::text);
  end if;
  return null;
end;
$$;
revoke all on function public.meaning_vectors_document_unmarked() from public;

