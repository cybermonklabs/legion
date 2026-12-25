-- 20261223070001_meaning_vectors_repeat_queue.up.sql: what keeps text_repeat (migration
-- 20261223070000) true on exactly the document and comment windows that repeat another window of
-- their owner word for word, so the bit graphs leave those windows out.
--
-- A window repeats when its source is current and an earlier window of the same owner and model,
-- by id, has a current source with the same content_hash; current means the source's vector is of
-- its present text (embedded_hash = content_hash) under the copy's model. A search answers one
-- window per item, so such a window changes no answer, and in a graph it only takes a place in the
-- walk. Whether a window repeats depends on its owner's other windows, which no index predicate can
-- read, so the mark is a column that the bits' expressions read.
--
-- meaning_vectors_set_repeats sets the mark on one partition, of one owner (p_owner_id), of the
-- owners in [p_owner_lo, p_owner_hi) (p_owner_hi null for no upper end), or of every owner (all
-- three null). The project is a scalar and the function plans with its values, so the update
-- prunes to that partition and locks no other, and the owner index serves an owner or a range.
-- store.BuildMeaningVectorIndexes calls it over each partition in owner ranges before the
-- partition's first graph build, and store.MarkMeaningVectorRepeats for each owner the queue names
-- after that.
--
-- meaning_vectors_repeat_queue names each owner a write may have made or unmade a repeat of: a
-- trigger on meaning_vectors queues the owner of each document or comment copy inserted, deleted,
-- or changed in its vector, model or owner, in the writer's transaction, and the trigger of
-- 20261223070002 queues a window whose text changed. The queue has no key on the owner, so two
-- writers of one owner never wait on each other through it. A change of text_repeat itself queues
-- nothing.
--
-- The table and the function are new. CREATE TRIGGER takes SHARE ROW EXCLUSIVE on meaning_vectors
-- and its partitions for the catalog write alone, and rewrites no row.
set local lock_timeout = '500ms';

create table public.meaning_vectors_repeat_queue (
  id bigint generated always as identity primary key,
  project_key text,
  kind text not null,
  owner_id text not null,
  queued_at timestamptz not null default clock_timestamp()
);
create index meaning_vectors_repeat_queue_owner_idx
  on public.meaning_vectors_repeat_queue (project_key, kind, owner_id);

create function public.meaning_vectors_set_repeats(p_project text, p_owner_id text, p_owner_lo text, p_owner_hi text)
returns bigint
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_changed bigint;
begin
  update public.meaning_vectors v set text_repeat = r.repeat
    from (
      select m.kind, m.id,
             coalesce(c.current and count(*) filter (where c.current) over (
               partition by m.kind, m.owner_id, m.model, e.content_hash order by m.id
               rows between unbounded preceding and current row) > 1, false) as repeat
        from public.meaning_vectors m
        join public.embeddings e on e.kind = m.kind and e.id = m.id
        cross join lateral (select e.embedding is not null and e.embedded_hash = e.content_hash
                                   and e.model = m.model as current) c
       where m.project_key = p_project and m.kind in ('document_block', 'comment_block')
         and (p_owner_id is null or m.owner_id = p_owner_id)
         and (p_owner_lo is null or (m.owner_id >= p_owner_lo and (p_owner_hi is null or m.owner_id < p_owner_hi)))
    ) r
   where v.project_key = p_project and v.kind = r.kind and v.id = r.id
     and v.text_repeat is distinct from r.repeat;
  get diagnostics v_changed = row_count;
  return v_changed;
end;
$$;

create function public.meaning_vectors_queue_repeats() returns trigger
language plpgsql as $$
begin
  if tg_op <> 'INSERT' and old.kind in ('document_block', 'comment_block') then
    insert into public.meaning_vectors_repeat_queue (project_key, kind, owner_id)
    values (old.project_key, old.kind, old.owner_id);
  end if;
  if tg_op <> 'DELETE' and new.kind in ('document_block', 'comment_block')
     and (tg_op = 'INSERT' or (old.project_key, old.kind, old.owner_id) is distinct from (new.project_key, new.kind, new.owner_id)) then
    insert into public.meaning_vectors_repeat_queue (project_key, kind, owner_id)
    values (new.project_key, new.kind, new.owner_id);
  end if;
  return null;
end;
$$;

create trigger meaning_vectors_repeat_insert after insert on public.meaning_vectors
  for each row when (new.kind in ('document_block', 'comment_block'))
  execute function public.meaning_vectors_queue_repeats();
create trigger meaning_vectors_repeat_update after update of embedding, model, owner_id on public.meaning_vectors
  for each row when (old.kind in ('document_block', 'comment_block') or new.kind in ('document_block', 'comment_block'))
  execute function public.meaning_vectors_queue_repeats();
create trigger meaning_vectors_repeat_delete after delete on public.meaning_vectors
  for each row when (old.kind in ('document_block', 'comment_block'))
  execute function public.meaning_vectors_queue_repeats();
