-- A project's partition of meaning_vectors holds copies of owners its readers may no longer read
-- once a write hides them, and its graph holds their entries, live or dead, until the index
-- upkeep's next rebuild of it leaves them out. An HNSW walk visits a deleted copy's entry until a
-- VACUUM with index cleanup removes it or a rebuild leaves it out, and the index upkeep (INFRA-8789)
-- turns that cleanup off on these partitions. The walk's live-row re-check keeps every such copy
-- out of every answer (api/search_meaning_vectors.go), so access stays exact; what the entries
-- can change is recall, once enough of them near one query use up the walk's visits before it
-- reaches the readable windows.
--
-- So every write that hides an owner from the readers of its project marks that project's
-- partition dirty here, in its own transaction (meaning_vectors_owner_changed queues the owner's
-- repairs in the same transaction): an owner's project change, a document that stops being one, a
-- comment's or a message's soft delete, a hard delete, and a document's deleted mark. Its row
-- carries copies, the count of the hidden owner's copies in that partition at the write, read in
-- the writer's transaction through the owner index under no row lock (meaning_vectors_hidden_copies).
-- The repair marks again each partition it deletes a copy from, with copies 0: the hide counted
-- them. A row whose count is unknown carries null: 20261216122529's, which cover the dead entries
-- of copies deleted before it, and any row a path writes that does not count.
--
-- A search walks a partition where its residency record (meaning_vectors_residency) stands and its
-- project's dirty rows, read in the search's own snapshot, hold no null count and counts that sum
-- to less than store.MeaningVectorHiddenCopiesCap (store.ReadMeaningVectorIndexes).
--
-- Each dirty row carries xid, the top-level transaction that wrote it, the one that deleted the
-- copies it covers, and each repair carries queued_xid, the transaction that queued it, and
-- swept_at, set once a call of it has deleted the owner's copies that no longer belong where they
-- stand. Once no repair queued by the transaction of one of a partition's dirty rows is unswept,
-- the prewarm pass sets each such row's clean_after to the xmax of its own snapshot, past every
-- transaction that committed before it, and deletes each row whose clean_after the partition's
-- horizon has reached: the newer of the index upkeep's (the oldest snapshot xmin its last rebuild
-- of each of its graphs began at) and the store's first build of its graph
-- (meaning_vectors_graph_builds), which is where no graph of it holds an entry of a copy that row's
-- transaction deleted (store.CleanMeaningVectorPartition). A partition whose rows reach the cap
-- asks the upkeep for a rebuild; one below it waits for the upkeep's own cycle. A row a writer
-- committed since the pass read the rows stays, whatever its id. The table is logged: a dirty row
-- and its mark outlive a restart, where the residency record does not.
set local lock_timeout = '500ms';

create table public.meaning_vectors_dirty (
  id bigint generated always as identity primary key,
  project_key text not null,
  xid xid8 not null default pg_current_xact_id(),
  marked_at timestamptz not null default clock_timestamp(),
  clean_after xid8,
  copies integer
);
create index meaning_vectors_dirty_project_idx on public.meaning_vectors_dirty (project_key);

-- meaning_vectors_graph_builds keeps, for each partition whose graph the store built for the first
-- time (store.BuildMeaningVectorIndexes), that graph's OID and file node and the horizon of the
-- build: the snapshot xmin read on the build's own connection just before its CREATE INDEX
-- CONCURRENTLY. A concurrent build indexes the rows live in a snapshot it takes after that read, so
-- the graph holds no entry of a copy whose delete committed before the read, as a rebuild of the
-- index upkeep holds none below its own horizon. The clean takes the newer of this horizon and the
-- upkeep's (store.CleanMeaningVectorPartition), each only while it names the graph's current OID
-- and file node. The store writes it, never the index upkeep, whose tables are its own.
create table public.meaning_vectors_graph_builds (
  partition_oid oid primary key,
  graph_oid oid not null,
  graph_filenode oid not null,
  horizon xid8 not null,
  built_at timestamptz not null default now()
);

