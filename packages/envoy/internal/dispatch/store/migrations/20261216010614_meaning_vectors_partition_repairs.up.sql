-- 20261216010614_meaning_vectors_partition_repairs.up.sql - a write of a project with no meaning
-- vector partition of its own copies nothing into the default partition: it queues an owner repair,
-- which copies the owner's vectors once the project's partition is attached.
--
-- Before this migration the sync copied a source of such a project into meaning_vectors_default, and
-- the project's partition attach, which takes the default partition ACCESS EXCLUSIVE NOWAIT, moved
-- those rows out of it (store.attachMeaningVectorPartitionInTx). Every write of such a project held
-- the default partition ROW EXCLUSIVE to its commit, so while such writes overlapped every attach
-- was refused, and the rows the attach had to move grew past what its bounded move carries.
--
-- meaning_vectors_partition_attached answers, from the catalog and taking no lock, whether a
-- project has its own partition attached, and meaning_vectors_attached_projects lists the projects
-- that have one. No function below names the partition of a project without one, so none locks
-- the default partition for it:
-- - meaning_vectors_sync queues an owner repair for a source holding a vector whose owner's project
--   has no partition (meaning_vectors_queue_owner_awaiting), and deletes no copy of such a project;
-- - meaning_vectors_embedding_delete_stmt and meaning_vectors_embedding_clear_stmt delete no copy of
--   such a project;
-- - meaning_vectors_fill_batch queues an owner repair for each owner of its sources whose project has
--   no partition, then copies the sources of projects with one. It decides each in a statement of
--   its own, so an attach can commit between the two: queuing first, a source is then queued, or
--   copied, or both, which the upsert and the repair make harmless, and never neither;
-- - meaning_vectors_repair_owner_batch, for an owner of such a project, deletes its stale copies in
--   the other projects' partitions and writes none: its insert phase raises 55P03, which the repair
--   reads as an owner waiting for its partition. meaning_vectors_repair_owner, which the release
--   before this one runs, raises 55P03 for such an owner before it writes anything, which that
--   release reads as a busy owner and leaves queued.
-- A copy of such a project sits in the default partition only where the release before this one,
-- or a writer outside Dispatch, wrote it: the attach still moves it, and queues an owner repair for
-- each owner it moved, which removes a copy whose source is gone.
--
-- Two reads of the default partition stay, each where nothing names the partition of an owner's
-- copies: the sync's delete for a source whose owner is gone and whose row names no project, and an
-- owner repair's delete phase for an owner that is gone. Each reads every partition in one
-- statement of a short transaction, which can refuse one attach's NOWAIT, not every attach. The
-- delete phase for an owner whose project is known reads the partitions
-- meaning_vectors_attached_projects names, the default one not among them.
--
-- awaiting_partition is the project whose partition a queue entry waits for. The repair takes no
-- entry whose project has no partition attached (store.nextMeaningVectorOwnerRepair), and records
-- the project on an entry whose owner it finds in such a project. A write does not queue an owner
-- that an entry not yet observed already names: that entry's repair waits for every transaction
-- older than its observation, the write's included.
--
-- The lag: a new project's vectors are missing from meaning_vectors until the next index pass
-- attaches its partition, which starts a minute after the graph builds of the pass before it end,
-- and then about one maintenance pass, a minute each, per 100 owners queued before the attach
-- (store.MeaningVectorOwnerRepairBatch), once the transactions older than their entries end. No
-- search reads meaning_vectors yet.
--
-- The roll. Each function keeps its arguments and its results, so the release before this one runs
-- these bodies from the moment this migration commits: its writes queue repairs for projects with no
-- partition, its fill copies nothing into the default partition, and its repair reads 55P03 for an
-- owner of such a project and leaves the entry queued. It reads no awaiting_partition, so it may
-- pick an awaiting entry, and it leaves it queued the same way. The column is nullable with no
-- default, so the ALTER rewrites no row, and that release names the columns of every statement it
-- sends on the table. An image rollback needs no schema rollback.
alter table public.meaning_vectors_owner_repairs add column awaiting_partition text;

create function public.meaning_vectors_partition_attached(p_project text) returns boolean
language sql stable as $$
  select exists (
    select 1 from pg_catalog.pg_inherits h
      join pg_catalog.pg_class c on c.oid = h.inhrelid
     where h.inhparent = 'public.meaning_vectors'::regclass
       and c.relnamespace = 'public'::regnamespace
       and c.relname = public.meaning_vectors_partition_name(p_project)
  )
$$;

create function public.meaning_vectors_attached_projects() returns text[]
language sql stable as $$
  select coalesce(array_agg(p.key order by p.key), '{}')
    from public.projects p
    join pg_catalog.pg_class c on c.relname = public.meaning_vectors_partition_name(p.key)
     and c.relnamespace = 'public'::regnamespace
    join pg_catalog.pg_inherits h on h.inhrelid = c.oid and h.inhparent = 'public.meaning_vectors'::regclass
