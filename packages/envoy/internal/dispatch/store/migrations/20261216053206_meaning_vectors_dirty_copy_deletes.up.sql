-- 20261216053206_meaning_vectors_dirty_copy_deletes.up.sql: every delete of a copy whose owner is
-- no longer readable in that copy's partition marks the partition dirty, under the deleting
-- transaction's id, as the owner repair already does (20261215200438).
--
-- meaning_vectors_sync, meaning_vectors_embedding_delete_stmt and meaning_vectors_embedding_clear_stmt
-- (20261212052520) delete a copy from the partition its embeddings row's project_key names, and,
-- for the sync, from every partition, where the owner is hidden or gone. They wrote no dirty row,
-- so such a copy's row carried the xid of a later embeddings write than any dirty row of its
-- partition, and a pass could accept the partition, its VACUUM's cutoff past the dirty rows, while
-- an open snapshot still saw the copy and its graph entry stayed: an embed write after a
-- document's deleted mark, or a soft delete that drops a comment's windows after its issue moved.
-- Each now writes a dirty row for each partition it deletes a copy from whose owner is not, as it
-- is now, of that partition's project (no owner at all included). A delete of a copy whose owner is
-- readable there, a re-embed's replacement or an edit's dropped block, writes none, as before.
--
-- meaning_vectors_owner_hidden (20261215200438) also queues the repairs of the comments and asks an
-- artifact owns when an artifact that is no document on either side moves, which
-- meaning_vectors_artifact_changed, following documents alone, did not.
--
-- This replaces functions alone, so it takes no lock on a table and reads, rewrites or refuses no
-- row. The release before keeps working against these bodies: the dirty table and its columns are
-- 20261215200438's.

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
      with gone as (
        delete from public.meaning_vectors where kind = p_kind and id = p_id returning project_key
      )
      insert into public.meaning_vectors_dirty (project_key) select distinct project_key from gone;
    end if;
    if v_owner_project is not null then
      delete from public.meaning_vectors where project_key = v_owner_project and kind = p_kind and id = p_id;
    end if;
    if p_label is distinct from v_owner_project and p_label is not null then
      with gone as (
        delete from public.meaning_vectors where project_key = p_label and kind = p_kind and id = p_id returning project_key
      )
      insert into public.meaning_vectors_dirty (project_key) select distinct project_key from gone;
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
    with gone as (
      delete from public.meaning_vectors where project_key = p_label and kind = p_kind and id = p_id returning project_key
    )
    insert into public.meaning_vectors_dirty (project_key) select distinct project_key from gone;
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
    with gone as (
      delete from public.meaning_vectors v
       using (
         select d.kind, d.id, o.project_key as owner_project
           from deleted d
           left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
          where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
            and d.embedding is not null
            and (o.project_key = v_project or d.project_key = v_project)
       ) s
       where v.kind = s.kind and v.id = s.id and v.project_key = v_project
      returning v.project_key, s.owner_project
    )
    insert into public.meaning_vectors_dirty (project_key)
    select distinct project_key from gone where owner_project is distinct from project_key;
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
    with gone as (
      delete from public.meaning_vectors v
       using (
         select d.kind, d.id, o.project_key as owner_project
           from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
           left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
          where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
            and d.embedding is not null and d.model is not null
            and (n.embedding is null or n.model is null)
            and (o.project_key = v_project or d.project_key = v_project)
       ) s
       where v.kind = s.kind and v.id = s.id and v.project_key = v_project
      returning v.project_key, s.owner_project
    )
    insert into public.meaning_vectors_dirty (project_key)
    select distinct project_key from gone where owner_project is distinct from project_key;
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
      -- meaning_vectors_artifact_changed follows a document's project alone, so a move of an
      -- artifact that is no document on either side queues no repair for the comments and asks it
      -- owns (those of no issue); queue them here, as that trigger does for a document.
      if tg_op = 'UPDATE' and old.project_key is distinct from new.project_key
         and old.kind is distinct from 'doc' and new.kind is distinct from 'doc' then
        perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || c.id::text)
           from public.comments c left join public.issues i on i.key = c.issue_key
          where c.artifact_id = new.id and i.project_key is null;
        perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || k.id::text)
           from public.asks k left join public.issues i on i.key = k.issue_key
          where (k.artifact_id = new.id or (k.artifact_id is null and k.block_artifact_id = new.id))
            and i.project_key is null;
      end if;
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