-- A repair queued before this migration has no queued_xid, so no dirty row names it: every dirty
-- partition waits for it until it is swept (store.ReadMeaningVectorIndexes). The copies deleted
-- before this migration are covered by 20261216122529, which follows it and marks every named
-- partition that has a graph dirty, with no count. order_at is the repair's place in the queue once a batch has left
-- windows to copy (store.RepairMeaningVectorOwners), where seen_at stays its first observation.
alter table public.meaning_vectors_owner_repairs add column queued_xid xid8, add column swept_at timestamptz, add column order_at timestamptz;
alter table public.meaning_vectors_owner_repairs alter column queued_xid set default pg_current_xact_id();

-- A document marked deleted (artifact_deletions) is no owner, so its repair removes its copies.
create or replace function public.meaning_vectors_owner(p_kind text, p_id text)
returns table (owner_id text, project_key text, author_kind text)
language sql stable as $$
  with owner as (
    select split_part(p_id, '#', 1) as key,
           case when split_part(split_part(p_id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then split_part(split_part(p_id, '#', 1), '/', 2)::uuid end as item_id,
           case when split_part(p_id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then split_part(p_id, '#', 1)::uuid end as artifact_id
  )
  select i.key, i.project_key, i.created_by ->> 'kind'
    from public.issues i where p_kind = 'issue' and i.key = p_id
  union all
  select a.id::text, a.project_key, a.created_by ->> 'kind'
    from owner o join public.artifacts a on a.id = o.artifact_id
   where p_kind = 'document_block' and a.kind = 'doc' and a.project_key is not null
     and not exists (select 1 from public.artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
  union all
  select c.id::text, coalesce(i.project_key, a.project_key), c.author ->> 'kind'
    from owner o join public.comments c on c.id = o.item_id
    left join public.issues i on i.key = c.issue_key
    left join public.artifacts a on a.id = c.artifact_id
   where p_kind = 'comment_block' and o.key = 'comment/' || c.id::text
     and coalesce(i.project_key, a.project_key) is not null and c.deleted_at is null
  union all
  select m.id::text, i.project_key, m.author ->> 'kind'
    from owner o join public.messages m on m.id = o.item_id
    join public.issues i on i.key = m.issue_key
   where p_kind = 'message_block' and o.key = 'message/' || m.id::text and m.deleted_at is null
  union all
  select k.id::text, coalesce(i.project_key, a.project_key), k.author ->> 'kind'
    from owner o join public.asks k on k.id = o.item_id
    left join public.issues i on i.key = k.issue_key
    left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where p_kind = 'ask_part' and o.key = 'ask/' || k.id::text
     and coalesce(i.project_key, a.project_key) is not null
$$;

-- meaning_vectors_mark_dirty marks p_project's partition dirty under this transaction's xid, which
-- is also the queued_xid of every owner repair this transaction queued, with p_copies hidden copies
-- (null where the caller cannot count them, which keeps the partition out of search).
create function public.meaning_vectors_mark_dirty(p_project text, p_copies integer) returns void
language sql as $$
  insert into public.meaning_vectors_dirty (project_key, copies)
  select p_project, p_copies where p_project is not null
$$;

-- meaning_vectors_hidden_copies counts the copies of kind p_kind of the owners p_owners in the
-- partition of p_project, in the caller's transaction, through the owner index
-- (meaning_vectors_owner_idx), under no row lock, so a hiding write waits on no row a writer holds.
-- Its plan is custom, so PostgreSQL prunes to the one partition at plan time and locks no other.
-- A copy another transaction commits after the count is not counted: the sync writes none for an
-- owner its partition's readers cannot read, and a fill or sync already in flight is the one case.
create function public.meaning_vectors_hidden_copies(p_project text, p_kind text, p_owners text[]) returns integer
language plpgsql stable set plan_cache_mode = force_custom_plan as $$
begin
  return (select count(*) from public.meaning_vectors
           where project_key = p_project and kind = p_kind and owner_id = any(p_owners));
end;
$$;

-- meaning_vectors_owner_hidden marks dirty the partition of the project an owner's write takes it
-- from, or hides it in: the old project of a move, of a soft delete and of a hard delete. Its
-- triggers sort after the owner's own (meaning_vectors_*_changed, *_deleted), so the repairs those
-- queue for the owner and its comments, messages and asks are among the ones the mark waits for.
-- The mark counts the copies the write hides in that partition, of the owners those repairs are
-- for: an issue's own and those of its comments, messages and asks; a document's own and, where
-- its project changes or it goes, those of the comments and asks of no issue's project it carries;
-- a post's own.
create function public.meaning_vectors_owner_hidden() returns trigger
language plpgsql as $$
declare
  v_old text;
  v_new text;
  v_kind text;
  v_copies integer;
begin
  case tg_table_name
    when 'issues' then
      v_old := old.project_key;
      v_new := case when tg_op = 'UPDATE' then new.project_key end;
    when 'artifacts' then
      v_old := old.project_key;
      v_new := case when tg_op = 'UPDATE' and (old.kind <> 'doc' or new.kind = 'doc') then new.project_key end;
      -- meaning_vectors_artifact_changed follows a document's project alone, so a move of an
      -- artifact that is no document on either side queues no repair for the comments and asks it
      -- owns (those of no issue); queue them here, as that trigger does for a document.
      if tg_op = 'UPDATE' and old.project_key is distinct from new.project_key
         and old.kind is distinct from 'doc' and new.kind is distinct from 'doc' then
        perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || c.id::text)
           from public.comments c left join public.issues i on i.key = c.issue_key
          where c.artifact_id = new.id and i.project_key is null;
        perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || k.id::text)
           from public.asks k left join public.issues i on i.key = k.issue_key
          where (k.artifact_id = new.id or (k.artifact_id is null and k.block_artifact_id = new.id))
            and i.project_key is null;
      end if;
    when 'comments' then
      v_kind := 'comment_block';
      if old.deleted_at is null then
        v_old := coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                          (select a.project_key from public.artifacts a where a.id = old.artifact_id));
      end if;
      if tg_op = 'UPDATE' and new.deleted_at is null then
        v_new := coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                          (select a.project_key from public.artifacts a where a.id = new.artifact_id));
      end if;
    when 'messages' then
      v_kind := 'message_block';
      if old.deleted_at is null then
        v_old := (select i.project_key from public.issues i where i.key = old.issue_key);
      end if;
      if tg_op = 'UPDATE' and new.deleted_at is null then
        v_new := (select i.project_key from public.issues i where i.key = new.issue_key);
      end if;
    when 'asks' then
      v_kind := 'ask_part';
      v_old := coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                        (select a.project_key from public.artifacts a where a.id = coalesce(old.artifact_id, old.block_artifact_id)));
      if tg_op = 'UPDATE' then
        v_new := coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                          (select a.project_key from public.artifacts a where a.id = coalesce(new.artifact_id, new.block_artifact_id)));
      end if;
  end case;
  if v_old is not null and v_old is distinct from v_new then
    case tg_table_name
      when 'issues' then
        v_copies := public.meaning_vectors_hidden_copies(v_old, 'issue', array[old.key])
          + public.meaning_vectors_hidden_copies(v_old, 'comment_block',
              array(select c.id::text from public.comments c where c.issue_key = old.key))
          + public.meaning_vectors_hidden_copies(v_old, 'message_block',
              array(select m.id::text from public.messages m where m.issue_key = old.key))
          + public.meaning_vectors_hidden_copies(v_old, 'ask_part',
              array(select k.id::text from public.asks k where k.issue_key = old.key));
      when 'artifacts' then
        v_copies := public.meaning_vectors_hidden_copies(v_old, 'document_block', array[old.id::text]);
        if tg_op = 'DELETE' or old.project_key is distinct from new.project_key then
          v_copies := v_copies
            + public.meaning_vectors_hidden_copies(v_old, 'comment_block', array(
                select c.id::text from public.comments c left join public.issues i on i.key = c.issue_key
                 where c.artifact_id = old.id and i.project_key is null))
            + public.meaning_vectors_hidden_copies(v_old, 'ask_part', array(
                select k.id::text from public.asks k left join public.issues i on i.key = k.issue_key
                 where (k.artifact_id = old.id or (k.artifact_id is null and k.block_artifact_id = old.id))
                   and i.project_key is null));
        end if;
      else
        v_copies := public.meaning_vectors_hidden_copies(v_old, v_kind, array[old.id::text]);
    end case;
    perform public.meaning_vectors_mark_dirty(v_old, v_copies);
  elsif v_old is null and tg_op = 'DELETE' and v_kind is not null then
    -- The post's issue or document went first, so its project is no longer read: every partition
    -- that holds one of its copies is marked, with the copies it holds.
    perform public.meaning_vectors_mark_dirty(v.project_key, v.copies)
       from (select project_key, count(*)::integer as copies from public.meaning_vectors
              where kind = v_kind and owner_id = old.id::text group by project_key) v;
  end if;
  return null;
