-- 20270102040500_embeddings_hash_says_vector.up.sql
--
-- embedded_hash and model stand in a row of embeddings exactly where its vector does, and the next release keeps
-- no vector in that table. So the functions below ask embedded_hash whether a text has a vector, and not
-- embedding. Servers of the release before also give a blank text a hash and a model, without a vector. Each count
-- leaves blank texts out, and the pass over vectors of another model clears such a row as it clears a vector.
--
-- search_coverage_count_embeddings and search_coverage_issue_refresh still ask embedding. They belong to the older
-- upkeep, which a server drops once the newer one counts, so this file must not make them again.

CREATE OR REPLACE FUNCTION public.embedding_windows_enqueue(p_kind text, p_owner text, p_windows jsonb)
 RETURNS void
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET enable_seqscan TO 'off'
AS $function$
declare
  v_windows jsonb;
  v_project text;
  v_kept boolean;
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
  v_project := public.embeddings_owner_project_key(p_kind, p_owner);

  v_kept := public.search_upkeep_kept_triggers_stand();
  if v_kept then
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

  update public.embeddings e
  set text_snapshot = w.text,
      content_hash = w.hash,
      covers = w.covers,
      project_key = v_project,
      pending_since = case when e.content_hash = w.hash then e.pending_since else pg_catalog.now() end
  from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
  where e.kind = p_kind and e.id = w.id
    and ((v_kept and e.content_hash = w.hash) or e.embedded_hash = w.hash)
    and (e.text_snapshot, e.content_hash, e.covers) is distinct from (w.text, w.hash, w.covers);
  update public.embedding_queue q
  set covers = w.covers
  from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
  where q.kind = p_kind and q.id = w.id and q.content_hash = w.hash and q.covers is distinct from w.covers;

  with windows as materialized (
    select w.id, w.text, w.hash, w.covers,
           exists (select from public.embeddings e where e.kind = p_kind and e.id = w.id
                   and e.embedded_hash = w.hash) as stored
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
end $function$;

CREATE OR REPLACE FUNCTION public.meaning_vectors_queue_owner_if_source(p_kind text, p_owner text)
 RETURNS void
 LANGUAGE sql
AS $function$
  insert into public.meaning_vectors_owner_repairs (kind, owner_id)
  select p_kind, p_owner where exists (
    select 1 from public.embeddings e
     where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
       or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
       and e.embedded_hash is not null and e.model is not null
  )
$function$;

CREATE OR REPLACE FUNCTION public.meaning_vectors_set_repeats(p_project text, p_owner_id text, p_owner_lo text, p_owner_hi text)
 RETURNS bigint
 LANGUAGE plpgsql
 SET plan_cache_mode TO 'force_custom_plan'
AS $function$
declare
  v_changed bigint;
begin
  with changed as materialized (
    select r.kind, r.id, r.owner_id, r.repeat
      from (
        select m.kind, m.id, m.owner_id, m.text_repeat,
               coalesce(c.current and count(*) filter (where c.current) over (
                 partition by m.kind, m.owner_id, m.model, e.content_hash order by m.id
                 rows between unbounded preceding and current row) > 1, false) as repeat
          from public.meaning_vectors m
          join public.embeddings e on e.kind = m.kind and e.id = m.id
          cross join lateral (select e.embedded_hash = e.content_hash and e.model = m.model as current) c
         where m.project_key = p_project and m.kind in ('document_block', 'comment_block')
           and (p_owner_id is null or m.owner_id = p_owner_id)
           and (p_owner_lo is null or (m.owner_id >= p_owner_lo and (p_owner_hi is null or m.owner_id < p_owner_hi)))
      ) r
     where r.text_repeat is distinct from r.repeat
  ), owners as materialized (
    select o.kind, o.owner_id,
           pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || o.kind || '/' || o.owner_key, 0)) as held
      from (select distinct kind, owner_id, split_part(id, '#', 1) as owner_key from changed) o
  ), busy as (
    insert into public.meaning_vectors_repeat_queue (project_key, kind, owner_id)
    select p_project, o.kind, o.owner_id from owners o where not o.held
  )
  update public.meaning_vectors v set text_repeat = c.repeat
    from changed c join owners o on o.kind = c.kind and o.owner_id = c.owner_id
   where o.held and v.project_key = p_project and v.kind = c.kind and v.id = c.id;
  get diagnostics v_changed = row_count;
  return v_changed;
end;
$function$;

CREATE OR REPLACE FUNCTION public.meaning_vectors_embedding_clear_stmt()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET plan_cache_mode TO 'force_custom_plan'
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  v_owner record;
  v_project text;
