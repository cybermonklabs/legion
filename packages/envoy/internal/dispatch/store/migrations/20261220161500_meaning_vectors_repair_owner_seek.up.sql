-- 20261220161500_meaning_vectors_repair_owner_seek.up.sql - each batch of an owner repair seeks from
-- its cursor through an index in the owner's id order, so it reads at most its batch, whatever the
-- owner's size or the rest of its kind.
--
-- Why. The delete phase of meaning_vectors_repair_owner_batch (20261218025452) asked for the owner's
-- next copies in id order with the owner tested by a filter. PostgreSQL served the order by walking
-- each partition's (kind, id) index from the batch's start and tested owner_id on every row, so the
-- first batch walked every copy of the kind before the owner and the last walked every copy after
-- it: on the recipe's fixture 204,915 rows and 38,491 pages for the first batch of a document of 814
-- windows, 244,316 rows and 67,468 pages for its last, 27.2 s and 46.4 s at 0.687 ms a page cold.
-- The insert phase read every window of the owner on each batch (embeddings_window_owner holds no
-- id), so a batch grew with the owner's windows.
--
-- What changes. Each read seeks on an index whose key ends in id after the owner:
-- - the delete phase on each partition's <partition>_owner_seek (kind, owner_id, id), which the
--   partition attach creates on each new partition, the meaning vector index pass builds
--   concurrently on each existing one, and the search index pass on the default partition
--   (store.BuildMeaningVectorIndexes, store.BuildSearchIndexes);
-- - the insert phase on embeddings_window_owner_seek (kind, split_part(id, '#', 1), id), which the
--   search index pass builds concurrently after boot. It walks at most p_limit windows, holding a
--   vector or not, and writes the copies of those that hold one, so a run of windows without a
--   vector costs batches, not a longer read.
-- A batch that would read a partition whose seek index is not valid, ready and live, or the
-- windows of an owner while embeddings_window_owner_seek is not, raises 55P03 before it reads any
-- copy or window: the repair reads that as a busy owner and leaves it queued at the batch it reached.
--
-- During a roll. The function keeps its arguments, its results and its order: last_id is the last id
-- walked in the database's collation, so an entry a batch of the body before left mid-walk resumes
-- where it stopped. The release before calls this body too, and its owners wait for the same
-- indexes. An image rollback needs no schema rollback.
--
-- What it costs to apply. A create or replace function, which locks no table and reads no row.
create or replace function public.meaning_vectors_repair_owner_batch(p_kind text, p_owner text, p_phase text, p_after text, p_limit integer)
returns table (last_id text, changed bigint)
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_key bigint := hashtextextended('meaning_vectors:' || p_kind || '/' || p_owner, 0);
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_metadata record;
  v_found boolean;
  v_project text;
  v_projects text[];
  v_unready text;
  v_walked text[];
  v_ids text[];
  v_changed bigint := 0;
