-- Queue a changed window without touching its vector.
create function public.enqueue_each_window(p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
declare
  v_hash text := pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p_text, 'UTF8')), 'hex');
begin
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot(p_kind, pg_catalog.split_part(p_id, '#', 1))]);

  if exists (select from public.embeddings where kind = p_kind and id = p_id
             and embedding is not null and embedded_hash = v_hash) then
    delete from public.embedding_queue where kind = p_kind and id = p_id;
  else
    insert into public.embedding_queue as q (kind, id, text_snapshot, content_hash, covers, project_key)
    values (p_kind, p_id, p_text, v_hash, p_covers, public.embeddings_owner_project_key(p_kind, p_id))
    on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = pg_catalog.now(),
        dead = false,
        dead_model = null,
        pending_since = pg_catalog.now()
    where q.content_hash is distinct from excluded.content_hash;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_embeddings', '');
  end if;
end $$;
