-- Each project has its own HNSW graph. The full vector keeps the type's default storage.
create table public.meaning_vectors (
  project_key text not null,
  kind text not null,
  id text not null,
  owner_id text not null,
  author_kind text,
  model text not null,
  embedding public.halfvec(1536) not null,
  primary key (project_key, kind, id)
) partition by list (project_key);
create index meaning_vectors_owner_idx on public.meaning_vectors (kind, owner_id);
create index meaning_vectors_id_idx on public.meaning_vectors (kind, id);

-- Append-only events avoid taking a shared counter-row lock in mixed-project writer batches.
create table public.meaning_vectors_deletions (
  project_key text not null,
  id bigint generated always as identity (cache 256),
  event_xid xid8 not null default pg_current_xact_id(),
  primary key (project_key, id)
);
create table public.meaning_vectors_index_maintenance (
  project_key text primary key,
  vacuum_pending boolean not null default false,
  rebuild_cutoff bigint not null default 0,
  rebuild_in_progress boolean not null default false,
  rebuild_snapshot pg_snapshot,
  old_index_oid oid
);
create function public.meaning_vectors_count_delete() returns trigger
language plpgsql as $$
begin
  if tg_table_name <> 'meaning_vectors_default' then
    insert into public.meaning_vectors_deletions (project_key) values (old.project_key);
  end if;
  return null;
end;
$$;
create function public.meaning_vectors_reset_counts() returns trigger
language plpgsql as $$
begin
  truncate public.meaning_vectors_deletions, public.meaning_vectors_index_maintenance;
  return null;
end;
$$;
create trigger meaning_vectors_count_delete after delete or update on public.meaning_vectors
for each row execute function public.meaning_vectors_count_delete();
create trigger meaning_vectors_reset_counts after truncate on public.meaning_vectors
for each statement execute function public.meaning_vectors_reset_counts();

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

-- The fill never waits for an owner while holding earlier embedding rows.
create function public.meaning_vectors_try_lock_owner(p_kind text, p_id text) returns boolean
language plpgsql as $$
declare
  v_key text := split_part(p_id, '#', 1);
  v_uuid_text text;
  v_uuid uuid;
  v_exists boolean;
begin
  if p_kind = 'issue' then
    select exists(select 1 from public.issues where key = p_id) into v_exists;
    if not v_exists then return true; end if;
    perform 1 from public.issues where key = p_id for share skip locked;
    return found;
  end if;
  v_uuid_text := case when p_kind = 'document_block' then v_key else split_part(v_key, '/', 2) end;
  if v_uuid_text !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    return true;
  end if;
  v_uuid := v_uuid_text::uuid;
  case p_kind
    when 'document_block' then
      select exists(select 1 from public.artifacts where id = v_uuid) into v_exists;
      if not v_exists then return true; end if;
      perform 1 from public.artifacts where id = v_uuid for share skip locked;
    when 'comment_block' then
      select exists(select 1 from public.comments where id = v_uuid) into v_exists;
      if not v_exists then return true; end if;
      perform 1 from public.comments where id = v_uuid for share skip locked;
    when 'message_block' then
      select exists(select 1 from public.messages where id = v_uuid) into v_exists;
      if not v_exists then return true; end if;
      perform 1 from public.messages where id = v_uuid for share skip locked;
    when 'ask_part' then
      select exists(select 1 from public.asks where id = v_uuid) into v_exists;
      if not v_exists then return true; end if;
      perform 1 from public.asks where id = v_uuid for share skip locked;
    else return true;
  end case;
  return found;
end;
$$;

create function public.meaning_vectors_sync(p_kind text, p_id text) returns void
language plpgsql as $$
declare v_project text;
begin
  select o.project_key into v_project
    from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.kind = p_kind and e.id = p_id and e.embedding is not null and e.model is not null;
  delete from public.meaning_vectors
   where kind = p_kind and id = p_id and project_key is distinct from v_project;
  if v_project is null then return; end if;
  delete from public.meaning_vectors v using public.embeddings e
   where v.project_key = v_project and v.kind = p_kind and v.id = p_id
     and e.kind = p_kind and e.id = p_id
     and (v.model, v.embedding) is distinct from (e.model, e.embedding::public.halfvec(1536));
  insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.kind = p_kind and e.id = p_id and e.embedding is not null and e.model is not null
     and not exists (select 1 from public.meaning_vectors v where v.project_key = o.project_key and v.kind = e.kind and v.id = e.id)
  on conflict (project_key, kind, id) do nothing;
