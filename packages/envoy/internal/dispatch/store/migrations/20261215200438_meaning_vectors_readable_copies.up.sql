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
-- The delete leaves each deleted copy's entry dead in the partition's graph until the index
-- upkeep (INFRA-8789) next rebuilds it: an owner of N copies leaves exactly N dead entries. That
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

-- order_at is a repair's place in the queue once a batch has left windows to copy
-- (store.RepairMeaningVectorOwners), where seen_at stays its first observation.
alter table public.meaning_vectors_owner_repairs add column order_at timestamptz;

-- A document marked deleted (artifact_deletions) is no owner, so no sync, fill or repair copies it.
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

-- meaning_vectors_want_rebuild records, inside the calling transaction, a want of a rebuild of the
-- graph of p_project's partition, as store.WantIndexUpkeep does: one row of index_upkeep_wants
-- under the transaction's id and start, which a second want in the transaction leaves as it is,
-- and nothing where the index upkeep (INFRA-8789) does not hold the partition: index_upkeep_tables
-- has no row of it, or it has no valid HNSW index. The want carries the hiding transaction's id, so
-- the upkeep serves it only with a rebuild whose snapshot is past the hide, and a hide that rolls
-- back takes its want with it. store.TestAHideOfTCopiesAsksTheUpkeepForARebuild holds it beside
-- store.WantIndexUpkeep on the same partitions.
create function public.meaning_vectors_want_rebuild(p_project text) returns boolean
language plpgsql as $$
declare
  v_table text := 'public.' || public.meaning_vectors_partition_name(p_project);
begin
  if not exists (select 1 from public.index_upkeep_tables where table_name = v_table)
     or not exists (select 1 from pg_index i
                      join pg_class x on x.oid = i.indexrelid
                      join pg_am am on am.oid = x.relam
                     where i.indrelid = to_regclass(v_table) and am.amname = 'hnsw' and i.indisvalid) then
    return false;
  end if;
  insert into public.index_upkeep_wants (table_name, wanted_xid, wanted_at)
  values (v_table, pg_current_xact_id(), now())
  on conflict (table_name, wanted_xid) do nothing;
  return true;
end;
$$;

-- meaning_vectors_delete_copies deletes the copies of kind p_kind of the owners p_owners (their
-- owner_id) after taking each owner's advisory key exclusively, the key meaning_vectors_sync holds
-- shared and the fill tries exclusively: in the partition of p_project where it is named, and in
-- every partition where it is null. Each delete reads the owner index (meaning_vectors_owner_idx,
-- (kind, owner_id)); its plan is custom, so a named project's delete prunes to its partition at
-- plan time and locks no other. p_owner_keys are the owners' window keys as the advisory key names
-- them (split_part(window id, '#', 1): an issue's key, a document's id, comment/<id>,
-- message/<id>, ask/<id>), in the order of p_owners.
--
-- Where it deletes 100 copies or more from one partition (store.MeaningVectorRebuildCopies), it
-- asks the index upkeep to rebuild that partition's graph (meaning_vectors_want_rebuild): 100 dead
-- copies of one owner near a query left the walk's recall at 1.000 and 110 collapsed it to one row,
-- on the production-shaped seeded corpus's INFRA windows (2026-12-19, store README "Dead graph
-- entries and recall"). The count is this delete's alone, one hide's.
create function public.meaning_vectors_delete_copies(p_project text, p_kind text, p_owners text[], p_owner_keys text[])
returns void
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  r record;
begin
  if coalesce(cardinality(p_owners), 0) = 0 then
    return;
  end if;
  perform pg_advisory_xact_lock(hashtextextended('meaning_vectors:' || p_kind || '/' || k.key, 0))
     from unnest(p_owner_keys) as k(key) order by k.key;
  if p_project is null then
    for r in with deleted as (
               delete from public.meaning_vectors where kind = p_kind and owner_id = any(p_owners) returning project_key
             ) select project_key, count(*) as copies from deleted group by project_key loop
      if r.copies >= 100 then
        perform public.meaning_vectors_want_rebuild(r.project_key);
      end if;
    end loop;
  else
    for r in with deleted as (
               delete from public.meaning_vectors where project_key = p_project and kind = p_kind and owner_id = any(p_owners) returning project_key
             ) select count(*) as copies from deleted loop
      if r.copies >= 100 then
        perform public.meaning_vectors_want_rebuild(p_project);
      end if;
    end loop;
  end if;
