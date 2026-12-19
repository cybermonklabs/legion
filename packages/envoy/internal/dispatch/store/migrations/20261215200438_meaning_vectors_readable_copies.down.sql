drop function public.meaning_vectors_document_unmarked();
drop function public.meaning_vectors_document_marked();
drop function public.meaning_vectors_owner_hidden();
drop function public.meaning_vectors_delete_copies(text, text, text[], text[]);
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
drop function public.meaning_vectors_owner_copied(text, text);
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
drop function public.meaning_vectors_repair_owner_batch(text, text, integer);
drop function public.meaning_vectors_window_copied(text, text, text, text, public.vector);
alter table public.meaning_vectors_owner_repairs drop column order_at;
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
drop function public.meaning_vectors_want_rebuild(text);
