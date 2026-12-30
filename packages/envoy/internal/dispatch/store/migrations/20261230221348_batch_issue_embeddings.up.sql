-- Enqueue issue embeddings in one write per insert statement so coverage and upkeep see a batch.
-- Trigger replacement takes SHARE ROW EXCLUSIVE. Let the migration retry before a
-- writer holding the other table can run into PostgreSQL's deadlock detector.
set local lock_timeout = '500ms';

create function public.embeddings_enqueue_issues(issue_keys text[], titles text[]) returns void
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  if issue_keys is null then
    return;
  end if;

  with content as materialized (
    select r.key, public.issue_embedding_text(r.title, public.issue_embedding_spec(r.key)) as text, r.position
    from unnest(issue_keys, titles) with ordinality as r(key, title, position)
  )
  insert into public.embeddings (kind, id, text_snapshot, content_hash, project_key)
  select 'issue', c.key, c.text, encode(sha256(convert_to(c.text, 'UTF8')), 'hex'),
         public.embeddings_owner_project_key('issue', c.key)
  from content c
  order by c.position
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_notify('dispatch_embeddings', '');
  end if;
end $$;
revoke all on function public.embeddings_enqueue_issues(text[], text[]) from public;

create function public.embeddings_enqueue_inserted_issues() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  issue_keys text[];
  titles text[];
begin
  select array_agg(r.key), array_agg(r.title)
  into issue_keys, titles
  from new_issues r where r.key <> 'CORE-3';
  perform public.embeddings_enqueue_issues(issue_keys, titles);

  -- A recreated issue can already have an embedding with the right hash. Its upsert then
  -- changes no embedding row, but the new issue still needs coverage.
  perform public.search_coverage_issue_refresh(r.key)
  from unnest(issue_keys) as r(key);
  return null;
end $$;
revoke all on function public.embeddings_enqueue_inserted_issues() from public;

create function public.embeddings_enqueue_inserted_issue_specs() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  locked_keys text[];
  locked_titles text[];
  locked_artifacts uuid[];
  inserted_numbers integer[];
  inserted_positions bigint[];
  issue_keys text[];
  titles text[];
begin
  -- A title writer takes this lock before it enqueues. Check for a newer version after
  -- acquiring the locks so a waited-for commit is visible.
  select array_agg(w.key), array_agg(w.title), array_agg(w.artifact_id), array_agg(w.number), array_agg(w.position)
  into locked_keys, locked_titles, locked_artifacts, inserted_numbers, inserted_positions
  from (
    select i.key, i.title, r.artifact_id, r.number, r.position
    from (
      select distinct on (artifact_id) artifact_id, number, position
      from (select artifact_id, number, row_number() over () as position from new_versions) written
      order by artifact_id, number desc
    ) r
    join public.artifacts a on a.id = r.artifact_id and a.is_primary
    join public.issues i on i.key = a.issue_key
    order by i.key
    for no key update of i
  ) w;
  if locked_keys is null then
    return null;
  end if;

  select array_agg(r.key order by r.position), array_agg(r.title order by r.position)
  into issue_keys, titles
  from unnest(locked_keys, locked_titles, locked_artifacts, inserted_numbers, inserted_positions)
    as r(key, title, artifact_id, number, position)
  where not exists (
    select 1 from public.artifact_versions v
    where v.artifact_id = r.artifact_id and v.number > r.number
  );
  perform public.embeddings_enqueue_issues(issue_keys, titles);

  -- Two enqueues in one transaction can change the content hash without changing
  -- pending_since. Refresh coverage after the batch even if its embedding trigger skipped it.
  perform public.search_coverage_issue_refresh(r.key)
  from unnest(locked_keys) as r(key);
  return null;
end $$;
revoke all on function public.embeddings_enqueue_inserted_issue_specs() from public;

-- PostgreSQL does not allow UPDATE OF with transition tables. Leave title writes, including
-- statements that set title to itself, on their column-specific trigger.
create or replace trigger issues_embeddings_enqueue after update of title on public.issues
  for each row execute function public.embeddings_enqueue_issue();

create or replace trigger search_coverage_issues_rows after delete or update of title, created_at on public.issues
  for each row execute function public.search_coverage_issues_refresh();

create trigger issues_embeddings_enqueue_insert after insert on public.issues
  referencing new table as new_issues
  for each statement execute function public.embeddings_enqueue_inserted_issues();

create or replace trigger artifact_versions_issue_embeddings_enqueue after insert on public.artifact_versions
  referencing new table as new_versions
  for each statement execute function public.embeddings_enqueue_inserted_issue_specs();

create or replace trigger search_coverage_artifact_versions_rows after delete or update of markdown
  on public.artifact_versions for each row execute function public.search_coverage_artifact_versions_refresh();

create or replace function public.search_upkeep_embedding_rows() returns trigger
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
        pg_catalog.bool_or(kind <> 'issue'), pg_catalog.array_agg(id order by position)
    into v_new_slots, v_new_windows, v_changed_ids
    from (select kind, id, row_number() over () as position from new_rows) written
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
             pg_catalog.array_agg(embedding is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
      into v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
           v_old_has_vector, v_old_embedded, v_old_model
      from old_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
      select pg_catalog.array_agg(kind), pg_catalog.array_agg(id),
             pg_catalog.array_agg(text_snapshot ~ '[^[:space:]]'), pg_catalog.array_agg(content_hash),
             pg_catalog.array_agg(pending_since), pg_catalog.array_agg(false),
             pg_catalog.array_agg(embedding is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
      into v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
           v_new_has_vector, v_new_embedded, v_new_model
      from new_rows
      where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
    end if;
    -- Claims, renewals and retries already hold their item rows. If their class and age
    -- inputs stayed the same, do not wait for a slot a text writer took before those rows.
    -- Text is read only as has_text, and vectors only as a null test.
    select pg_catalog.array_agg(kind order by position), pg_catalog.array_agg(id order by position),
           pg_catalog.array_agg(distinct public.search_upkeep_slot(kind,
             case when kind = 'issue' then id else pg_catalog.split_part(id, '#', 1) end)),
           pg_catalog.bool_or(kind <> 'issue')
    into v_changed_kinds, v_changed_ids, v_old_slots, v_old_windows
    from (
      select kind, id, coalesce(n.position, o.position) as position
      from unnest(v_old_kind, v_old_id, v_old_has_text, v_old_hash, v_old_since, v_old_dead,
          v_old_has_vector, v_old_embedded, v_old_model) with ordinality
        as o(kind, id, has_text, content_hash, pending_since, dead, has_vector, embedded_hash, model, position)
      full join unnest(v_new_kind, v_new_id, v_new_has_text, v_new_hash, v_new_since, v_new_dead,
          v_new_has_vector, v_new_embedded, v_new_model) with ordinality
        as n(kind, id, has_text, content_hash, pending_since, dead, has_vector, embedded_hash, model, position)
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
      select 'issue_item', 'issue', k.id
      from pg_catalog.unnest(v_changed_ids) with ordinality as k(id, position)
      order by k.position;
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
             pg_catalog.array_agg(embedding is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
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
             pg_catalog.array_agg(embedding is not null), pg_catalog.array_agg(embedded_hash), pg_catalog.array_agg(model)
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
           coalesce(case when v_queue then e.embedding is not null else r.has_vector end, false) as has_vector,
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
end $$;
