-- Each project has its own HNSW graph. The full vector keeps the type's default storage.
-- The graph indexes embedding_prefix, a plain stored column: PostgreSQL treats a concurrent
-- build of an index on an expression as unsafe, and every other concurrent index build in the
-- database then waits for it to end; a build on plain columns does not hold them up.
create table public.meaning_vectors (
  project_key text not null,
  kind text not null,
  id text not null,
  owner_id text not null,
  author_kind text,
  model text not null,
  embedding public.halfvec(1536) not null,
  embedding_prefix public.halfvec(1024) not null
    generated always as (public.subvector(embedding, 1, 1024)::public.halfvec(1024)) stored,
  primary key (project_key, kind, id)
) partition by list (project_key);
create index meaning_vectors_owner_idx on public.meaning_vectors (kind, owner_id);
create index meaning_vectors_id_idx on public.meaning_vectors (kind, id);

create table public.meaning_vectors_owner_repairs (
  id bigint generated always as identity primary key,
  kind text not null,
  owner_id text not null,
  queued_at timestamptz not null default clock_timestamp(),
  seen_at timestamptz
);
create index meaning_vectors_owner_repairs_seen_idx
  on public.meaning_vectors_owner_repairs (seen_at, id);
create function public.meaning_vectors_partition_name(p_key text) returns text
language sql immutable strict parallel safe as $$
  select 'meaning_vectors_p_' || pg_catalog.lower(p_key)
$$;
create table public.meaning_vectors_default partition of public.meaning_vectors default;

-- Projects acquire their partitions in the background, not in their insert transaction.

-- Window IDs use an owner key followed by # and a block ID; issue IDs are whole keys.
create function public.meaning_vectors_owner(p_kind text, p_id text)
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

-- p_label is the project the source row's project_key named before this write, where an older
-- copy most likely sits. The deletes read only the partitions they name: a copy in any other
-- partition belongs to an owner whose project changed, and that change queued an owner repair,
-- which removes it. Each partition is named by a scalar, and the function plans every statement
-- with its values (force_custom_plan), so PostgreSQL prunes the other partitions at plan time and
-- takes no lock on them; a generic plan would lock every partition before pruning them.
create function public.meaning_vectors_sync(p_kind text, p_id text, p_label text) returns void
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_project text;
  v_owner_project text;
begin
  if p_kind not in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') then
    return;
  end if;
  -- The fill holds the owner's key exclusively while copying its sources. Writers hold it in
  -- shared mode so they never wait on each other through this key after locking source rows.
  -- A transaction rewriting a document holds one key, not one per window.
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
    if v_owner_project is not null then
      delete from public.meaning_vectors where project_key = v_owner_project and kind = p_kind and id = p_id;
    end if;
    if p_label is distinct from v_owner_project and p_label is not null then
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
  if p_label is distinct from v_project and p_label is not null then
    delete from public.meaning_vectors where project_key = p_label and kind = p_kind and id = p_id;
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

create function public.meaning_vectors_embedding_insert() returns trigger
language plpgsql as $$
begin
  perform public.meaning_vectors_sync(new.kind, new.id, new.project_key);
  return new;
end;
$$;
create function public.meaning_vectors_embedding_update() returns trigger
language plpgsql as $$
begin
  if (old.kind, old.id) is distinct from (new.kind, new.id) then
    perform public.meaning_vectors_sync(old.kind, old.id, old.project_key);
  end if;
  perform public.meaning_vectors_sync(new.kind, new.id, old.project_key);
  return new;
end;
$$;
-- meaning_vectors_embedding_delete_stmt handles all deleted rows in one pass rather than calling
-- meaning_vectors_sync once per row. It takes each distinct owner's advisory key in shared mode,
-- then deletes copies one partition at a time: each owner's current project (the same joins
-- meaning_vectors_owner makes, set-based over the transition table), and each project a deleted
-- row's project_key names, where an older copy sits when its owner is hidden or moved, as the
-- sync's label delete does (a soft-deleted comment or message whose windows the same transaction
-- then deletes). force_custom_plan plans each delete with its literal project key, so PostgreSQL
-- prunes to that partition and locks no other. A statement that deletes no embedded row of the
-- five kinds returns at once, whatever its isolation level. It takes one advisory lock per distinct
-- owner, not per row, and runs one delete per partition named by an owner's current project or a
-- deleted row's project_key. A statement that deletes a source and inserts it again with a vector
-- (a data-modifying CTE) leaves an embedded row under the deleted (kind, id) when this trigger
-- runs: it queues that owner's repair, as the per-row sync did; for an ordinary delete the row is
-- gone and nothing is queued. The body holds no comment, so a down file that restores it through
-- pgmigrate.Statements, which blanks comments, restores it as it stands
-- (TestEveryDownFileRestoresTheSchemaBeforeItsUp).
create function public.meaning_vectors_embedding_delete_stmt() returns trigger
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
  for v_owner in
    select distinct d.kind, split_part(d.id, '#', 1) as owner
      from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null
  loop
    perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || v_owner.kind || '/' || v_owner.owner, 0));
  end loop;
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
-- meaning_vectors_embedding_clear_stmt removes the copies of every row an UPDATE statement left
-- without a vector (embedded before: embedding and model set; after: either one null), in one
-- pass, as meaning_vectors_embedding_delete_stmt does for deletes: from each owner's current
-- project and from each project a cleared row's previous project_key names. PostgreSQL allows no
-- column list on a trigger with transition tables, so it runs after every UPDATE of embeddings and
-- returns at once when the statement cleared no vector of the five kinds; the per-row update
-- trigger handles writes that set or change a vector. The cleared rows still hold their row locks
-- when this runs, so no other writer can set a vector on them before the statement commits.
create function public.meaning_vectors_embedding_clear_stmt() returns trigger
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
  -- project_key.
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
create function public.meaning_vectors_embedding_truncate() returns trigger
language plpgsql as $$
begin
  truncate public.meaning_vectors;
  return null;
