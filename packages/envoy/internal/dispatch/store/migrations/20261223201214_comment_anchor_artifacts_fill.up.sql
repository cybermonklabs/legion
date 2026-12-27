create table public.comment_anchor_artifacts_fill (
  singleton boolean primary key default true check (singleton),
  id uuid
);
insert into public.comment_anchor_artifacts_fill default values;

create function public.comment_anchor_artifacts_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed uuid;
  batch uuid[];
begin
  select id into passed from public.comment_anchor_artifacts_fill for update;
  if not found then
    return 0;
  end if;
  if passed is null then
    select array_agg(taken.id order by taken.id) into batch
      from (
        (select c.id from public.comments c
          where c.issue_key is not null and c.anchor->>'artifact_id' is not null
          order by c.id limit size)
        union
        (select kept.comment_id from public.comment_anchor_artifacts kept
          order by kept.comment_id limit size)
        order by 1 limit size
      ) taken;
  else
    select array_agg(taken.id order by taken.id) into batch
      from (
        (select c.id from public.comments c
          where c.id > passed
            and c.issue_key is not null and c.anchor->>'artifact_id' is not null
          order by c.id limit size)
        union
        (select kept.comment_id from public.comment_anchor_artifacts kept
          where kept.comment_id > passed
          order by kept.comment_id limit size)
        order by 1 limit size
      ) taken;
  end if;
  if batch is null then
    delete from public.comment_anchor_artifacts_fill;
    return 0;
  end if;
  perform 1 from public.comments c where c.id = any(batch) order by c.id for share nowait;
  perform 1 from public.comment_anchor_artifacts kept
    where kept.comment_id = any(batch) order by kept.comment_id for update nowait;
  delete from public.comment_anchor_artifacts kept
   where kept.comment_id = any(batch)
     and not exists (
       select 1 from public.comments c where c.id = kept.comment_id
         and c.issue_key is not null and c.anchor->>'artifact_id' is not null
     );
  insert into public.comment_anchor_artifacts as kept (comment_id, issue_key, artifact_id, created_at)
  select c.id, c.issue_key, c.anchor->>'artifact_id', c.created_at
    from public.comments c
   where c.id = any(batch) and c.issue_key is not null and c.anchor->>'artifact_id' is not null
     for share of c nowait
  on conflict (comment_id) do update
    set issue_key = excluded.issue_key, artifact_id = excluded.artifact_id, created_at = excluded.created_at
    where (kept.issue_key, kept.artifact_id, kept.created_at)
          is distinct from (excluded.issue_key, excluded.artifact_id, excluded.created_at);
  update public.comment_anchor_artifacts_fill set id = batch[cardinality(batch)];
  return cardinality(batch);
end;
$$;