end;
$$;

create trigger meaning_vectors_issue_hidden after update of project_key on public.issues
for each row when (old.project_key is distinct from new.project_key) execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_issue_hidden_delete after delete on public.issues
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_artifact_hidden after update of project_key, kind on public.artifacts
for each row when (old.project_key is distinct from new.project_key or (old.kind = 'doc' and new.kind <> 'doc'))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_artifact_hidden_delete after delete on public.artifacts
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_comment_hidden after update of issue_key, artifact_id, deleted_at on public.comments
for each row when ((old.issue_key, old.artifact_id, old.deleted_at) is distinct from (new.issue_key, new.artifact_id, new.deleted_at))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_comment_hidden_delete after delete on public.comments
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_message_hidden after update of issue_key, deleted_at on public.messages
for each row when ((old.issue_key, old.deleted_at) is distinct from (new.issue_key, new.deleted_at))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_message_hidden_delete after delete on public.messages
for each row execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_ask_hidden after update of issue_key, artifact_id, block_artifact_id on public.asks
for each row when ((old.issue_key, old.artifact_id, old.block_artifact_id) is distinct from (new.issue_key, new.artifact_id, new.block_artifact_id))
execute function public.meaning_vectors_owner_hidden();
create trigger meaning_vectors_ask_hidden_delete after delete on public.asks
for each row execute function public.meaning_vectors_owner_hidden();