end;
$$;

-- meaning_vectors_embedding_delete_stmt (20261212052520) as it was, and one addition: where a
-- statement's delete of windows removes 100 copies or more from one partition whose owner is no
-- longer of that partition's project - a post's soft delete removes its windows, whose copies go
-- here rather than through meaning_vectors_delete_copies - it asks the index upkeep to rebuild that
-- partition's graph, as meaning_vectors_delete_copies does for a hide's own delete. A delete of a
-- readable owner's windows (an edit that drops blocks) asks for none: its new windows lie beside the
-- dead entries, which do not trap a walk (store README "Dead graph entries and recall").
create or replace function public.meaning_vectors_embedding_delete_stmt() returns trigger
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_owner record;
  v_project text;
  v_hidden bigint;
begin
  if not exists (
    select 1 from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null
  ) then
    return null;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector copies require read committed isolation' using errcode = '25001';
  end if;
  -- One advisory lock per distinct owner, not per row.
  for v_owner in
    select distinct d.kind, split_part(d.id, '#', 1) as owner
      from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null
  loop
    perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || v_owner.kind || '/' || v_owner.owner, 0));
  end loop;
  -- One delete per partition named by an owner's current project or a deleted row's project_key.
  for v_project in
    select o.project_key
      from deleted d
     cross join lateral public.meaning_vectors_owner(d.kind, d.id) o
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null
    union
    select d.project_key
      from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null and d.project_key is not null
  loop
    with gone as (
      delete from public.meaning_vectors v
       using (
         select d.kind, d.id
           from deleted d
           left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
          where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
            and d.embedding is not null
            and (o.project_key = v_project or d.project_key = v_project)
       ) s
       where v.kind = s.kind and v.id = s.id and v.project_key = v_project
      returning v.kind, v.id
    )
    select count(*) into v_hidden
      from gone g
     where not exists (select 1 from public.meaning_vectors_owner(g.kind, g.id) o where o.project_key = v_project);
    if v_hidden >= 100 then
      perform public.meaning_vectors_want_rebuild(v_project);
    end if;
  end loop;
  -- A statement that deletes a source and inserts it again with a vector (a data-modifying CTE)
  -- leaves an embedded row under the deleted (kind, id) when this trigger runs. Queue its owner's
  -- repair, as the per-row sync did; for an ordinary delete the row is gone and nothing is queued.
  insert into public.meaning_vectors_owner_repairs (kind, owner_id)
  select distinct d.kind,
         case when d.kind = 'issue' then d.id else split_part(d.id, '#', 1) end
    from deleted d
   where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
     and d.embedding is not null
     and exists (
       select 1 from public.embeddings e
        where e.kind = d.kind and e.id = d.id
          and e.embedding is not null and e.model is not null
     )
  on conflict do nothing;
  return null;
end;
$$;

-- meaning_vectors_owner_hidden deletes, at the hiding write's commit, the copies of the owner it
-- hid: an issue's own (its comments, messages and asks go before it, each by its own row's
-- trigger, since their keys refer to it), a document's own, and a post's own. It deletes from the
-- partition of the project the owner had, read as the trigger runs, and from every partition where
-- that project can no longer be read: a post whose issue or document went first in the same
-- transaction. An owner of no project, a post on an agent conversation's file, has no copy, and
-- nothing is deleted.
create function public.meaning_vectors_owner_hidden() returns trigger
language plpgsql as $$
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
      v_project := (select i.project_key from public.issues i where i.key = old.issue_key);
      perform public.meaning_vectors_delete_copies(v_project, 'message_block', array[old.id::text], array['message/' || old.id::text]);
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

-- The hiding writes' triggers - each hard delete, and a post's soft delete - are created in the six
-- migrations after this one, one existing table each (20261215200439 to 20261215200444), so that
-- no migration holds SHARE ROW EXCLUSIVE on one owner table while it waits for another, and a
-- write waits behind a migration for at most its lock_timeout
-- (TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders). A hide that commits after
-- this migration and before its table's trigger queues no repair and deletes no copy; migration
-- 20261216122529, after them all, deletes every such copy.

