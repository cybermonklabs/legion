-- 20261219021500_meaning_vectors_removal_count.up.sql: the count of copies removed from each
-- meaning_vectors partition, the rebuild want it raises, and the observation of surviving owners'
-- shrinks. It follows the index upkeep's tables (20261217050530), which it reads at every call:
-- created with the hiding triggers (20261215200438 to 20261215200444), a hide committed between
-- those migrations and the index upkeep's would have failed on a table not yet there. It creates
-- two tables and replaces functions; it locks no existing table.
-- meaning_vectors_hidden_copies holds, for each partition the index upkeep holds, the copies of one
-- owner one transaction removed from it (hidden_xid, the transaction's pg_current_xact_id(); kind
-- and owner_id, the owner's). A removal leaves each removed copy's entry dead in the graph until a
-- rebuild whose snapshot is past it, and dead entries near one topic add up across removals: four
-- hides of 50 copies collapsed the walk as one hide of 200 did, and two of 50 left it whole
-- (2026-12-19, store README "Dead graph entries and recall"). A row whose hidden_xid is below the
-- partition's clean horizon (meaning_vectors_clean_horizon) is covered by a finished rebuild and is
-- deleted when the sum is next read.
create table public.meaning_vectors_hidden_copies (
  table_name text not null,
  hidden_xid xid8 not null,
  kind text not null,
  owner_id text not null,
  copies bigint not null check (copies > 0),
  primary key (table_name, hidden_xid, kind, owner_id)
);

-- meaning_vectors_shrink_seen observes, and only observes, a surviving owner's large shrink: each
-- statement that deleted windows of an owner still of the partition, with a net shrink
-- (meaning_vectors_net_removed) of store.MeaningVectorShrinkObservedCopies (10) or more, writes one
-- row: the partition (its project key), the owner's kind and owner_id, the net windows removed and
-- the writing transaction's id. Nothing reads it but a person deciding the rebuild want's second
-- caller (store.MeaningVectorShrinkObservedCopies says what each answer decides); it raises no want
-- and adds nothing to a partition's count. It has no key, no unique constraint, no foreign key and
-- no check, so no write can fail on it; the maintenance pass deletes its rows past 30 days
-- (store.SweepMeaningVectorShrinkSeen), through the index on seen_at.
create table public.meaning_vectors_shrink_seen (
  partition text,
  kind text,
  owner_id text,
  removed integer,
  xid xid8,
  seen_at timestamptz default clock_timestamp()
);
create index meaning_vectors_shrink_seen_seen_at_idx on public.meaning_vectors_shrink_seen (seen_at);

-- meaning_vectors_clean_horizon is store.IndexUpkeepCleanHorizon of the partition p_table in SQL:
-- the least rebuild_horizon the index upkeep's record (index_upkeep) keeps for the partition's
-- valid HNSW indexes, each matched to its record by its name, its OID and its file node, and null
-- where one of them has no horizon or the partition has none. A rebuild's horizon is the snapshot
-- xmin it read before its REINDEX, so a hide whose transaction id is below it had ended before the
-- rebuild read the table, and no entry of its copies is in the rebuilt graph; a hide at or above
-- it may have been running, and its entries may still be there, even where the rebuild finished
-- after it. A partition's one graph is named for it (store.MeaningVectorGraphSuffix), never one the
-- upkeep retires (store.IndexRetired), so no retired index is left out here.
-- store.TestTheCleanHorizonsAgree holds it equal to store.IndexUpkeepCleanHorizon.
create function public.meaning_vectors_clean_horizon(p_table text) returns xid8
language sql stable as $$
  select case when count(*) > 0 and count(*) = count(u.rebuild_horizon) then min(u.rebuild_horizon) end
    from pg_index i
    join pg_class ic on ic.oid = i.indexrelid
    join pg_namespace n on n.oid = ic.relnamespace
    join pg_am am on am.oid = ic.relam
    left join public.index_upkeep u on u.index_name = n.nspname || '.' || ic.relname and u.index_oid = ic.oid
                                   and u.rebuild_filenode = ic.relfilenode
   where i.indrelid = to_regclass(p_table) and am.amname = 'hnsw' and i.indisvalid
$$;

-- meaning_vectors_hidden_since_rebuild answers the copies removed from the partition p_table that
-- no finished rebuild has covered and that count toward its rebuild: the sum of its
-- meaning_vectors_hidden_copies rows of at least store.MeaningVectorRemovalMinimumCopies (10)
-- copies, one owner's removal in one transaction, whose hidden_xid is at or above its clean
-- horizon, every such row where it has none, after deleting the rows below it. A removal of fewer
-- copies, the scattered churn of one- and two-window posts, counts nothing. It sees the rows of
-- committed transactions and of its own.
create function public.meaning_vectors_hidden_since_rebuild(p_table text) returns bigint
language plpgsql as $$
declare
  v_horizon xid8 := public.meaning_vectors_clean_horizon(p_table);
  v_sum bigint;
begin
  if v_horizon is not null then
    delete from public.meaning_vectors_hidden_copies where table_name = p_table and hidden_xid < v_horizon;
  end if;
  select coalesce(sum(copies), 0) into v_sum
    from public.meaning_vectors_hidden_copies
   where table_name = p_table and copies >= 10;
  return v_sum;
end;
$$;

-- meaning_vectors_count_removal is the one count of removed copies, for every caller: a hide's delete
-- (meaning_vectors_delete_copies) and the sync's statement-level delete of windows
-- (meaning_vectors_embedding_delete_stmt), each calling it once for each owner whose copies it
-- removed from a partition. It adds p_copies, the copies of the owner p_kind/p_owner just removed
-- from p_project's partition, to that owner's row under the transaction's id
-- (meaning_vectors_hidden_copies), and where the partition's counted copies
-- (meaning_vectors_hidden_since_rebuild) reach store.MeaningVectorRebuildCopies (100) records,
-- inside the calling transaction, a want of a rebuild of the partition's graph, as
-- store.WantIndexUpkeep does: one row of index_upkeep_wants under the transaction's id and start,
-- which a second want in the transaction leaves as it is. Where the index upkeep (INFRA-8789) does
-- not hold the partition - index_upkeep_tables has no row of it, or it has no valid HNSW index - it
-- records and wants nothing. The want carries the transaction's id, so the upkeep serves it only
-- with a rebuild whose snapshot is past the removal, and a removal that rolls back takes its row and
-- its want with it. It takes the partition's advisory key exclusively to its transaction's end before
-- it reads the sum, so two removals of one partition read it one after the other and the second sees
-- the first's row: two concurrent hides of 60 want at the second.
-- store.TestAHideOfTCopiesAsksTheUpkeepForARebuild holds it beside store.WantIndexUpkeep on the
-- same partitions.
create function public.meaning_vectors_count_removal(p_project text, p_kind text, p_owner text, p_copies bigint) returns boolean
language plpgsql as $$
declare
  v_table text := 'public.' || public.meaning_vectors_partition_name(p_project);
begin
  if coalesce(p_copies, 0) <= 0 then
    return false;
  end if;
  if not exists (select 1 from public.index_upkeep_tables t where t.table_name = v_table)
     or not exists (select 1 from pg_index i
                      join pg_class x on x.oid = i.indexrelid
                      join pg_am am on am.oid = x.relam
                     where i.indrelid = to_regclass(v_table) and am.amname = 'hnsw' and i.indisvalid) then
    return false;
  end if;
  perform pg_advisory_xact_lock(hashtextextended('meaning_vectors_hidden:' || v_table, 0));
  insert into public.meaning_vectors_hidden_copies as h (table_name, hidden_xid, kind, owner_id, copies)
  values (v_table, pg_current_xact_id(), p_kind, p_owner, p_copies)
  on conflict (table_name, hidden_xid, kind, owner_id) do update set copies = h.copies + excluded.copies;
  if public.meaning_vectors_hidden_since_rebuild(v_table) < 100 then
    return false;
  end if;
  insert into public.index_upkeep_wants (table_name, wanted_xid, wanted_at)
  values (v_table, pg_current_xact_id(), now())
  on conflict (table_name, wanted_xid) do nothing;
  return true;
end;
$$;

-- meaning_vectors_delete_copies deletes the copies of kind p_kind of the owners p_owners (their
-- owner_id) after taking each owner's advisory key exclusively, the key meaning_vectors_sync holds
-- shared and the fill tries exclusively: in the partition of p_project where it is named, and in
-- every partition where it is null. Each delete reads the owner index (meaning_vectors_owner_idx,
-- (kind, owner_id)); its plan is custom, so a named project's delete prunes to its partition at
-- plan time and locks no other. p_owner_keys are the owners' window keys as the advisory key names
-- them (split_part(window id, '#', 1): an issue's key, a document's id, comment/<id>,
-- message/<id>, ask/<id>), in the order of p_owners.
--
-- It counts the copies it deletes, each owner's from each partition one removal
-- (meaning_vectors_count_removal), which asks the index upkeep to rebuild a partition's graph once
-- its counted copies reach 100 (store.MeaningVectorRebuildCopies).
create or replace function public.meaning_vectors_delete_copies(p_project text, p_kind text, p_owners text[], p_owner_keys text[])
returns void
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  r record;
begin
  if coalesce(cardinality(p_owners), 0) = 0 then
    return;
  end if;
  perform pg_advisory_xact_lock(hashtextextended('meaning_vectors:' || p_kind || '/' || k.key, 0))
     from unnest(p_owner_keys) as k(key) order by k.key;
  if p_project is null then
    for r in with deleted as (
               delete from public.meaning_vectors where kind = p_kind and owner_id = any(p_owners) returning project_key, owner_id
             ) select project_key, owner_id, count(*) as copies from deleted group by project_key, owner_id order by project_key, owner_id loop
      perform public.meaning_vectors_count_removal(r.project_key, p_kind, r.owner_id, r.copies);
    end loop;
  else
    for r in with deleted as (
               delete from public.meaning_vectors where project_key = p_project and kind = p_kind and owner_id = any(p_owners) returning owner_id
             ) select owner_id, count(*) as copies from deleted group by owner_id order by owner_id loop
      perform public.meaning_vectors_count_removal(p_project, p_kind, r.owner_id, r.copies);
    end loop;
  end if;
end;
$$;

-- meaning_vectors_embedding_delete_stmt (20261212052520) as it was, and two additions, one for each
-- owner whose copies a statement deleted from a partition:
--   - an owner no longer of the partition (hidden: a soft-deleted post's windows go in the post's
--     own transaction, and their copies here rather than through meaning_vectors_delete_copies,
--     which then finds none) counts its copies as one removal (meaning_vectors_count_removal), as a
--     hide's own delete does; a statement that deletes windows of many hidden owners is many
--     removals, each counted against store.MeaningVectorRemovalMinimumCopies on its own;
--   - an owner still of the partition (surviving) counts nothing: where its net shrink
--     (meaning_vectors_net_removed: the deleted windows less the new ids the statement's own
--     transaction inserted, a reworded window keeping its id) is 10 or more
--     (store.MeaningVectorShrinkObservedCopies), it writes one meaning_vectors_shrink_seen row and
--     nothing else. One statement writes an owner's windows (refs.windowsStatement): it deletes the
--     windows whose id the new set lacks and upserts the rest in one data-modifying statement, whose
--     inserts this AFTER STATEMENT trigger sees, so a rewrite under fresh block ids nets 0.
-- The clear trigger (meaning_vectors_embedding_clear_stmt) observes nothing: it sees a model's clear
-- by the coverage pass as it sees one owner's, and cannot tell them apart. The body holds no comment,
-- as 20261212052520's says.
create or replace function public.meaning_vectors_embedding_delete_stmt() returns trigger
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_owner record;
  v_project text;
  v_net bigint;
  r record;
begin
  if not exists (
    select 1 from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null
  ) then
    return null;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector copies require read committed isolation' using errcode = '25001';
  end if;
  for v_owner in
    select distinct d.kind, split_part(d.id, '#', 1) as owner
      from deleted d
     where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
       and d.embedding is not null
  loop
    perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || v_owner.kind || '/' || v_owner.owner, 0));
  end loop;
  for v_project in
    select p from (
      select o.project_key as p
        from deleted d
       cross join lateral public.meaning_vectors_owner(d.kind, d.id) o
       where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
         and d.embedding is not null
      union
      select d.project_key
        from deleted d
       where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
         and d.embedding is not null and d.project_key is not null
    ) projects order by p
  loop
    for r in
      with gone as (
        delete from public.meaning_vectors v
         using (
           select d.kind, d.id
             from deleted d
             left join lateral public.meaning_vectors_owner(d.kind, d.id) o on true
            where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
              and d.embedding is not null
              and (o.project_key = v_project or d.project_key = v_project)
         ) s
         where v.kind = s.kind and v.id = s.id and v.project_key = v_project
        returning v.kind, v.id, v.owner_id
      )
      select g.kind, g.owner_id, min(split_part(g.id, '#', 1)) as owner_key, count(*) as copies,
             bool_or(exists (select 1 from public.meaning_vectors_owner(g.kind, g.id) o where o.project_key = v_project)) as survives
        from gone g
       group by g.kind, g.owner_id order by g.kind, g.owner_id
    loop
      if not r.survives then
        perform public.meaning_vectors_count_removal(v_project, r.kind, r.owner_id, r.copies);
      elsif r.copies >= 10 then
        v_net := public.meaning_vectors_net_removed(r.kind, r.owner_key, r.copies);
        if v_net >= 10 then
          insert into public.meaning_vectors_shrink_seen (partition, kind, owner_id, removed, xid)
          values (v_project, r.kind, r.owner_id, v_net, pg_current_xact_id());
        end if;
      end if;
    end loop;
  end loop;
  insert into public.meaning_vectors_owner_repairs (kind, owner_id)
  select distinct d.kind,
         case when d.kind = 'issue' then d.id else split_part(d.id, '#', 1) end
    from deleted d
   where d.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
     and d.embedding is not null
     and exists (
       select 1 from public.embeddings e
        where e.kind = d.kind and e.id = d.id
          and e.embedding is not null and e.model is not null
     )
  on conflict do nothing;
  return null;