-- A document's deleted mark makes it no owner (meaning_vectors_owner): the mark queues its repair,
-- which removes its copies, and marks its project's partition dirty with the copies it holds there;
-- the mark's clear queues the repair that copies its windows again.
create function public.meaning_vectors_document_mark_changed() returns trigger
language plpgsql as $$
declare
  v_artifact uuid;
  v_project text;
begin
  for v_artifact in
    select distinct x.id from (values (case when tg_op <> 'INSERT' then old.artifact_id end),
                                      (case when tg_op <> 'DELETE' then new.artifact_id end)) x(id)
     where x.id is not null
  loop
    if exists (select 1 from public.artifact_deletions d where d.artifact_id = v_artifact and d.deleted_at is not null) then
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
      v_project := (select a.project_key from public.artifacts a where a.id = v_artifact and a.kind = 'doc');
      perform public.meaning_vectors_mark_dirty(v_project,
        public.meaning_vectors_hidden_copies(v_project, 'document_block', array[v_artifact::text]));
    else
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
    end if;
  end loop;
  return null;
end;
$$;
create trigger meaning_vectors_document_marked after insert on public.artifact_deletions
for each row when (new.deleted_at is not null) execute function public.meaning_vectors_document_mark_changed();
create trigger meaning_vectors_document_mark_changed after update of deleted_at, artifact_id on public.artifact_deletions
for each row when ((old.artifact_id, old.deleted_at is null) is distinct from (new.artifact_id, new.deleted_at is null))
execute function public.meaning_vectors_document_mark_changed();
create trigger meaning_vectors_document_mark_removed after delete on public.artifact_deletions
for each row when (old.deleted_at is not null) execute function public.meaning_vectors_document_mark_changed();