end;
$$;

-- Owner writes only enqueue work; they never wait on embeddings or vectors.
create function public.meaning_vectors_sync_owner(p_kind text, p_owner text) returns void
language sql as $$
  insert into public.meaning_vectors_owner_repairs (kind, owner_id) values (p_kind, p_owner)
$$;

-- An owner can reappear after an earlier source-miss repair already ran.
create function public.meaning_vectors_queue_owner_if_source(p_kind text, p_owner text) returns void
language sql as $$
  insert into public.meaning_vectors_owner_repairs (kind, owner_id)
  select p_kind, p_owner where exists (
    select 1 from public.embeddings e
     where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
       or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
       and e.embedding is not null and e.model is not null
  )
$$;

-- Copy only the source keys locked here; later inserts are copied by their own trigger.
create function public.meaning_vectors_repair_owner(p_kind text, p_owner text) returns void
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
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
end;
$$;

create function public.meaning_vectors_owner_changed() returns trigger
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
  if tg_table_name = 'issues' then
    v_issue := case when tg_op = 'DELETE' then old.key else new.key end;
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
    v_artifact := case when tg_op = 'DELETE' then old.id else new.id end;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
      return null;
    else
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
    end if;
    if tg_op = 'UPDATE' and old.project_key is not distinct from new.project_key then return null; end if;
    for r in select c.id from public.comments c left join public.issues i on i.key = c.issue_key
              where c.artifact_id = v_artifact and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select k.id from public.asks k left join public.issues i on i.key = k.issue_key
              where coalesce(k.artifact_id, k.block_artifact_id) = v_artifact and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  end if;
  v_id := case when tg_op = 'DELETE' then old.id::text else new.id::text end;
  case tg_table_name
    when 'comments' then
      v_kind := 'comment_block'; v_id := 'comment/' || v_id;
      if tg_op = 'UPDATE' then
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

create table public.meaning_vectors_fill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null,
  paused boolean not null,
  requires_backup boolean not null,
  backup_ref text check (backup_ref ~ '[^[:space:]]'),
  check (not requires_backup or paused or backup_ref is not null)
);
insert into public.meaning_vectors_fill (done, paused, requires_backup)
select not present, present, present
  from (select exists (
    select 1 from public.embeddings
     where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and embedding is not null
  ) as present) s;

create function public.meaning_vectors_fill_batch(p_limit integer)
returns table (written bigint, done boolean, paused boolean)
language plpgsql as $$
declare
  p public.meaning_vectors_fill%rowtype;
  v_kinds text[];
  v_ids text[];
  v_valid_kinds text[];
  v_valid_ids text[];
  v_refused bigint;
  v_next_kind text;
  v_written bigint;
  v_order constant text[] := array['ask_part', 'comment_block', 'document_block', 'issue', 'message_block'];
begin
  if p_limit <= 0 then raise exception 'meaning vector fill batch size must be positive'; end if;
  select * into strict p from public.meaning_vectors_fill where singleton for update;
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
  -- Try each owner's key exclusively, without waiting. Writers hold it shared, so a busy owner
  -- ends the batch at once; a writer arriving later waits until the copy commits and then syncs.
  -- Unlike a source row lock, this does not clear the source page's all-frozen bit.
  if v_valid_kinds is not null then
    select count(*) filter (where not l.held) into v_refused from (
      select pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || o.kind || '/' || o.owner, 0)) as held
        from (select distinct k.kind, split_part(k.id, '#', 1) as owner
                from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)) o
    ) l;
    if v_refused <> 0 then
      raise exception 'meaning vector fill span has a key a writer holds' using errcode = '55P03';
    end if;
  end if;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.embedding is not null and e.model is not null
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
