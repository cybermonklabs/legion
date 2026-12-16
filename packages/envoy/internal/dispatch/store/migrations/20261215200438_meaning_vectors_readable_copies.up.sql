-- A project's partition of meaning_vectors is walked by a search only while every copy it holds is
-- of an owner every reader of that project may read, and its graph holds no entry of a copy since
-- deleted: rows outside a reader's access change no search result. An HNSW walk visits a deleted
-- copy's entry until VACUUM removes it, and a crowd of such entries near a query ends the walk
-- before it reaches the readable windows, so a hidden owner's copies change answers until their
-- partition is vacuumed, deleted or not.
--
-- So every write that hides an owner from the readers of its project marks that project's
-- partition dirty here, in its own transaction (meaning_vectors_owner_changed queues the owner's
-- repairs in the same transaction): an owner's project change, a document that stops being one, a
-- comment's or a message's soft delete, a hard delete, and a document's deleted mark. The repair
-- marks it again when it deletes a copy there. A search walks a partition only where its residency
-- record (meaning_vectors_residency) stands and no dirty row of its project does, both read in the
-- search's own snapshot.
--
-- Each dirty row carries xid, the top-level transaction that wrote it, the one that deleted the
-- copies it covers, and each repair carries queued_xid, the transaction that queued it, and
-- swept_at, set once a call of it has deleted the owner's copies that no longer belong where they
-- stand. The prewarm pass cleans a dirty partition once no repair queued by the transaction of one
-- of its dirty rows is still unswept: it VACUUMs the partition with index cleanup on and accepts
-- the partition only where that VACUUM's removable cutoff is past every dirty row's xid, which is
-- where VACUUM removed every copy those transactions deleted, whatever login's snapshot was open;
-- then it reads the partition, records it, and deletes the dirty rows it read, by their ids. A row
-- a writer committed since stays, whatever its id, and keeps the partition out of search until a
-- later pass. The table is logged: a dirty row outlives a restart, where the residency record does
-- not.
set local lock_timeout = '500ms';

create table public.meaning_vectors_dirty (
  id bigint generated always as identity primary key,
  project_key text not null,
  xid xid8 not null default pg_current_xact_id(),
  marked_at timestamptz not null default clock_timestamp()
);
create index meaning_vectors_dirty_project_idx on public.meaning_vectors_dirty (project_key);

-- A repair queued before this migration has no queued_xid and is waited for by no dirty row: the
-- partitions this migration marks dirty below cover every copy deleted before it.
alter table public.meaning_vectors_owner_repairs add column queued_xid xid8, add column swept_at timestamptz;
alter table public.meaning_vectors_owner_repairs alter column queued_xid set default pg_current_xact_id();

-- A document marked deleted (artifact_deletions) is no owner, so its repair removes its copies.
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

-- meaning_vectors_mark_dirty marks p_project's partition dirty under this transaction's xid, which
-- is also the queued_xid of every owner repair this transaction queued.
create function public.meaning_vectors_mark_dirty(p_project text) returns void
language sql as $$
  insert into public.meaning_vectors_dirty (project_key)
  select p_project where p_project is not null
$$;

-- meaning_vectors_owner_hidden marks dirty the partition of the project an owner's write takes it
-- from, or hides it in: the old project of a move, of a soft delete and of a hard delete. Its
-- triggers sort after the owner's own (meaning_vectors_*_changed, *_deleted), so the repairs those
-- queue for the owner and its comments, messages and asks are among the ones the mark waits for.
create function public.meaning_vectors_owner_hidden() returns trigger
language plpgsql as $$
declare
  v_old text;
  v_new text;
  v_kind text;
begin
  case tg_table_name
    when 'issues' then
      v_old := old.project_key;
      v_new := case when tg_op = 'UPDATE' then new.project_key end;
    when 'artifacts' then
      v_old := old.project_key;
      v_new := case when tg_op = 'UPDATE' and (old.kind <> 'doc' or new.kind = 'doc') then new.project_key end;
    when 'comments' then
      v_kind := 'comment_block';
      if old.deleted_at is null then
        v_old := coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                          (select a.project_key from public.artifacts a where a.id = old.artifact_id));
      end if;
      if tg_op = 'UPDATE' and new.deleted_at is null then
        v_new := coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                          (select a.project_key from public.artifacts a where a.id = new.artifact_id));
      end if;
    when 'messages' then
      v_kind := 'message_block';
      if old.deleted_at is null then
        v_old := (select i.project_key from public.issues i where i.key = old.issue_key);
      end if;
      if tg_op = 'UPDATE' and new.deleted_at is null then
        v_new := (select i.project_key from public.issues i where i.key = new.issue_key);
      end if;
    when 'asks' then
      v_kind := 'ask_part';
      v_old := coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                        (select a.project_key from public.artifacts a where a.id = coalesce(old.artifact_id, old.block_artifact_id)));
      if tg_op = 'UPDATE' then
        v_new := coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                          (select a.project_key from public.artifacts a where a.id = coalesce(new.artifact_id, new.block_artifact_id)));
      end if;
  end case;
  if v_old is not null and v_old is distinct from v_new then
    perform public.meaning_vectors_mark_dirty(v_old);
  elsif v_old is null and tg_op = 'DELETE' and v_kind is not null then
    -- The post's issue or document went first, so its project is no longer read: every partition
    -- that holds one of its copies is marked.
    perform public.meaning_vectors_mark_dirty(v.project_key)
       from (select distinct project_key from public.meaning_vectors where kind = v_kind and owner_id = old.id::text) v;
  end if;
  return null;
end;
$$;

