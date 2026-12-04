-- The slot every writer of an issue or a window owner takes, and the head's window write: one
-- call for an owner's kept windows, which refs.windowsStatement makes once for each write of an
-- owner's windows. The call touches the owner's slot row once, reads once whether the kept
-- issue enqueue trigger stands, and writes only the windows whose hash changed: in one statement
-- to the release before's shape of embeddings while that trigger stands, then in one statement to
-- embedding_queue. The mark triggers of each table mark each of the two statements, and the old
-- shape goes first, so each table's trigger reads the other as it stood at that step.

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

-- Whether the release before's issue enqueue trigger still stands, so its shape of embeddings
-- is still read: the one probe of pg_trigger a window write makes. It is plpgsql so the planner
-- never inlines it, and a call reads it once.
create function public.search_upkeep_kept_triggers_stand() returns boolean
language plpgsql stable as $$
begin
  return exists (select from pg_catalog.pg_trigger where tgrelid = 'public.issues'::pg_catalog.regclass
                 and tgname = 'issues_embeddings_enqueue');
end $$;

-- Queue the changed windows of one owner without touching their vectors. p_windows is the
-- owner's kept windows, a jsonb array of objects {suffix, text, covers}; the id of each is
-- p_owner || '#' || suffix. The issues lock is taken first and held to commit: the contract drop
-- of issues_embeddings_enqueue waits for it, so it cannot pass between the probe and the writes.
-- While that trigger stands, the windows' old shape is written as embeddings_enqueue_window
-- writes one window, so a rollback has all the waiting text. A window whose stored vector holds
-- its text loses its queue row; every other window's queue row is written where its hash moved.
-- dispatch_embeddings is told once where either write wrote a row.
create function public.embedding_windows_enqueue(p_kind text, p_owner text, p_windows jsonb) returns void
language plpgsql as $$
declare
  v_windows jsonb;
  v_project text;
  v_queued boolean := false;
begin
  lock table public.issues in access share mode;
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot(p_kind, p_owner)]);
  select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
           'id', p_owner || '#' || w.suffix, 'text', w.text, 'covers', w.covers,
           'hash', pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(w.text, 'UTF8')), 'hex')))
  into v_windows
  from pg_catalog.jsonb_to_recordset(p_windows) as w (suffix text, text text, covers text[]);
  if v_windows is null then
    return;
  end if;
  -- A window's project is its owner's (embeddings_owner_project_key reads the id's owner part).
  v_project := public.embeddings_owner_project_key(p_kind, p_owner);

  if public.search_upkeep_kept_triggers_stand() then
    insert into public.embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
    select p_kind, w.id, w.text, w.hash, w.covers, v_project
    from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
    order by w.id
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
    where embeddings.content_hash is distinct from excluded.content_hash;
    v_queued := found;
  end if;

  with windows as materialized (
    select w.id, w.text, w.hash, w.covers,
           exists (select from public.embeddings e where e.kind = p_kind and e.id = w.id
                   and e.embedding is not null and e.embedded_hash = w.hash) as stored
    from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
  ), satisfied as (
    delete from public.embedding_queue q using windows w
    where w.stored and q.kind = p_kind and q.id = w.id
  ), queued as (
    insert into public.embedding_queue as q (kind, id, text_snapshot, content_hash, covers, project_key)
    select p_kind, w.id, w.text, w.hash, w.covers, v_project
    from windows w where not w.stored
    order by w.id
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
    where q.content_hash is distinct from excluded.content_hash
    returning 1
  )
  select v_queued or exists (select from queued) into v_queued;
  if v_queued then
    perform pg_catalog.pg_notify('dispatch_embeddings', '');
  end if;
end $$;