$$;

create function public.meaning_vectors_queue_owner_awaiting(p_kind text, p_owner text, p_project text) returns void
language sql as $$
  insert into public.meaning_vectors_owner_repairs (kind, owner_id, awaiting_partition)
  select p_kind, p_owner, p_project
   where not exists (
     select 1 from public.meaning_vectors_owner_repairs q
      where q.seen_at is null and q.kind = p_kind and q.owner_id = p_owner
   )
$$;

create or replace function public.meaning_vectors_sync(p_kind text, p_id text, p_label text) returns void
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_project text;
  v_owner_project text;
begin
  if p_kind not in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') then
    return;
  end if;
  perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || p_kind || '/' || split_part(p_id, '#', 1), 0));
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector copies require read committed isolation' using errcode = '25001';
  end if;
  select o.project_key into v_project
    from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.kind = p_kind and e.id = p_id and e.embedding is not null and e.model is not null;
  if v_project is null then
    select o.project_key into v_owner_project from public.meaning_vectors_owner(p_kind, p_id) o;
    if v_owner_project is null and p_label is null then
      -- Nothing names the partition of an older copy, so every partition is read.
      delete from public.meaning_vectors where kind = p_kind and id = p_id;
    end if;
    if public.meaning_vectors_partition_attached(v_owner_project) then
      delete from public.meaning_vectors where project_key = v_owner_project and kind = p_kind and id = p_id;
    end if;
    if p_label is distinct from v_owner_project and public.meaning_vectors_partition_attached(p_label) then
      delete from public.meaning_vectors where project_key = p_label and kind = p_kind and id = p_id;
    end if;
    if exists (
      select 1 from public.embeddings e where e.kind = p_kind and e.id = p_id
        and e.embedding is not null and e.model is not null
    ) then
      perform public.meaning_vectors_sync_owner(p_kind, case when p_kind = 'issue' then p_id else split_part(p_id, '#', 1) end);
    end if;
    return;
  end if;
  if p_label is distinct from v_project and public.meaning_vectors_partition_attached(p_label) then
    delete from public.meaning_vectors where project_key = p_label and kind = p_kind and id = p_id;
  end if;
  if not public.meaning_vectors_partition_attached(v_project) then
    perform public.meaning_vectors_queue_owner_awaiting(p_kind, case when p_kind = 'issue' then p_id else split_part(p_id, '#', 1) end, v_project);
    return;
  end if;
  delete from public.meaning_vectors v using public.embeddings e
   where v.project_key = v_project and v.kind = p_kind and v.id = p_id
     and e.kind = p_kind and e.id = p_id
     and (v.model, v.embedding) is distinct from (e.model, e.embedding::public.halfvec(1536));
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.kind = p_kind and e.id = p_id and e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding) is distinct from (excluded.model, excluded.embedding);
end;
$$;

create or replace function public.meaning_vectors_embedding_delete_stmt() returns trigger
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_owner record;
  v_project text;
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
  -- One delete per partition named by an owner's current project or a deleted row's project_key,
  -- where that project has a partition of its own.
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
    if not public.meaning_vectors_partition_attached(v_project) then
      continue;
    end if;
    delete from public.meaning_vectors v
     using (
       select d.kind, d.id
         from deleted d
         left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
        where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
          and d.embedding is not null
          and (o.project_key = v_project or d.project_key = v_project)
     ) s
     where v.kind = s.kind and v.id = s.id and v.project_key = v_project;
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

create or replace function public.meaning_vectors_embedding_clear_stmt() returns trigger
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_owner record;
  v_project text;
begin
  if not exists (
    select 1 from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null and d.model is not null
       and (n.embedding is null or n.model is null)
  ) then
    return null;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector copies require read committed isolation' using errcode = '25001';
  end if;
  for v_owner in
    select distinct d.kind, split_part(d.id, '#', 1) as owner
      from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null and d.model is not null
       and (n.embedding is null or n.model is null)
  loop
    perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || v_owner.kind || '/' || v_owner.owner, 0));
  end loop;
  -- One delete per partition named by an owner's current project or a cleared row's previous
  -- project_key, where that project has a partition of its own.
  for v_project in
    select o.project_key
      from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
     cross join lateral public.meaning_vectors_owner(d.kind, d.id) o
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null and d.model is not null
       and (n.embedding is null or n.model is null)
    union
    select d.project_key
      from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null and d.model is not null
       and (n.embedding is null or n.model is null)
       and d.project_key is not null
  loop
    if not public.meaning_vectors_partition_attached(v_project) then
      continue;
    end if;
    delete from public.meaning_vectors v
     using (
       select d.kind, d.id
         from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
         left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
        where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
          and d.embedding is not null and d.model is not null
          and (n.embedding is null or n.model is null)
          and (o.project_key = v_project or d.project_key = v_project)
     ) s
     where v.kind = s.kind and v.id = s.id and v.project_key = v_project;
  end loop;
  return null;