-- An owner repair of this release copies at most 100 of the owner's windows a call
-- (meaning_vectors_repair_owner_batch, with the limit store.RepairMeaningVectorOwners passes), so
-- one owner of thousands of windows moved into a partition with a graph does not run past the
-- repair's statement bound on every pass and never finish: each call locks the owner's source rows
-- as before (a busy one refuses the call, 55P03), deletes the owner's copies that are no longer
-- readable where they stand, marking dirty each partition it deletes one from, with copies 0 since
-- the hiding write counted them, and copies the first p_limit locked windows that its current
-- partition does not yet hold with their current vector (a null p_limit copies them all).
-- meaning_vectors_owner_copied answers whether the owner's partition then holds them all; the
-- worker keeps the queue row until it does, so the repair's progress is the copies already made.
-- The first call's deletes sweep the owner from the partitions it left, and the worker records that
-- call in swept_at, so a partition a move left waits for that call alone, not for the copies into
-- the new one.
--
-- meaning_vectors_window_copied is the one test, shared by the batch and by
-- meaning_vectors_owner_copied, of whether a project's partition holds a window with its current
-- vector: were the two to differ, a queue row would be dropped with windows left uncopied, or
-- moved behind the queue for ever.
create function public.meaning_vectors_window_copied(p_project text, p_kind text, p_id text, p_model text, p_embedding public.vector)
returns boolean
language sql stable as $$
  select exists (
    select 1 from public.meaning_vectors c
     where c.project_key = p_project and c.kind = p_kind and c.id = p_id
       and c.model = p_model and c.embedding = p_embedding::public.halfvec(1536))
$$;

create function public.meaning_vectors_repair_owner_batch(p_kind text, p_owner text, p_limit integer) returns void
language plpgsql as $$
declare
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_locked_kinds text[];
  v_locked_ids text[];
  v_metadata record;
begin
  select array_agg(locked.kind order by locked.kind, locked.id),
         array_agg(locked.id order by locked.kind, locked.id)
    into v_locked_kinds, v_locked_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
              or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
       order by e.kind, e.id for share nowait
    ) locked;
  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);
  if not found then
    with gone as (
      delete from public.meaning_vectors where kind = p_kind and owner_id = v_owner
      returning project_key
    )
    insert into public.meaning_vectors_dirty (project_key, copies) select distinct project_key, 0 from gone;
    return;
  end if;
  with gone as (
    delete from public.meaning_vectors v
     where v.kind = p_kind and v.owner_id = v_owner
       and (v.project_key is distinct from v_metadata.project_key or not exists (
         select 1 from public.embeddings e
          where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
       ))
    returning v.project_key
  )
  insert into public.meaning_vectors_dirty (project_key, copies) select distinct project_key, 0 from gone;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select v_metadata.project_key, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_locked_kinds, v_locked_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null
     and not public.meaning_vectors_window_copied(v_metadata.project_key, e.kind, e.id, e.model, e.embedding)
   order by e.kind, e.id limit p_limit
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
end;
$$;

-- meaning_vectors_repair_owner copies every locked window of the owner in one call, as before: the
-- release before this one keeps calling it during a rolling deploy, or after a rollback that keeps
-- this schema, and its maintenance worker (api/maintenance.go at 31c43bc4) deletes the queue row
-- after each call, whatever was copied. A batch here would leave the rest of a large owner's
-- windows uncopied for good. This release's worker calls meaning_vectors_repair_owner_batch.
create or replace function public.meaning_vectors_repair_owner(p_kind text, p_owner text) returns void
language plpgsql as $$
begin
  perform public.meaning_vectors_repair_owner_batch(p_kind, p_owner, null);
end;
$$;

-- meaning_vectors_owner_copied is true where the partition of the owner's current project holds
-- every window of the owner that has a vector, with that vector, or where the owner is gone: its
-- repair has nothing left to copy.
create function public.meaning_vectors_owner_copied(p_kind text, p_owner text) returns boolean
language sql stable as $$
  select not exists (
    select 1
      from public.meaning_vectors_owner(p_kind, case when p_kind = 'issue' then p_owner else p_owner || '#' end) o
      join public.embeddings e
        on e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
           or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
     where e.embedding is not null and e.model is not null
       and not public.meaning_vectors_window_copied(o.project_key, e.kind, e.id, e.model, e.embedding))
$$;
