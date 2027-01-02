-- 20270102061500_embeddings_without_the_vector.up.sql
--
-- A vector of an embedded text stood twice: in embeddings.embedding and, at half precision, in meaning_vectors,
-- which the searches read. This migration keeps the second alone. The servers of the release before name the
-- column in no statement: they store and repair vectors through embeddings_store, meaning_vectors_owner_differing
-- and meaning_vectors_owner_copy, which change here in the transaction that drops the column.
set local lock_timeout = '3s';
-- A check of a body locks each table that the body names, and this transaction may hold embeddings alone.
set local check_function_bodies = off;
lock table public.embeddings in access exclusive mode;

do $$
begin
  if to_regprocedure('public.search_coverage_count_embeddings()') is not null
     and exists (select from public.embeddings offset 100000) then
    raise exception 'dispatch: the older count of the search coverage still stands, and its indexes of embeddings would be built under a lock'
      using hint = 'Run the release before this one until search_upkeep_switched has a row, then upgrade again.';
  end if;
end $$;

drop trigger meaning_vectors_insert on public.embeddings;
drop trigger meaning_vectors_update on public.embeddings;
drop trigger meaning_vectors_relabel on public.embeddings;
-- squawk-ignore ban-drop-function
drop function public.meaning_vectors_embedding_insert();
-- squawk-ignore ban-drop-function
drop function public.meaning_vectors_embedding_update();
-- squawk-ignore ban-drop-function
drop function public.meaning_vectors_sync(text, text, text);
-- squawk-ignore ban-drop-function
drop function public.meaning_vectors_repair_owner(text, text);
-- squawk-ignore ban-drop-function
drop function public.search_texts_nearest(text, text, timestamptz, text, vector);

-- embeddings_store stores the queued texts of the items named as embedded, and the vector of each in
-- meaning_vectors under the project of its owner. An item without a vector is a blank text: its row takes the text
-- and no hash, model or time of an embedding. A text whose owner has no project keeps no vector, and no search
-- could find it. Once the owner has one, the repair of that owner puts the text in the queue again.
--
-- A repair of an owner holds the owner's key exclusively while it moves the owner's vectors. Writers hold it
-- shared, so they never wait for each other. Each reads the owner's project only once it holds the key.
create or replace function public.embeddings_store(p_kinds text[], p_ids text[], p_vectors text[], p_model text)
  returns table (kind text, id text, content_hash text)
  language plpgsql set plan_cache_mode = force_custom_plan
