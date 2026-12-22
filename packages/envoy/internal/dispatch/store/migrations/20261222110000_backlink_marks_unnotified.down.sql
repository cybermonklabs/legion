-- 20261222110000_backlink_marks_unnotified.down.sql: backlink_mark_links and backlink_mark_pending as
-- 20261221015400_backlink_counts made them, each notifying dispatch_backlink_marks where it wrote a
-- row, for a rollback past this release, whose worker is woken by that notification.
create or replace function public.backlink_mark_links(p_kinds text[], p_ids text[]) returns void
language plpgsql as $$
declare
  marked bigint;
  pending bigint;
begin
  if p_ids is null then
    return;
  end if;
  insert into public.backlink_marks (target_kind, target_id)
  select distinct 'ask', a.ask
  from (
    select case when t.kind = 'ask' then t.id else public.backlink_ask_of_part(t.id) end as ask
    from unnest(p_kinds, p_ids) as t (kind, id)
    union all
    select p.ask_id::text
    from unnest(p_kinds, p_ids) as t (kind, id)
    join public.ask_blocks p on p.node_id = t.id
    where t.kind = 'ask_block'
  ) a
  where a.ask is not null;
  get diagnostics marked = row_count;
  insert into public.backlink_pending (kind, key)
  select distinct 'ask_block_target', t.id
  from unnest(p_kinds, p_ids) as t (kind, id)
  where t.kind = 'ask_block' and public.backlink_ask_of_part(t.id) is null;
  get diagnostics pending = row_count;
  if marked + pending > 0 then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
end $$;

create or replace function public.backlink_mark_pending(p_kind text, p_keys text[]) returns void
language plpgsql as $$
declare
  pending bigint;
begin
  insert into public.backlink_pending (kind, key)
  select distinct p_kind, k.key from pg_catalog.unnest(p_keys) as k (key) where k.key is not null;
  get diagnostics pending = row_count;
  if pending > 0 then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
end $$;
