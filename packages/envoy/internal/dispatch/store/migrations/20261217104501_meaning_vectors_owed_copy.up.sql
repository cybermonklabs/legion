-- 20261217104501_meaning_vectors_owed_copy.up.sql - a transaction that sets
-- dispatch.meaning_vectors_copy to 'repair' writes no meaning vector copy: the vector triggers'
-- sync queues the owner's repair in its place, which the maintenance pass runs once the
-- transaction has committed.
--
-- Why. The embedding queue's owed issue write (internal/dispatch/embedqueue, writeOwed) writes an
-- issue's row of embeddings with its text and its vector in one statement, its own transaction.
-- The row's new version enters embeddings_cosine and embeddings_cosine_issue, and the per-row sync
-- (20261212052520, latest body 20261216010614) then wrote the issue's copy into its project's
-- partition of meaning_vectors, a third HNSW insert. pgvector checks for no interrupt while it
-- searches a graph and inserts into it, so no timer ends those inserts, and on a cold cache the
-- statement with all three ran 5.0 to 6.05 s.
--
-- What changes. meaning_vectors_sync is the body of 20261216010614 but for one test after it takes
-- the owner's key in shared mode and checks the isolation level: where the transaction-local
-- setting dispatch.meaning_vectors_copy is 'repair', it queues the owner's repair
-- (meaning_vectors_queue_owner_awaiting, with no project to wait for, which queues nothing where
-- an entry not yet observed already names the owner) and returns, writing and deleting no copy.
-- The owner repair (store.RepairMeaningVectorOwners) deletes the owner's copies that its sources
-- no longer hold, in other projects' partitions too, and writes a copy of each source holding a
-- vector, each copy a transaction of its own under the 5 s rule; no search reads meaning_vectors,
-- so the copy's lag changes no answer. The owed write sets the setting (owedWriteBoundSetting);
-- every other writer leaves it unset, and its sync is as before.
--
-- During a roll. The release before this one calls this same body with the same arguments and
-- never sets the setting, so its writes copy as they did. A process of this release whose owed
-- write runs beside that release's repair waits for nothing: the write tries the owner's key in
-- its statement (store.MeaningVectorOwnerTry) and leaves a busy owner owed. An image rollback
-- needs no schema rollback: a release before this one never sets the setting.
--
-- What it costs to apply. One create or replace function, which writes pg_proc and runs no body;
-- no table is locked or rewritten.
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
  if current_setting('dispatch.meaning_vectors_copy', true) = 'repair' then
    perform public.meaning_vectors_queue_owner_awaiting(p_kind, case when p_kind = 'issue' then p_id else split_part(p_id, '#', 1) end, null);
    return;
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