end;
$$;

create function public.meaning_vectors_embedding_insert() returns trigger
language plpgsql as $$
begin
  perform public.meaning_vectors_sync(new.kind, new.id);
  return new;
end;
$$;
create function public.meaning_vectors_embedding_update() returns trigger
language plpgsql as $$
begin
  if (old.kind, old.id) is distinct from (new.kind, new.id) then
    perform public.meaning_vectors_sync(old.kind, old.id);
  end if;
  perform public.meaning_vectors_sync(new.kind, new.id);
  return new;
end;
$$;
create function public.meaning_vectors_embedding_delete() returns trigger
language plpgsql as $$
begin
  perform public.meaning_vectors_sync(old.kind, old.id);
  return old;
end;
$$;
create function public.meaning_vectors_embedding_truncate() returns trigger
language plpgsql as $$
begin
  truncate public.meaning_vectors;
  return null;
end;
$$;

-- Owner changes never replace a vector copied by a concurrent embedding writer.
create function public.meaning_vectors_sync_owner(p_kind text, p_owner text) returns void
language plpgsql as $$
declare
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_metadata record;
begin
  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);
  if not found then
    delete from public.meaning_vectors where kind = p_kind and owner_id = v_owner;
    return;
  end if;
  delete from public.meaning_vectors v
   where v.kind = p_kind and v.owner_id = v_owner
     and v.project_key is distinct from v_metadata.project_key;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select v_metadata.project_key, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from public.embeddings e
   where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
          or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
     and e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update set author_kind = excluded.author_kind
   where v.author_kind is distinct from excluded.author_kind;
end;
$$;

create function public.meaning_vectors_owner_changed() returns trigger
language plpgsql as $$
declare
  v_id text;
  v_issue text;
  v_artifact uuid;
  v_kind text;
  r record;
begin
  if tg_table_name = 'issues' then
    v_issue := case when tg_op = 'DELETE' then old.key else new.key end;
    perform public.meaning_vectors_sync_owner('issue', v_issue);
    if tg_op = 'UPDATE' and old.project_key is not distinct from new.project_key then return null; end if;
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
    perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
    if tg_op = 'UPDATE' and old.project_key is not distinct from new.project_key then return null; end if;
    for r in select id from public.comments where artifact_id = v_artifact loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select id from public.asks where artifact_id = v_artifact or block_artifact_id = v_artifact loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  end if;
  v_id := case when tg_op = 'DELETE' then old.id::text else new.id::text end;
  case tg_table_name
    when 'comments' then v_kind := 'comment_block'; v_id := 'comment/' || v_id;
    when 'messages' then v_kind := 'message_block'; v_id := 'message/' || v_id;
    when 'asks' then v_kind := 'ask_part'; v_id := 'ask/' || v_id;
  end case;
  perform public.meaning_vectors_sync_owner(v_kind, v_id);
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
  v_locked bigint;
  v_next_kind text;
  v_written bigint;
  v_order constant text[] := array['ask_part', 'comment_block', 'document_block', 'issue', 'message_block'];
  j integer;
begin
  if p_limit <= 0 then raise exception 'meaning vector fill batch size must be positive'; end if;
  select * into strict p from public.meaning_vectors_fill where singleton for update;
  if p.done or p.paused then
    return query select 0::bigint, p.done, p.paused;
    return;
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
  if v_valid_kinds is not null then
    select count(*) into v_locked from (
      select e.kind, e.id from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
      join public.embeddings e on e.kind = k.kind and e.id = k.id
      order by e.kind, e.id for share of e skip locked
    ) locked;
    if v_locked <> array_length(v_valid_kinds, 1) then
      raise exception 'meaning vector fill span has a locked embedding' using errcode = '55P03';
    end if;
    for j in 1..array_length(v_valid_kinds, 1) loop
      if not public.meaning_vectors_try_lock_owner(v_valid_kinds[j], v_valid_ids[j]) then
        raise exception 'meaning vector fill span has a locked owner' using errcode = '55P03';
      end if;
    end loop;
  end if;
  insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do nothing;
  get diagnostics v_written = row_count;
  update public.meaning_vectors_fill
     set kind = v_kinds[array_length(v_kinds, 1)], id = v_ids[array_length(v_ids, 1)]
   where singleton;
  return query select v_written, false, false;
end;
$$;
