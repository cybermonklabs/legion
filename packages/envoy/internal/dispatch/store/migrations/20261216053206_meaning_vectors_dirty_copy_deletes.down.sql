create or replace function public.meaning_vectors_sync(p_kind text, p_id text, p_label text) returns void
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

create or replace function public.meaning_vectors_owner_hidden() returns trigger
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