as $$
#variable_conflict use_column
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'a vector is stored under read committed isolation alone' using errcode = '25001';
  end if;
  return query
    insert into public.embeddings as e (kind, id, text_snapshot, content_hash, covers, project_key, pending_since,
        embedded_hash, model, embedded_at)
    select q.kind, q.id, q.text_snapshot, q.content_hash, q.covers, q.project_key, q.pending_since,
           case when v.vector is not null then q.content_hash end,
           case when v.vector is not null then p_model end,
           case when v.vector is not null then now() end
      from unnest(p_kinds, p_ids, p_vectors) as v(kind, id, vector)
      join public.embedding_queue q on q.kind = v.kind and q.id = v.id
    on conflict (kind, id) do update
       set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, covers = excluded.covers,
           project_key = excluded.project_key, pending_since = excluded.pending_since,
           embedded_hash = excluded.embedded_hash, model = excluded.model, embedded_at = excluded.embedded_at
    returning e.kind, e.id, e.content_hash;
  perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || o.owner, 0))
     from (select distinct v.kind || '/' || split_part(v.id, '#', 1) as owner
             from unnest(p_kinds, p_ids, p_vectors) as v(kind, id, vector) where v.vector is not null order by 1) o;
  insert into public.meaning_vectors as m (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, v.kind, v.id, o.owner_id, o.author_kind, p_model, v.vector::public.halfvec(1536)
    from unnest(p_kinds, p_ids, p_vectors) as v(kind, id, vector)
   cross join lateral public.meaning_vectors_owner(v.kind, v.id) o
   where v.vector is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding, owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (m.model, m.embedding, m.owner_id, m.author_kind)
         is distinct from (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
end
$$;

-- meaning_vectors_owner_differing answers the texts of p_ids, all of one owner, whose vector is missing under the
-- owner's project, or stands there with another model, owner or kind of author.
create or replace function public.meaning_vectors_owner_differing(p_kind text, p_owner text, p_ids text[]) returns text[]
  language sql stable
as $$
  select coalesce(array_agg(page.id order by page.id), '{}')
    from public.meaning_vectors_owner(p_kind, p_owner) o
   cross join unnest(p_ids) as page(id)
   cross join lateral (
     select e.model from public.embeddings e
      where e.kind = p_kind and e.id = page.id and e.embedded_hash is not null
      limit 1
   ) e
    left join lateral (
      select v.model, v.owner_id, v.author_kind from public.meaning_vectors v
       where v.project_key = o.project_key and v.kind = p_kind and v.id = page.id
       limit 1
    ) v on true
   where (v.model, v.owner_id, v.author_kind) is distinct from (e.model, o.owner_id, o.author_kind)
$$;

-- meaning_vectors_owner_copy puts the vector of one text of an owner under the owner's project. Its caller holds the
-- owner's key. The vector comes from where it stands now. A text with no vector of its model anywhere goes back to
-- the queue, and the worker embeds it again.
--
-- The copy takes no lock on the text's row: a store that holds the row waits for the owner's key, and writes the new
-- vector over this copy. The way back to the queue needs the row. It fails at once where another transaction holds
-- it, because that one can wait for the owner's key, and the repair tries the text again.
create or replace function public.meaning_vectors_owner_copy(p_kind text, p_owner text, p_id text) returns void
  language plpgsql
as $$
declare
  v_owner record;
  v_text record;
  v_stands boolean;
begin
  select * into v_owner from public.meaning_vectors_owner(p_kind, p_owner);
  if not found then
    return;
  end if;
  with source as materialized (
    select v.model, v.embedding
      from public.embeddings e
      join public.meaning_vectors v on v.kind = e.kind and v.id = e.id and v.model = e.model
     where e.kind = p_kind and e.id = p_id and e.embedded_hash is not null
     order by v.project_key = v_owner.project_key desc
     limit 1
  ), written as (
    insert into public.meaning_vectors as m (project_key, kind, id, owner_id, author_kind, model, embedding)
    select v_owner.project_key, p_kind, p_id, v_owner.owner_id, v_owner.author_kind, s.model, s.embedding from source s
    on conflict (project_key, kind, id) do update
       set model = excluded.model, embedding = excluded.embedding, owner_id = excluded.owner_id, author_kind = excluded.author_kind
     where (m.model, m.embedding, m.owner_id, m.author_kind)
           is distinct from (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind)
  )
  select exists (select from source) into v_stands;
  if v_stands then
    return;
  end if;
  select e.text_snapshot, e.content_hash, e.covers, e.project_key into v_text
    from public.embeddings e
   where e.kind = p_kind and e.id = p_id and e.embedded_hash is not null
     for update nowait;
  if not found then
    return;
  end if;
  insert into public.embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
  values (p_kind, p_id, v_text.text_snapshot, v_text.content_hash, v_text.covers, v_text.project_key)
  on conflict (kind, id) do nothing;
  update public.embeddings set embedded_hash = null, model = null, embedded_at = null where kind = p_kind and id = p_id;
  perform pg_notify('dispatch_embeddings', '');
end
$$;

-- The servers of the release before still ask whether the copies are complete.
create or replace function public.meaning_vectors_fill_batch(p_limit integer)
  returns table (written bigint, done boolean, paused boolean)
  language sql
as $$ select 0::bigint, true, false $$;

-- A store or a clear of a vector writes embedded_at, so that column says what an update did to the vector.
CREATE OR REPLACE FUNCTION public.embeddings_write_counts_append()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
begin
  if tg_op = 'INSERT' then
    insert into public.embeddings_write_counts (class, n)
    select 'insert', pg_catalog.count(*) from n having pg_catalog.count(*) > 0;
  elsif tg_op = 'DELETE' then
    insert into public.embeddings_write_counts (class, n)
    select 'delete', pg_catalog.count(*) from o having pg_catalog.count(*) > 0;
  else
    insert into public.embeddings_write_counts (class, n)
    select w.class, pg_catalog.count(*)
    from (select case
                   when o.embedded_at is null and n.embedded_at is not null then 'update_embed'
                   when o.embedded_at is distinct from n.embedded_at then 'update_vector'
                   else 'update_keep'
                 end as class
          from o join n on n.kind = o.kind and n.id = o.id) w
    group by w.class;
  end if;
  return null;
end;
$function$;

-- The older upkeep stands only in a database that has not yet counted with the newer one. Its two functions are
-- replaced where it stands and are not made again elsewhere. Its two indexes go with the column and come back here.
do $older$
begin
  if to_regprocedure('public.search_coverage_count_embeddings()') is not null then
    execute $count$CREATE OR REPLACE FUNCTION public.search_coverage_count_embeddings()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  if public.search_upkeep_has_switched() then
    return null;
  end if;
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedded_hash = r.content_hash, false) as matched
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from new_rows r where r.kind = 'issue') k
    order by k.id;
  elsif tg_op = 'UPDATE' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.sum(w.items)
    from (select r.kind, r.model, r.dead, coalesce(r.embedded_hash = r.content_hash, false) as matched, -1 as items
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.kind, r.model, r.dead, coalesce(r.embedded_hash = r.content_hash, false), 1
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4
    having pg_catalog.sum(w.items) <> 0;
    perform public.search_coverage_issue_refresh(k.id)
    from (select coalesce(o.id, n.id) as id
          from (select r.id, r.embedded_hash is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                from old_rows r where r.kind = 'issue') o
          full join (select r.id, r.embedded_hash is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                     from new_rows r where r.kind = 'issue') n on n.id = o.id
          where (o.id, o.unembedded, o.embedded_hash, o.model, o.dead, o.pending_since)
            is distinct from (n.id, n.unembedded, n.embedded_hash, n.model, n.dead, n.pending_since)) k
    order by k.id;
  else
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, -pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedded_hash = r.content_hash, false) as matched
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from old_rows r where r.kind = 'issue') k
    order by k.id;
  end if;
  return null;