end;
$$;

create or replace function public.meaning_vectors_fill_batch(p_limit integer)
returns table (written bigint, done boolean, paused boolean)
language plpgsql as $$
declare
  p public.meaning_vectors_fill%rowtype;
  v_kinds text[];
  v_ids text[];
  v_valid_kinds text[];
  v_valid_ids text[];
  v_refused text;
  v_next_kind text;
  v_written bigint;
  v_order constant text[] := array['ask_part', 'comment_block', 'document_block', 'issue', 'message_block'];
begin
  if p_limit <= 0 then raise exception 'meaning vector fill batch size must be positive'; end if;
  select * into strict p from public.meaning_vectors_fill where singleton for update nowait;
  if p.done or p.paused then
    return query select 0::bigint, p.done, p.paused;
    return;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector fill requires read committed isolation' using errcode = '25001';
  end if;
  if p.kind = '' then p.kind := v_order[1]; end if;
  if array_position(v_order, p.kind) is null then
    raise exception 'unknown meaning vector fill kind %', p.kind;
  end if;
  select array_agg(b.kind order by b.kind, b.id), array_agg(b.id order by b.kind, b.id)
    into v_kinds, v_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p.kind and e.id > p.id
       order by e.id limit p_limit
    ) b;
  if v_kinds is null then
    v_next_kind := v_order[array_position(v_order, p.kind) + 1];
    if v_next_kind is null then
      update public.meaning_vectors_fill set done = true where singleton;
      return query select 0::bigint, true, false;
    else
      update public.meaning_vectors_fill set kind = v_next_kind, id = '' where singleton;
      return query select 0::bigint, false, false;
    end if;
    return;
  end if;
  select array_agg(e.kind order by e.kind, e.id), array_agg(e.id order by e.kind, e.id)
    into v_valid_kinds, v_valid_ids
    from unnest(v_kinds, v_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null;
  -- Each owner's key is tried until one is refused: the batch then ends, and a writer that came
  -- later waits for the copy to commit and then syncs.
  if v_valid_kinds is not null then
    select o.kind || '/' || o.owner into v_refused from (
      select distinct k.kind, split_part(k.id, '#', 1) as owner
        from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    ) o
     where not pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || o.kind || '/' || o.owner, 0))
     limit 1;
    if v_refused is not null then
      raise exception 'meaning vector fill span has a key a writer holds'
        using errcode = '55P03', detail = v_refused;
    end if;
  end if;
  perform public.meaning_vectors_queue_owner_awaiting(a.kind, a.owner, a.project_key)
    from (
      select distinct e.kind, case when e.kind = 'issue' then e.id else split_part(e.id, '#', 1) end as owner, o.project_key
        from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
        join public.embeddings e on e.kind = k.kind and e.id = k.id
        cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
       where e.embedding is not null and e.model is not null
         and not public.meaning_vectors_partition_attached(o.project_key)
    ) a;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.embedding is not null and e.model is not null
     and public.meaning_vectors_partition_attached(o.project_key)
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
  get diagnostics v_written = row_count;
  update public.meaning_vectors_fill
     set kind = v_kinds[array_length(v_kinds, 1)], id = v_ids[array_length(v_ids, 1)]
   where singleton;
  return query select v_written, false, false;
end;
$$;

create or replace function public.meaning_vectors_repair_owner(p_kind text, p_owner text) returns void
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_kinds text[];
  v_ids text[];
  v_metadata record;
  v_projects text[];
begin
  if not pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || p_kind || '/' || p_owner, 0)) then
    raise exception 'meaning vector owner %/% is held by a writer or the fill', p_kind, p_owner
      using errcode = '55P03', detail = p_kind || '/' || p_owner;
  end if;
  select array_agg(s.kind order by s.kind, s.id), array_agg(s.id order by s.kind, s.id)
    into v_kinds, v_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
              or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
    ) s;
  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);
  if not found then
    delete from public.meaning_vectors where kind = p_kind and owner_id = v_owner;
    return;
  end if;
  if not public.meaning_vectors_partition_attached(v_metadata.project_key) then
    raise exception 'meaning vector owner %/% waits for the partition of project %', p_kind, p_owner, v_metadata.project_key
      using errcode = '55P03', detail = p_kind || '/' || p_owner;
  end if;
  v_projects := public.meaning_vectors_attached_projects();
  delete from public.meaning_vectors v
   where v.project_key = any(v_projects) and v.kind = p_kind and v.owner_id = v_owner
     and (v.project_key is distinct from v_metadata.project_key or not exists (
       select 1 from public.embeddings e
        where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
     ));
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select v_metadata.project_key, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_kinds, v_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
end;
$$;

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