create trigger meaning_vectors_issue_hidden after update of project_key on public.issues
for each row when (old.project_key is distinct from new.project_key) execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_issue_hidden_delete after delete on public.issues
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_artifact_hidden after update of project_key, kind on public.artifacts
for each row when (old.project_key is distinct from new.project_key or (old.kind = 'doc' and new.kind <> 'doc'))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_artifact_hidden_delete after delete on public.artifacts
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_comment_hidden after update of issue_key, artifact_id, deleted_at on public.comments
for each row when ((old.issue_key, old.artifact_id, old.deleted_at) is distinct from (new.issue_key, new.artifact_id, new.deleted_at))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_comment_hidden_delete after delete on public.comments
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_message_hidden after update of issue_key, deleted_at on public.messages
for each row when ((old.issue_key, old.deleted_at) is distinct from (new.issue_key, new.deleted_at))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_message_hidden_delete after delete on public.messages
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_ask_hidden after update of issue_key, artifact_id, block_artifact_id on public.asks
for each row when ((old.issue_key, old.artifact_id, old.block_artifact_id) is distinct from (new.issue_key, new.artifact_id, new.block_artifact_id))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_ask_hidden_delete after delete on public.asks
for each row execute function public.meaning_vectors_owner_hidden();

-- A document's deleted mark makes it no owner (meaning_vectors_owner): the mark queues its repair,
-- which removes its copies, and marks its project's partition dirty; the mark's clear queues the
-- repair that copies its windows again.
create function public.meaning_vectors_document_mark_changed() returns trigger
language plpgsql as $$
declare
  v_artifact uuid;
begin
  for v_artifact in
    select distinct x.id from (values (case when tg_op <> 'INSERT' then old.artifact_id end),
                                      (case when tg_op <> 'DELETE' then new.artifact_id end)) x(id)
     where x.id is not null
  loop
    if exists (select 1 from public.artifact_deletions d where d.artifact_id = v_artifact and d.deleted_at is not null) then
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
      perform public.meaning_vectors_mark_dirty(
        (select a.project_key from public.artifacts a where a.id = v_artifact and a.kind = 'doc'));
    else
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
    end if;
  end loop;
  return null;
end;
$$;
create trigger meaning_vectors_document_marked after insert on public.artifact_deletions
for each row when (new.deleted_at is not null) execute function public.meaning_vectors_document_mark_changed();
create trigger meaning_vectors_document_mark_changed after update of deleted_at, artifact_id on public.artifact_deletions
for each row when ((old.artifact_id, old.deleted_at is null) is distinct from (new.artifact_id, new.deleted_at is null))
execute function public.meaning_vectors_document_mark_changed();
create trigger meaning_vectors_document_mark_removed after delete on public.artifact_deletions
for each row when (old.deleted_at is not null) execute function public.meaning_vectors_document_mark_changed();

-- An owner repair copies at most 100 of the owner's windows a call, so one owner of thousands of
-- windows moved into a partition with a graph does not run past the repair's statement bound
-- (store.RepairMeaningVectorOwners) on every pass and never finish: each call locks the owner's
-- source rows as before (a busy one refuses the call, 55P03), deletes the owner's copies that are
-- no longer readable where they stand, marking dirty each partition it deletes one from, and copies
-- the first 100 locked windows that its current partition does not yet hold with their current
-- vector. meaning_vectors_owner_copied answers whether the owner's partition then holds them all;
-- the worker keeps the queue row until it does, so the repair's progress is the copies already made.
-- The first call's deletes sweep the owner from the partitions it left, and the worker records
-- that call in swept_at, so a partition a move left waits for that call alone, not for the copies
-- into the new one. The release before this one runs no owner repair against a database that holds
-- this function.
create or replace function public.meaning_vectors_repair_owner(p_kind text, p_owner text) returns void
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
    with gone as (
      delete from public.meaning_vectors where kind = p_kind and owner_id = v_owner
      returning project_key
    )
    insert into public.meaning_vectors_dirty (project_key) select distinct project_key from gone;
    return;
  end if;
  with gone as (
    delete from public.meaning_vectors v
     where v.kind = p_kind and v.owner_id = v_owner
       and (v.project_key is distinct from v_metadata.project_key or not exists (
         select 1 from public.embeddings e
          where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
       ))
    returning v.project_key
  )
  insert into public.meaning_vectors_dirty (project_key) select distinct project_key from gone;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select v_metadata.project_key, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_locked_kinds, v_locked_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null
     and not exists (
       select 1 from public.meaning_vectors c
        where c.project_key = v_metadata.project_key and c.kind = e.kind and c.id = e.id
          and c.model = e.model and c.embedding = e.embedding::public.halfvec(1536))
   order by e.kind, e.id limit 100
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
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
       and not exists (
         select 1 from public.meaning_vectors c
          where c.project_key = o.project_key and c.kind = e.kind and c.id = e.id
            and c.model = e.model and c.embedding = e.embedding::public.halfvec(1536)))
$$;

-- The copies an earlier write left unreadable: every copy whose owner is not, as it is now, of the
-- partition's project.
delete from public.meaning_vectors v
 where not exists (
   select 1 from public.embeddings e
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
    where e.kind = v.kind and e.id = v.id
      and e.embedding is not null and e.model is not null
      and o.project_key = v.project_key
 );

-- Every named partition starts dirty, under this migration's xid: a graph built before it may hold
-- the dead entries of copies deleted before it, by the delete above or by an earlier repair of a
-- hidden owner, which no dirty row covers. So no partition is walked before a pass has VACUUMed it.
insert into public.meaning_vectors_dirty (project_key)
select p.key
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
 where h.inhparent = 'public.meaning_vectors'::regclass;