-- meaning_vectors_owner_changed (20261215213326) queues no repair for a hiding write: the write's
-- own trigger deletes the owner's copies at its commit (meaning_vectors_owner_hidden). It is
-- otherwise as it was: an insert queues the owner if it has a source, and a move or an undelete
-- queues the owner's repair, which copies it where it belongs.
create or replace function public.meaning_vectors_owner_changed() returns trigger
language plpgsql as $$
declare
  v_id text;
  v_issue text;
  v_artifact uuid;
  v_kind text;
  v_old_project text;
  v_new_project text;
  r record;
begin
  if tg_op = 'DELETE' then
    return null;
  end if;
  if tg_table_name = 'issues' then
    v_issue := new.key;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('issue', v_issue);
      return null;
    end if;
    perform public.meaning_vectors_sync_owner('issue', v_issue);
    for r in select id from public.comments where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select id from public.messages where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('message_block', 'message/' || r.id::text);
    end loop;
    for r in select id from public.asks where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  elsif tg_table_name = 'artifacts' then
    v_artifact := new.id;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
      return null;
    else
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
    end if;
    if old.project_key is not distinct from new.project_key then return null; end if;
    for r in select c.id from public.comments c left join public.issues i on i.key = c.issue_key
              where c.artifact_id = v_artifact and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select k.id from public.asks k left join public.issues i on i.key = k.issue_key
              where (k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact))
                and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  end if;
  v_id := new.id::text;
  case tg_table_name
    when 'comments' then
      v_kind := 'comment_block'; v_id := 'comment/' || v_id;
      if tg_op = 'UPDATE' then
        if old.deleted_at is null and new.deleted_at is not null then return null; end if;
        select case when old.deleted_at is null then coalesce(
          (select i.project_key from public.issues i where i.key = old.issue_key),
          (select a.project_key from public.artifacts a where a.id = old.artifact_id)) end,
          case when new.deleted_at is null then coalesce(
          (select i.project_key from public.issues i where i.key = new.issue_key),
          (select a.project_key from public.artifacts a where a.id = new.artifact_id)) end
          into v_old_project, v_new_project;
      end if;
    when 'messages' then
      v_kind := 'message_block'; v_id := 'message/' || v_id;
      if tg_op = 'UPDATE' then
        if old.deleted_at is null and new.deleted_at is not null then return null; end if;
        select case when old.deleted_at is null then (select i.project_key from public.issues i where i.key = old.issue_key) end,
               case when new.deleted_at is null then (select i.project_key from public.issues i where i.key = new.issue_key) end
          into v_old_project, v_new_project;
      end if;
    when 'asks' then
      v_kind := 'ask_part'; v_id := 'ask/' || v_id;
      if tg_op = 'UPDATE' then
        select coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                 (select a.project_key from public.artifacts a where a.id = coalesce(old.artifact_id, old.block_artifact_id))),
               coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                 (select a.project_key from public.artifacts a where a.id = coalesce(new.artifact_id, new.block_artifact_id)))
          into v_old_project, v_new_project;
      end if;
  end case;
  if tg_op = 'UPDATE' and v_old_project is not distinct from v_new_project then return null; end if;
  if tg_op = 'INSERT' then
    perform public.meaning_vectors_queue_owner_if_source(v_kind, v_id);
  else
    perform public.meaning_vectors_sync_owner(v_kind, v_id);
  end if;
  return null;
end;
$$;

-- A document's deleted mark makes it no owner (meaning_vectors_owner): the mark deletes its copies
-- at its commit, as a hard delete does; the mark's clear queues the repair that copies its windows
-- again.
create function public.meaning_vectors_document_marked() returns trigger
language plpgsql as $$
begin
  perform public.meaning_vectors_delete_copies(a.project_key, 'document_block', array[a.id::text], array[a.id::text])
     from public.artifacts a where a.id = new.artifact_id and a.kind = 'doc';
  return null;