begin
  if p_limit <= 0 then
    raise exception 'meaning vector owner repair batch size must be positive';
  end if;
  if p_phase not in ('delete', 'insert') then
    raise exception 'unknown meaning vector owner repair phase %', p_phase;
  end if;
  if not exists (
    select 1 from pg_locks l
     where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.mode = 'ExclusiveLock' and l.granted
       and l.objsubid = 1 and l.classid = ((v_key >> 32) & 4294967295)::oid and l.objid = (v_key & 4294967295)::oid
  ) then
    raise exception 'meaning vector owner %/% is not held exclusively by this session', p_kind, p_owner
      using errcode = '55000';
  end if;
  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);
  v_found := found;
  if v_found then
    v_project := v_metadata.project_key;
  end if;
  if p_phase = 'delete' then
    -- The copies of an owner whose project is known sit in attached partitions; only those of an
    -- owner that is gone are looked for in every partition, the default one among them.
    if v_found then
      v_projects := public.meaning_vectors_attached_projects();
    end if;
    select c.relname into v_unready
      from pg_catalog.pg_inherits h join pg_catalog.pg_class c on c.oid = h.inhrelid
     where h.inhparent = 'public.meaning_vectors'::regclass
       and (not v_found or c.relname = any (select public.meaning_vectors_partition_name(p) from unnest(v_projects) p))
       and not exists (
         select 1 from pg_catalog.pg_index i join pg_catalog.pg_class x on x.oid = i.indexrelid
          where i.indrelid = c.oid and x.relname = c.relname || '_owner_seek'
            and i.indisvalid and i.indisready and i.indislive
       )
     order by c.relname limit 1;
    if v_unready is not null then
      raise exception 'meaning vector owner %/% waits for the owner seek index of partition %', p_kind, p_owner, v_unready
        using errcode = '55P03', detail = p_kind || '/' || p_owner;
    end if;
    if v_found then
      select array_agg(c.id order by c.id) into v_ids from (
        select distinct v.id from public.meaning_vectors v
         where v.project_key = any(v_projects) and v.kind = p_kind and v.owner_id = v_owner
           and v.id > coalesce(p_after, '')
         order by v.id limit p_limit
      ) c;
      if v_ids is null then
        return query select null::text, 0::bigint;
        return;
      end if;
      -- Each delete tests the owner with IS NOT DISTINCT FROM, which no index serves, so it finds the
      -- batch's copies by an index of their ids: with = the planner can take meaning_vectors_owner_idx
      -- for an owner its statistics do not hold and read every copy of that owner.
      delete from public.meaning_vectors v
       where v.project_key = any(v_projects) and v.kind = p_kind and v.owner_id is not distinct from v_owner and v.id = any(v_ids)
         and (v.project_key is distinct from v_project or not exists (
           select 1 from public.embeddings e
            where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
         ));
    else
      select array_agg(c.id order by c.id) into v_ids from (
        select distinct v.id from public.meaning_vectors v
         where v.kind = p_kind and v.owner_id = v_owner and v.id > coalesce(p_after, '')
         order by v.id limit p_limit
      ) c;
      if v_ids is null then
        return query select null::text, 0::bigint;
        return;
      end if;
      delete from public.meaning_vectors v
       where v.kind = p_kind and v.owner_id is not distinct from v_owner and v.id = any(v_ids);
    end if;
    get diagnostics v_changed = row_count;
    return query select v_ids[array_length(v_ids, 1)], v_changed;
    return;
  end if;
  if not v_found then
    return query select null::text, 0::bigint;
    return;
  end if;
  if not public.meaning_vectors_partition_attached(v_project) then
    raise exception 'meaning vector owner %/% waits for the partition of project %', p_kind, p_owner, v_project
      using errcode = '55P03', detail = p_kind || '/' || p_owner;
  end if;
  if p_kind = 'issue' then
    select array_agg(e.id), array_agg(e.id) into v_walked, v_ids
      from public.embeddings e
     where e.kind = 'issue' and e.id = p_owner and e.id > coalesce(p_after, '')
       and e.embedding is not null and e.model is not null;
  else
    if not exists (
      select 1 from pg_catalog.pg_index i join pg_catalog.pg_class x on x.oid = i.indexrelid
       where i.indrelid = 'public.embeddings'::regclass and x.relname = 'embeddings_window_owner_seek'
         and i.indisvalid and i.indisready and i.indislive
    ) then
      raise exception 'meaning vector owner %/% waits for the index embeddings_window_owner_seek', p_kind, p_owner
        using errcode = '55P03', detail = p_kind || '/' || p_owner;
    end if;
    -- The literal kinds keep the index's predicate proved under a generic plan as well.
    select array_agg(w.id order by w.id), array_agg(w.id order by w.id) filter (where w.held)
      into v_walked, v_ids
      from (
        select e.id, e.embedding is not null and e.model is not null as held
          from public.embeddings e
         where e.kind = p_kind and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
           and split_part(e.id, '#', 1) = p_owner and e.id > coalesce(p_after, '')
         order by e.id limit p_limit
      ) w;
  end if;
  if v_walked is null then
    return query select null::text, 0::bigint;
    return;
  end if;
  if v_ids is not null then
    insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
    select v_project, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
           e.model, e.embedding::public.halfvec(1536)
      from public.embeddings e
     where e.kind = p_kind and e.id = any(v_ids) and e.embedding is not null and e.model is not null
     order by e.id
    on conflict (project_key, kind, id) do update
       set model = excluded.model, embedding = excluded.embedding,
           owner_id = excluded.owner_id, author_kind = excluded.author_kind
     where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
           (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
    get diagnostics v_changed = row_count;
  end if;
  return query select v_walked[array_length(v_walked, 1)], v_changed;
end;
$$;
