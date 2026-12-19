-- 20261215130306_meaning_vectors_owner_repair_batches.up.sql - an owner repair in batches, each a
-- transaction of its own.
--
-- meaning_vectors_repair_owner repairs an owner in one transaction: it deletes the copies a move
-- left in another project's partition or whose source holds no vector any more, then writes a copy
-- of every source into the owner's partition. Once that partition's HNSW graph is built each
-- written copy is a graph insert, during which pgvector checks for no interrupt, so a large owner's
-- transaction has no bound. meaning_vectors_repair_owner_batch does the same work a batch at a
-- time (store.repairOneMeaningVectorOwner sends each batch as its own transaction): the 'delete'
-- phase walks the owner's copies in id order and deletes the stale ones among them, then the
-- 'insert' phase walks the owner's sources holding a vector in id order and writes their copies.
-- Each call takes the p_limit ids after p_after and answers the last of them, or null once none is
-- left, and how many rows it deleted or wrote.
--
-- The caller holds the owner's key exclusively at session level across its batches, and the
-- function refuses a session that does not: every writer of a source takes that key in its sync
-- or its statement trigger, so no source of the owner changes between two batches. A repair that
-- stops between batches leaves its queue entry, with the phase and the last id its last committed
-- batch recorded (repair_phase, repair_after), and the next pass resumes from there: a source
-- written meanwhile wrote its own copy into its owner's partition, and a later move of the owner
-- queued a repair of its own.
--
-- The two columns are nullable with no default, so the ALTER rewrites and refuses no row. A build
-- before this one ignores them and repairs an entry from its start in one transaction through
-- meaning_vectors_repair_owner, which stays for it.
alter table public.meaning_vectors_owner_repairs add column repair_phase text, add column repair_after text;

create function public.meaning_vectors_repair_owner_batch(p_kind text, p_owner text, p_phase text, p_after text, p_limit integer)
returns table (last_id text, changed bigint)
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_key bigint := hashtextextended('meaning_vectors:' || p_kind || '/' || p_owner, 0);
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_metadata record;
  v_found boolean;
  v_project text;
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
     where v.kind = p_kind and v.owner_id = v_owner and v.id = any(v_ids)
       and (not v_found or v.project_key is distinct from v_project or not exists (
         select 1 from public.embeddings e
          where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
       ));
  else
    if not v_found then
      return query select null::text, 0::bigint;
      return;
    end if;
    select array_agg(s.id order by s.id) into v_ids from (
      select e.id from public.embeddings e
       where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
              or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
         and e.id > coalesce(p_after, '') and e.embedding is not null and e.model is not null
       order by e.id limit p_limit
    ) s;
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