end;
$$;

-- meaning_vectors_net_removed is the net shrink of the windows of the owner p_kind/p_owner_key in
-- the calling transaction, for a statement that deleted p_deleted of them: p_deleted less the
-- owner's windows this transaction inserted - an embeddings row whose xmin is the transaction's and
-- whose vector is not yet written - and never below 0. refs.windowsStatement writes an owner's
-- windows in one statement: it deletes those whose id the new set lacks and calls
-- embeddings_enqueue_window for the rest, which leaves a window whose text is unchanged as it is (its
-- xmin stays older) and rewrites a reworded one in place, keeping its old vector until the worker
-- re-embeds it, so the vector test leaves the reworded windows out and counts only new ids. A rewrite
-- under fresh block ids nets 0; a section removed and not replaced nets its size. The statement-level
-- delete reads it for a surviving owner's observation (meaning_vectors_shrink_seen), and for nothing
-- else (store.TestTheNetShrinkOfAnOwnersWindows).
create function public.meaning_vectors_net_removed(p_kind text, p_owner_key text, p_deleted bigint) returns bigint
language sql as $$
  select greatest(coalesce(p_deleted, 0) - (
    select count(*) from public.embeddings e
     where e.kind = p_kind and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
       and split_part(e.id, '#', 1) = p_owner_key
       and e.xmin = (pg_current_xact_id()::text::bigint % 4294967296)::text::xid
       and e.embedding is null), 0)
$$;