end $function$$count$;
  end if;
  if to_regprocedure('public.search_coverage_issue_refresh(text)') is not null then
    execute $refresh$CREATE OR REPLACE FUNCTION public.search_coverage_issue_refresh(p_key text)
 RETURNS void
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('search-coverage-issue'), pg_catalog.hashtext(p_key));
  loop
    perform 1 from public.search_coverage_issues where key = p_key for update;
    exit when found;
    insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
      select i.key, false, false, '', false, pg_catalog.now(), '' from public.issues i where i.key = p_key
      on conflict (key) do nothing;
    if not found then
      perform 1 from public.issues where key = p_key;
      if not found then return; end if;
    end if;
  end loop;
  perform 1 from public.issues where key = p_key;
  if not found then
    delete from public.search_coverage_issues where key = p_key;
    return;
  end if;
  update public.search_coverage_issues s
  set has_text = issue.has_text, matched = issue.matched, model = issue.model,
      dead = issue.dead, waited_since = issue.waited_since, inputs = issue.inputs
  from (
    select c.key, c.has_text, c.matched,
           case when c.matched then coalesce(c.model, '') else '' end as model,
           c.dead, c.waited_since, c.inputs
    from (
      select i.key,
             (pg_catalog.ascii(i.title) between 33 and 126
              or public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) ~ '[^[:space:]]') as has_text,
             coalesce(e.embedded_hash = case
               when r.source = src.issue_source then e.content_hash
               else pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
                 public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex')
             end, false) as matched,
             e.model,
             coalesce(e.dead, false) as dead,
             greatest(e.pending_since, i.created_at) as waited_since,
             public.search_coverage_issue_inputs(src.issue_source, i.created_at, e.id, e.xmin) as inputs
      from public.issues i
      left join lateral (
        select v.id, v.xmin from public.artifact_versions v
        where v.artifact_id = (select a.id from public.artifacts a where a.issue_key = i.key and a.is_primary)
        order by v.number desc limit 1
      ) spec on true
      left join public.embeddings e on e.kind = 'issue' and e.id = i.key
      left join public.embedding_issue_sources r on r.key = i.key
      cross join lateral (
        select coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':'
          || coalesce(e.content_hash, '-') || ':' || i.title as issue_source
      ) src
      where i.key = p_key
    ) c
  ) issue
  where s.key = issue.key
    and (s.has_text, s.matched, s.model, s.dead, s.waited_since, s.inputs)
      is distinct from (issue.has_text, issue.matched, issue.model, issue.dead, issue.waited_since, issue.inputs);
end $function$$refresh$;
  end if;
end
$older$;

alter table public.embeddings
  add constraint embeddings_vector_whole check (num_nulls(embedded_hash, model, embedded_at) in (0, 3)) not valid,
  -- The release before this one stopped using embeddings.embedding.
  -- squawk-ignore ban-drop-column
  drop column embedding;

do $indexes$
begin
  if to_regprocedure('public.search_coverage_count_embeddings()') is not null then
    create index embeddings_window_unembedded_since on public.embeddings (kind, dead, pending_since)
      where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]'
        and embedded_hash is distinct from content_hash;
    create index embeddings_window_embedded_since on public.embeddings (kind, dead, model, pending_since)
      where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]'
        and embedded_hash = content_hash;
  end if;
end
$indexes$;
