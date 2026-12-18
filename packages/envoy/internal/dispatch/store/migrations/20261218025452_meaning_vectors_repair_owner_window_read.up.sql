-- 20261218025452_meaning_vectors_repair_owner_window_read.up.sql - an owner repair's batch reads the
-- owner's sources by the owner's key, not by a walk of every source of the owner's kind.
--
-- Why. The insert phase of meaning_vectors_repair_owner_batch (20261216010614) asked for the owner's
-- next sources holding a vector in id order, at most a batch of them, with the owner tested in one
-- condition that named both of its forms (an issue's id, or a window's id starting with the owner
-- key). PostgreSQL served the order and the limit by walking embeddings_pkey in id order from the
-- batch's start and tested the owner on each row it met, so the batch past the owner's last source
-- walked the rest of the kind. On the recipe's fixture the repair of a document of 814 windows read
-- 153,531 pages and removed 596,928 rows by that test in its last batch, about 105 s at 0.687 ms a
-- page, where its 3.5 s statement bound ended it every time, so the owner stayed queued.
--
-- What changes. An issue's one source is read by the primary key. A window's id is its owner key,
-- '#' and the window's suffix (refs' windowsStatement), and no owner key holds a '#' (a document's is
-- its uuid, an item's its kind, '/' and its uuid: meaning_vectors_owner), so an owner's windows are
-- the rows whose split_part(id, '#', 1) is the owner key: the key of embeddings_window_owner
-- (20261102233630), which the window writer reads an owner's windows by too (refs'
-- TryLockOwnerWindows). The read takes them in a materialized CTE, so the order and the limit apply
-- to the owner's windows alone and cannot bring back the walk of the primary key. The CTE tests no
-- vector: it answers, beside each window, whether the window holds one, and the read past it keeps
-- those that do. A test of the vector in the CTE would let embeddings_vector_model (20261204071104),
-- an index of every row of the five kinds that holds a vector, answer for the owner's key, a read
-- of every embedded source of the kind. The literal kinds keep the index's predicate proved under a
-- generic plan as well. A batch reads each of the owner's windows once, as the window writer's own
-- read of the owner does, whatever the rest of the kind.
--
-- Why not a range of embeddings_pkey. The production database's collation, en_US.UTF8, orders text
-- ignoring punctuation, so an owner's ids are no range of that index (20261215080457 says the same
-- of a document's block ids); a range in byte order needs an index of id in "C", a concurrent build
-- over embeddings at boot, where embeddings_window_owner already holds the owner key.
--
-- During a roll. The release before calls meaning_vectors_repair_owner, not this function. The
-- function keeps its arguments, its results and its order: last_id is still the last id walked in
-- the database's collation, so an entry a batch of the body before left mid-walk resumes where it
-- stopped. An image rollback needs no schema rollback.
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
  v_ids text[];
  v_changed bigint;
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
      delete from public.meaning_vectors v
       where v.project_key = any(v_projects) and v.kind = p_kind and v.owner_id = v_owner and v.id = any(v_ids)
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
       where v.kind = p_kind and v.owner_id = v_owner and v.id = any(v_ids);
    end if;
  else
    if not v_found then
      return query select null::text, 0::bigint;
      return;
    end if;
    if not public.meaning_vectors_partition_attached(v_project) then
      raise exception 'meaning vector owner %/% waits for the partition of project %', p_kind, p_owner, v_project
        using errcode = '55P03', detail = p_kind || '/' || p_owner;
    end if;
    if p_kind = 'issue' then
      select array_agg(e.id) into v_ids
        from public.embeddings e
       where e.kind = 'issue' and e.id = p_owner and e.id > coalesce(p_after, '')
         and e.embedding is not null and e.model is not null;
    else
      with owned as materialized (
        select e.id, e.embedding is not null and e.model is not null as held
          from public.embeddings e
         where e.kind = p_kind and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
           and split_part(e.id, '#', 1) = p_owner and e.id > coalesce(p_after, '')
      )
      select array_agg(s.id order by s.id) into v_ids
        from (select o.id from owned o where o.held order by o.id limit p_limit) s;
    end if;
    if v_ids is null then
      return query select null::text, 0::bigint;
      return;
    end if;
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
  end if;
  get diagnostics v_changed = row_count;
  return query select v_ids[array_length(v_ids, 1)], v_changed;
end;
$$;