end;
$$;
create function public.meaning_vectors_document_unmarked() returns trigger
language plpgsql as $$
begin
  if not exists (select 1 from public.artifact_deletions d where d.artifact_id = old.artifact_id and d.deleted_at is not null) then
    perform public.meaning_vectors_queue_owner_if_source('document_block', old.artifact_id::text);
  end if;
  return null;
end;
$$;

-- An owner repair of this release copies at most 100 of the owner's windows a call
-- (meaning_vectors_repair_owner_batch, with the limit store.RepairMeaningVectorOwners passes), so
-- one owner of thousands of windows moved into a partition with a graph does not run past the
-- repair's statement bound on every pass and never finish: each call locks the owner's source rows
-- as before (a busy one refuses the call, 55P03), deletes the owner's copies that no longer belong
-- where they stand, and copies the first p_limit locked windows that its current partition does
-- not yet hold with their current vector (a null p_limit copies them all).
-- meaning_vectors_owner_copied answers whether the owner's partition then holds them all; the
-- worker keeps the queue row until it does, so the repair's progress is the copies already made.
--
-- meaning_vectors_window_copied is the one test, shared by the batch and by
-- meaning_vectors_owner_copied, of whether a project's partition holds a window with its current
-- vector: were the two to differ, a queue row would be dropped with windows left uncopied, or
-- moved behind the queue for ever.
create function public.meaning_vectors_window_copied(p_project text, p_kind text, p_id text, p_model text, p_embedding public.vector)
returns boolean
language sql stable as $$
  select exists (
    select 1 from public.meaning_vectors c
     where c.project_key = p_project and c.kind = p_kind and c.id = p_id
       and c.model = p_model and c.embedding = p_embedding::public.halfvec(1536))
$$;

create function public.meaning_vectors_repair_owner_batch(p_kind text, p_owner text, p_limit integer) returns void
language plpgsql as $$
declare
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_locked_kinds text[];
  v_locked_ids text[];
  v_metadata record;
begin
  select array_agg(locked.kind order by locked.kind, locked.id),
         array_agg(locked.id order by locked.kind, locked.id)
    into v_locked_kinds, v_locked_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
              or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
       order by e.kind, e.id for share nowait
    ) locked;
  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);
  if not found then
    delete from public.meaning_vectors where kind = p_kind and owner_id = v_owner;
    return;
  end if;
  delete from public.meaning_vectors v
   where v.kind = p_kind and v.owner_id = v_owner
     and (v.project_key is distinct from v_metadata.project_key or not exists (
       select 1 from public.embeddings e
        where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
     ));
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select v_metadata.project_key, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_locked_kinds, v_locked_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null
     and not public.meaning_vectors_window_copied(v_metadata.project_key, e.kind, e.id, e.model, e.embedding)
   order by e.kind, e.id limit p_limit
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
end;
$$;

-- meaning_vectors_repair_owner copies every locked window of the owner in one call, as before: the
-- release before this one keeps calling it during a rolling deploy, or after a rollback that keeps
-- this schema, and its maintenance worker (api/maintenance.go at 31c43bc4) deletes the queue row
-- after each call, whatever was copied. A batch here would leave the rest of a large owner's
-- windows uncopied for good. This release's worker calls meaning_vectors_repair_owner_batch.
create or replace function public.meaning_vectors_repair_owner(p_kind text, p_owner text) returns void
language plpgsql as $$
begin
  perform public.meaning_vectors_repair_owner_batch(p_kind, p_owner, null);
end;
$$;

-- meaning_vectors_owner_copied is true where the partition of the owner's current project holds
-- every window of the owner that has a vector, with that vector, or where the owner is gone: its
-- repair has nothing left to copy.
create function public.meaning_vectors_owner_copied(p_kind text, p_owner text) returns boolean
language sql stable as $$
  select not exists (
    select 1
      from public.meaning_vectors_owner(p_kind, case when p_kind = 'issue' then p_owner else p_owner || '#' end) o
      join public.embeddings e
        on e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
           or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
     where e.embedding is not null and e.model is not null
       and not public.meaning_vectors_window_copied(o.project_key, e.kind, e.id, e.model, e.embedding))
$$;
