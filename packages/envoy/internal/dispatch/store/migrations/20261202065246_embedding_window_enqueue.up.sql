-- Map every issue or window owner to the same slot in all writers.
create function public.search_upkeep_slot(p_kind text, p_owner text) returns int
language sql immutable strict parallel safe
return pg_catalog.hashtext(p_kind || ':' || p_owner) & 65535;

-- Touch each slot in numerical order, before looking at an item's other input rows. The
-- physical update makes a repeatable-read writer retry if a competing write passed its snapshot.
-- A slot this transaction updated is already held to commit.
create function public.search_upkeep_touch_slots(p_slots int[]) returns void
language plpgsql as $$
begin
  with locked as materialized (
    select s.slot from public.search_upkeep_window_slots s where s.slot = any(p_slots)
      and s.xmin <> pg_catalog.pg_current_xact_id()::xid
    order by s.slot for no key update
  )
  update public.search_upkeep_window_slots s set touched = s.touched + 1
  from locked where s.slot = locked.slot;
end $$;

-- Queue a changed window without touching its vector. While the old issue enqueue trigger
-- stands, write the release before's queue shape too, so a rollback has all the waiting text.
create function public.embedding_window_enqueue(p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
declare
  v_hash text := pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p_text, 'UTF8')), 'hex');
begin
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot(p_kind, pg_catalog.split_part(p_id, '#', 1))]);

  if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.issues'::pg_catalog.regclass
             and tgname = 'issues_embeddings_enqueue') then
    -- The contract drop locks issues before removing the function. Check again after taking
    -- the relation lock so a concurrent drop cannot pass between the probe and the call.
    lock table public.issues in access share mode;
    if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.issues'::pg_catalog.regclass
               and tgname = 'issues_embeddings_enqueue') then
      perform public.embeddings_enqueue_window(p_kind, p_id, p_text, p_covers);
    end if;
  end if;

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
