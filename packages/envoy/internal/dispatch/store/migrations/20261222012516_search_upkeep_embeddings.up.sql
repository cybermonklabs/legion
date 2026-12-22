-- Active vector and queue writes serialize on the source slot before comparing their
-- before and after classes against a fresh snapshot of the other table.
-- Keep the stored-window ages even while a process of the release before serves. This migration
-- installs only the triggers on embeddings; a later one attaches the same function to the queue.
set local lock_timeout = '500ms';

create function public.search_upkeep_embedding_rows() returns trigger
language plpgsql as $$
declare
  v_old_slots int[];
  v_new_slots int[];
  v_old_windows boolean;
  v_new_windows boolean;
  v_queue boolean := tg_table_name = 'embedding_queue';
  v_marking boolean;
  v_changed_kinds text[];
  v_changed_ids text[];
  v_projection text;
  v_rows text;
  v_marks bigint;
begin
  if tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
        case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
        pg_catalog.bool_or(kind <> 'issue')
    into v_old_slots, v_old_windows from old_rows
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
  end if;
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
        case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
        pg_catalog.bool_or(kind <> 'issue')
    into v_new_slots, v_new_windows from new_rows
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
  end if;
  if tg_op <> 'UPDATE' and v_old_slots is null and v_new_slots is null then
    return null;
  end if;
  -- Only interpolate the transition relations that exist for this event and the fixed
  -- projection for this table. No vector or text is copied into the working rows.
  v_projection := $projection$
    kind, id, text_snapshot ~ '[^[:space:]]' as has_text, content_hash, pending_since,
  $projection$ || case when v_queue then
    'dead, false as has_vector, null::text as embedded_hash, null::text as model'
  else
    'false as dead, embedding is not null as has_vector, embedded_hash, model'
  end;
  if tg_op = 'UPDATE' then
    -- Claims, renewals and retries already hold their item rows. If their class and age
    -- inputs stayed the same, do not wait for a slot a text writer took before those rows.
    -- Text is read only as has_text, and vectors only as a null test.
    execute pg_catalog.format($query$
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
               case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
             pg_catalog.bool_or(kind <> 'issue')
      from (
        select kind, id from (
          select %1$s from old_rows
          where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
        ) o full join (
          select %1$s from new_rows
          where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
        ) n using (kind, id)
        where o.kind is null or n.kind is null
          or (o.has_text, o.content_hash, o.pending_since, o.dead, o.has_vector, o.embedded_hash, o.model)
             is distinct from
             (n.has_text, n.content_hash, n.pending_since, n.dead, n.has_vector, n.embedded_hash, n.model)
      ) changed_keys
    $query$, v_projection) into v_changed_kinds, v_changed_ids, v_old_slots, v_old_windows;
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
  if v_marking is not true and not coalesce(v_old_windows, false) and not coalesce(v_new_windows, false) then
    return null;
  end if;

  if tg_op <> 'INSERT' then
    v_rows := 'select -1 as side, ' || v_projection || ' from old_rows';
  end if;
  if tg_op <> 'DELETE' then
    v_rows := coalesce(v_rows || ' union all ', '') || 'select 1 as side, ' || v_projection || ' from new_rows';
  end if;

  -- The volatile function starts this statement after the slot touches complete. Each
  -- transition row replaces only its own side of the effective item; the other side is
  -- input from the unchanged table, including the case where that table has no row.
  execute pg_catalog.format($query$
    with changed as materialized (
      select * from (%s) r
      where r.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
        and ($3::text[] is null or (r.kind, r.id) in (
          select kind, id from unnest($3::text[], $4::text[]) as k(kind, id)))
    ), keys as (
      select distinct kind, id from changed
    ), inputs as (
      select k.kind, k.id, s.side,
             case when $2 then r.content_hash is not null else q.id is not null end as queued,
             case when $2 then r.has_text else q.text_snapshot ~ '[^[:space:]]' end as queue_text,
             case when $2 then r.content_hash else q.content_hash end as queue_hash,
             case when $2 then r.pending_since else q.pending_since end as queue_since,
             coalesce(case when $2 then r.dead else q.dead end, false) as dead,
             case when $2 then e.text_snapshot ~ '[^[:space:]]' else r.has_text end as stored_text,
             case when $2 then e.content_hash else r.content_hash end as stored_hash,
             case when $2 then e.pending_since else r.pending_since end as stored_since,
             coalesce(case when $2 then e.embedding is not null else r.has_vector end, false) as has_vector,
             case when $2 then e.embedded_hash else r.embedded_hash end as embedded_hash,
             case when $2 then e.model else r.model end as model
      from keys k cross join (values (-1), (1)) s(side)
      left join changed r on r.kind = k.kind and r.id = k.id and r.side = s.side
      left join public.embeddings e on $2 and e.kind = k.kind and e.id = k.id
      left join public.embedding_queue q on not $2 and q.kind = k.kind and q.id = k.id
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
    from classes where $1 and kind <> 'issue' and has_text
    group by 2, 3 having pg_catalog.sum(side) <> 0
    union all
    select 'issue_item', n.kind, n.id, null::bigint
    from classes n join classes o on o.kind = n.kind and o.id = n.id and o.side = -1
    where $1 and n.kind = 'issue' and n.side = 1
      and (o.has_text, o.content_hash, o.has_vector, o.embedded_hash, o.model, o.dead, o.waited_since)
          is distinct from (n.has_text, n.content_hash, n.has_vector, n.embedded_hash, n.model, n.dead, n.waited_since)
  $query$, v_rows) using v_marking, v_queue, v_changed_kinds, v_changed_ids;
  get diagnostics v_marks = row_count;
  if v_marks > 0 then
    perform pg_catalog.pg_notify('dispatch_upkeep', '');
  end if;
  return null;
end $$;

create trigger search_upkeep_embeddings_insert after insert on public.embeddings
  referencing new table as new_rows for each statement execute function public.search_upkeep_embedding_rows();
create trigger search_upkeep_embeddings_update after update on public.embeddings
  referencing old table as old_rows new table as new_rows for each statement execute function public.search_upkeep_embedding_rows();
create trigger search_upkeep_embeddings_delete after delete on public.embeddings
  referencing old table as old_rows for each statement execute function public.search_upkeep_embedding_rows();
create trigger search_upkeep_embeddings_truncate after truncate on public.embeddings
  for each statement execute function public.search_upkeep_truncated('document_block', 'comment_block', 'message_block', 'ask_part');
