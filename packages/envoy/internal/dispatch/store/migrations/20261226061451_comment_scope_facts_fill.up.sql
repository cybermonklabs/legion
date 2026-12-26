-- 20261226061451_comment_scope_facts_fill.up.sql
--
-- The comment-scope-facts-fill release pass's fill of comment_scope_facts and
-- comment_scope_dependencies (20261226055917), for the comments stored before their triggers went
-- live: its cursor row and the function one batch of it runs (store.FillCommentScopeFacts). The
-- pass ends before the release serves, since a page reads the facts and walks nothing.

-- The highest comment id the fill has passed, null before its first batch. The fill is owed while
-- the row is there, and the batch that finds no comment above it deletes it. It is inserted
-- whatever comments holds, so an empty database owes a fill of nothing.
create table public.comment_scope_facts_fill (
  singleton boolean primary key default true check (singleton),
  id uuid
);
insert into public.comment_scope_facts_fill default values;

-- comment_scope_facts_fill_batch passes the next `size` comments above the cursor and answers how
-- many. It takes their rows without waiting: a writer may hold one and next want another the batch
-- took, and waiting for it could end that writer's request with a deadlock. A row held elsewhere
-- ends the whole statement with 55P03, its row locks, its writes and the cursor's move undone.
--
-- Its guards are all shared. Every other writer of these facts takes their guards exclusive, and
-- the cursor row, held to the commit, keeps a second fill out, so the batch holds up only writes
-- that move what it reads.
create function public.comment_scope_facts_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed uuid;
  batch uuid[];
begin
  select f.id into passed from public.comment_scope_facts_fill f for update;
  if not found then
    return 0;
  end if;
  if passed is null then
    select array_agg(taken.id order by taken.id) into batch
      from (select c.id from public.comments c order by c.id limit size) taken;
  else
    select array_agg(taken.id order by taken.id) into batch
      from (select c.id from public.comments c where c.id > passed order by c.id limit size) taken;
  end if;
  if batch is null then
    delete from public.comment_scope_facts_fill;
    return 0;
  end if;
  perform 1 from public.comments c where c.id = any(batch) order by c.id for share nowait;
  perform public.comment_hydration_tables_ready();
  insert into pg_temp.comment_hydration_changed (identity, dependents)
    select 'comment/' || taken.id::text, false from unnest(batch) as taken (id);
  perform public.comment_hydration_acquire(false);
  perform public.comment_hydration_refresh();
  delete from pg_temp.comment_hydration_changed;
  update public.comment_scope_facts_fill set id = batch[cardinality(batch)];
  return cardinality(batch);
end $$;