begin
  if not exists (
    select 1 from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedded_hash is not null and d.model is not null
       and (n.embedded_hash is null or n.model is null)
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
       and d.embedded_hash is not null and d.model is not null
       and (n.embedded_hash is null or n.model is null)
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
       and d.embedded_hash is not null and d.model is not null
       and (n.embedded_hash is null or n.model is null)
    union
    select d.project_key
      from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedded_hash is not null and d.model is not null
       and (n.embedded_hash is null or n.model is null)
       and d.project_key is not null
  loop
    delete from public.meaning_vectors v
     using (
       select d.kind, d.id
         from old_rows d join new_rows n on n.kind = d.kind and n.id = d.id
         left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
        where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
          and d.embedded_hash is not null and d.model is not null
          and (n.embedded_hash is null or n.model is null)
          and (o.project_key = v_project or d.project_key = v_project)
     ) s
     where v.kind = s.kind and v.id = s.id and v.project_key = v_project;
  end loop;
  return null;
end;
$function$;

CREATE OR REPLACE FUNCTION public.meaning_vectors_embedding_delete_stmt()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET plan_cache_mode TO 'force_custom_plan'
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  v_owner record;
  v_project text;
begin
  if not exists (
    select 1 from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedded_hash is not null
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
       and d.embedded_hash is not null
  loop
    perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || v_owner.kind || '/' || v_owner.owner, 0));
  end loop;
  -- One delete per partition named by an owner's current project or a deleted row's project_key.
  for v_project in
    select o.project_key
      from deleted d
     cross join lateral public.meaning_vectors_owner(d.kind, d.id) o
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedded_hash is not null
    union
    select d.project_key
      from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedded_hash is not null and d.project_key is not null
  loop
    delete from public.meaning_vectors v
     using (
       select d.kind, d.id
         from deleted d
         left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
        where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
          and d.embedded_hash is not null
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
     and d.embedded_hash is not null
     and exists (
       select 1 from public.embeddings e
        where e.kind = d.kind and e.id = d.id
          and e.embedded_hash is not null and e.model is not null
     )
  on conflict do nothing;
  return null;
end;
$function$;

CREATE OR REPLACE FUNCTION public.search_upkeep_embedding_rows()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  v_old_slots int[];
  v_new_slots int[];
  v_old_windows boolean;
  v_new_windows boolean;
  v_queue boolean := tg_table_name = 'embedding_queue';
  v_marking boolean;
  v_changed_kinds text[];
  v_changed_ids text[];
  -- Each side's working rows, one array a column, aligned by position.
  v_old_kind text[];
  v_old_id text[];
  v_old_has_text boolean[];
  v_old_hash text[];
  v_old_since timestamptz[];
  v_old_dead boolean[];
  v_old_has_vector boolean[];
  v_old_embedded text[];
  v_old_model text[];
  v_new_kind text[];
  v_new_id text[];
  v_new_has_text boolean[];
  v_new_hash text[];
  v_new_since timestamptz[];
  v_new_dead boolean[];
  v_new_has_vector boolean[];
  v_new_embedded text[];
  v_new_model text[];
  v_marks bigint;
begin
  if tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
        case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
        pg_catalog.bool_or(kind <> 'issue'), pg_catalog.array_agg(id)
    into v_old_slots, v_old_windows, v_changed_ids from old_rows
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
  end if;
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
        case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
        pg_catalog.bool_or(kind <> 'issue'), pg_catalog.array_agg(id)
    into v_new_slots, v_new_windows, v_changed_ids from new_rows
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
  end if;
  if tg_op <> 'UPDATE' and v_old_slots is null and v_new_slots is null then
    return null;
  end if;
  -- Each statement below is static, so its plan is cached across firings. Each transition
  -- relation is read only in a branch of an event that has it, and is reduced to the same working
  -- columns for both tables, all aggregated by one statement so the arrays stay aligned. No
  -- vector or text is copied into the working rows.
  if tg_op = 'UPDATE' then
    if v_queue then
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(dead),
             pg_catalog.array_agg(false), pg_catalog.array_agg(null::text), pg_catalog.array_agg(null::text)
      into v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
           v_old_has_vector, v_old_embedded, v_old_model
      from old_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(dead),
             pg_catalog.array_agg(false), pg_catalog.array_agg(null::text), pg_catalog.array_agg(null::text)
      into v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
           v_new_has_vector, v_new_embedded, v_new_model
      from new_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    else
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(false),
             pg_catalog.array_agg(embedded_hash is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
      into v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
           v_old_has_vector, v_old_embedded, v_old_model
      from old_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(false),
             pg_catalog.array_agg(embedded_hash is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
      into v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
           v_new_has_vector, v_new_embedded, v_new_model
      from new_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    end if;
    -- Claims, renewals and retries already hold their item rows. If their class and age
    -- inputs stayed the same, do not wait for a slot a text writer took before those rows.
    -- Text is read only as has_text, and vectors only as a null test.
    select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
           pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
             case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
           pg_catalog.bool_or(kind <> 'issue')
    into v_changed_kinds, v_changed_ids, v_old_slots, v_old_windows
    from (
      select kind, id
      from unnest(v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
          v_old_has_vector, v_old_embedded, v_old_model)
        as o(kind, id, has_text, content_hash, pending_since, dead, has_vector, embedded_hash, model)
      full join unnest(v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
          v_new_has_vector, v_new_embedded, v_new_model)
        as n(kind, id, has_text, content_hash, pending_since, dead, has_vector, embedded_hash, model)
        using (kind, id)
      where o.kind is null or n.kind is null
        or (o.has_text, o.content_hash, o.pending_since, o.dead, o.has_vector, o.embedded_hash, o.model)
           is distinct from
           (n.has_text, n.content_hash, n.pending_since, n.dead, n.has_vector, n.embedded_hash, n.model)
    ) changed_keys;
    if v_changed_kinds is null then
      return null;
    end if;
  end if;
  -- Before activation starts, or while marking is off, queue-only writers are gated
  -- off. A head window writer locks each stored row before its queue row, even on a
  -- no-op upsert, so those row locks already serialize ages against older writers.
  -- Do not make an older writer wait for a slot while it holds those stored rows.
  if coalesce((select marking and (holder is not null or activated_at is not null)
               from public.search_upkeep_state where id), false) then
    perform public.search_upkeep_touch_slots(v_old_slots || v_new_slots);
  end if;
  v_marking := (select marking from public.search_upkeep_state where id);
  if not coalesce(v_old_windows, false) and not coalesce(v_new_windows, false) then
    if v_marking is not true then
      return null;
    end if;
    -- An issue has no window count and no stored-window age, and a mark whose class did not change
    -- adds zero to the counts. Comparing the classes here would cost an issue write far more than
    -- its mark does. A delete from the queue still compares them: the embedder deletes the row of
    -- each issue it stored, which changes no class, and a mark would count toward the reads' bound.
    if not (v_queue and tg_op = 'DELETE') then
      insert into public.search_upkeep_marks (source, kind, key)
      select 'issue_item', 'issue', k.id from pg_catalog.unnest(v_changed_ids) as k(id);
      perform pg_catalog.pg_notify('dispatch_upkeep', '');
      return null;
    end if;
  end if;
  -- An insert or a delete builds its working rows from its one transition relation only past
  -- those returns, which need no working rows; an update built both for its change test.
  if tg_op = 'DELETE' then
    if v_queue then
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(dead),
             pg_catalog.array_agg(false), pg_catalog.array_agg(null::text), pg_catalog.array_agg(null::text)
      into v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
           v_old_has_vector, v_old_embedded, v_old_model
      from old_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    else
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(false),
             pg_catalog.array_agg(embedded_hash is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
      into v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
           v_old_has_vector, v_old_embedded, v_old_model
      from old_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    end if;
  elsif tg_op = 'INSERT' then
    if v_queue then
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(dead),
             pg_catalog.array_agg(false), pg_catalog.array_agg(null::text), pg_catalog.array_agg(null::text)
      into v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
           v_new_has_vector, v_new_embedded, v_new_model
      from new_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    else
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(false),
             pg_catalog.array_agg(embedded_hash is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
      into v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
           v_new_has_vector, v_new_embedded, v_new_model
      from new_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    end if;
  end if;

  -- The volatile function starts this statement after the slot touches complete. Each
  -- transition row replaces only its own side of the effective item; the other side is
  -- input from the unchanged table, including the case where that table has no row.
  with changed as materialized (
    select * from (
      select -1 as side, o.* from unnest(v_old_kind, v_old_id, v_old_has_text, v_old_hash,
          v_old_since, v_old_dead, v_old_has_vector, v_old_embedded, v_old_model)
        as o(kind, id, has_text, content_hash, pending_since, dead, has_vector, embedded_hash, model)
      union all
      select 1 as side, n.* from unnest(v_new_kind, v_new_id, v_new_has_text, v_new_hash,
          v_new_since, v_new_dead, v_new_has_vector, v_new_embedded, v_new_model)
        as n(kind, id, has_text, content_hash, pending_since, dead, has_vector, embedded_hash, model)
    ) r
    where r.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
      and (v_changed_kinds is null or (r.kind, r.id) in (
        select kind, id from unnest(v_changed_kinds, v_changed_ids) as k(kind, id)))
  ), keys as (
    select distinct kind, id from changed
  ), inputs as (
    select k.kind, k.id, s.side,
           case when v_queue then r.content_hash is not null else q.id is not null end as queued,
           case when v_queue then r.has_text else q.text_snapshot ~ '[^[:space:]]' end as queue_text,
           case when v_queue then r.content_hash else q.content_hash end as queue_hash,
           case when v_queue then r.pending_since else q.pending_since end as queue_since,
           coalesce(case when v_queue then r.dead else q.dead end, false) as dead,
           case when v_queue then e.text_snapshot ~ '[^[:space:]]' else r.has_text end as stored_text,
           case when v_queue then e.content_hash else r.content_hash end as stored_hash,
           case when v_queue then e.pending_since else r.pending_since end as stored_since,
           coalesce(case when v_queue then e.embedded_hash is not null else r.has_vector end, false) as has_vector,
           case when v_queue then e.embedded_hash else r.embedded_hash end as embedded_hash,
           case when v_queue then e.model else r.model end as model
    from keys k cross join (values (-1), (1)) s(side)
    left join changed r on r.kind = k.kind and r.id = k.id and r.side = s.side
    left join public.embeddings e on v_queue and e.kind = k.kind and e.id = k.id
    left join public.embedding_queue q on not v_queue and q.kind = k.kind and q.id = k.id
  ), effective as (
    select kind, id, side, queued, stored_since, has_vector, embedded_hash, model, dead,
           coalesce(case when queued then queue_text else stored_text end, false) as has_text,
           case when queued then queue_hash else stored_hash end as content_hash,
           case when queued then queue_since else stored_since end as waited_since
    from inputs
  ), classes as materialized (
    select *, coalesce(has_vector and embedded_hash = content_hash, false) as matched
    from effective
  ), ages as materialized (
    select kind, id, model, coalesce(stored_since, pg_catalog.now()) as written_at,
           has_text and matched and not queued as keep
    from classes where side = 1 and kind <> 'issue'
  ), remove_ages as (
    delete from public.search_upkeep_window_ages a using ages s
    where a.kind = s.kind and a.id = s.id and not s.keep
  ), keep_ages as (
    insert into public.search_upkeep_window_ages as a (kind, id, model, written_at)
    select kind, id, model, written_at from ages where keep order by kind, id
    on conflict (kind, id) do update set model = excluded.model, written_at = excluded.written_at
    where (a.model, a.written_at) is distinct from (excluded.model, excluded.written_at)
  )
  insert into public.search_upkeep_marks (source, kind, key, items)
  select 'window', kind,
         pg_catalog.jsonb_build_array(case when matched then coalesce(model, '') else '' end, matched, dead)::text,
         pg_catalog.sum(side)
  from classes where v_marking and kind <> 'issue' and has_text
  group by 2, 3 having pg_catalog.sum(side) <> 0
  union all
  select 'issue_item', n.kind, n.id, null::bigint
  from classes n join classes o on o.kind = n.kind and o.id = n.id and o.side = -1
  where v_marking and n.kind = 'issue' and n.side = 1
    and (o.has_text, o.content_hash, o.has_vector, o.embedded_hash, o.model, o.dead, o.waited_since)
        is distinct from (n.has_text, n.content_hash, n.has_vector, n.embedded_hash, n.model, n.dead, n.waited_since);
  get diagnostics v_marks = row_count;
  if v_marks > 0 then
    perform pg_catalog.pg_notify('dispatch_upkeep', '');
  end if;
  return null;
end $function$;

CREATE OR REPLACE FUNCTION public.search_upkeep_issue_classes(p_keys text[])
 RETURNS TABLE(key text, has_text boolean, matched boolean, model text, dead boolean, waited_since timestamp with time zone)
 LANGUAGE sql
 STABLE
AS $function$
  select i.key, src.body ~ '[^[:space:]]',
         m.matched, case when m.matched then coalesce(e.model, '') else '' end,
         coalesce(q.dead, false), greatest(i.created_at, coalesce(q.pending_since, e.pending_since))
  from (
    select i.key, i.title, i.created_at from public.issues i where p_keys is null
    union all
    select i.key, i.title, i.created_at
    from (select distinct k.key from pg_catalog.unnest(p_keys) as k(key)) keys
    cross join lateral (
      select i.key, i.title, i.created_at from public.issues i where i.key = keys.key
      offset 0
    ) i
  ) i
  cross join lateral (
    select public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) as body
    offset 0
  ) src
  cross join lateral (
    select pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(src.body, 'UTF8')), 'hex') as hash
    offset 0
  ) h
  left join public.embeddings e on e.kind = 'issue' and e.id = i.key
  left join public.embedding_queue q on q.kind = 'issue' and q.id = i.key and q.content_hash = h.hash
  cross join lateral (
    select coalesce(e.embedded_hash = h.hash, false) as matched
  ) m
$function$;

-- Older releases embedded whole texts under these kinds. No search reads them, and no vector stands for the last
-- of them in meaning_vectors, so they would be the only rows with a hash and without a vector.
delete from public.embeddings where kind in ('document', 'comment', 'ask', 'message');
