create table public.comment_scope_facts_fill (
  singleton boolean primary key default true check (singleton),
  id uuid
);
insert into public.comment_scope_facts_fill default values;

-- Waiting after taking another source row can make a serving writer the deadlock victim.
-- NOWAIT rolls back the complete batch and its cursor so the release can retry it unchanged.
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
