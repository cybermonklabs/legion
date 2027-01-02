-- 20270102040000_embeddings_vector_by_function.up.sql
--
-- A vector of an embedded text stands twice: in embeddings.embedding and, at half precision, in the row of
-- meaning_vectors. The next release keeps the second alone. Its migration runs while the servers of this
-- release still serve, so a server names the first column in no statement of its own: it stores, compares and
-- copies a vector through the functions below, and a migration can change where they keep it.

-- embeddings_store stores the queued texts of the items named as embedded. Each vector belongs to the item at
-- its place. An item without a vector is a blank text: its row takes the text and no hash, model or time of an
-- embedding, so embedded_hash stands exactly where a vector does.
create function public.embeddings_store(p_kinds text[], p_ids text[], p_vectors text[], p_model text)
  returns table (kind text, id text, content_hash text)
  language sql
as $$
  insert into public.embeddings as e (kind, id, text_snapshot, content_hash, covers, project_key, pending_since,
      embedded_hash, model, embedded_at, embedding)
  select q.kind, q.id, q.text_snapshot, q.content_hash, q.covers, q.project_key, q.pending_since,
         case when v.vector is not null then q.content_hash end,
         case when v.vector is not null then p_model end,
         case when v.vector is not null then now() end,
         v.vector::public.vector
    from unnest(p_kinds, p_ids, p_vectors) as v(kind, id, vector)
    join public.embedding_queue q on q.kind = v.kind and q.id = v.id
  on conflict (kind, id) do update
     set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, covers = excluded.covers,
         project_key = excluded.project_key, pending_since = excluded.pending_since,
         embedded_hash = excluded.embedded_hash, model = excluded.model, embedded_at = excluded.embedded_at,
         embedding = excluded.embedding
  returning e.kind, e.id, e.content_hash
$$;

-- meaning_vectors_owner_differing answers the texts of p_ids, all of one owner, whose copy in meaning_vectors is
-- missing under the owner's project or differs from its text.
create function public.meaning_vectors_owner_differing(p_kind text, p_owner text, p_ids text[]) returns text[]
  language sql stable
as $$
  select coalesce(array_agg(page.id order by page.id), '{}')
    from public.meaning_vectors_owner(p_kind, p_owner) o
   cross join unnest(p_ids) as page(id)
   cross join lateral (
     select e.model, e.embedding from public.embeddings e
      where e.kind = p_kind and e.id = page.id and e.embedding is not null and e.model is not null
      limit 1
   ) e
    left join lateral (
      select v.model, v.embedding, v.owner_id, v.author_kind from public.meaning_vectors v
       where v.project_key = o.project_key and v.kind = p_kind and v.id = page.id
       limit 1
    ) v on true
   where (v.model, v.embedding, v.owner_id, v.author_kind)
         is distinct from (e.model, e.embedding::public.halfvec(1536), o.owner_id, o.author_kind)
$$;

-- meaning_vectors_owner_copy makes the copy of one text of an owner right. Its caller holds the owner's key.
create function public.meaning_vectors_owner_copy(p_kind text, p_owner text, p_id text) returns void
  language sql
as $$
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind, e.model, e.embedding::public.halfvec(1536)
    from public.embeddings e cross join public.meaning_vectors_owner(p_kind, p_owner) o
   where e.kind = p_kind and e.id = p_id and e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding, owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind)
         is distinct from (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind)
$$;
