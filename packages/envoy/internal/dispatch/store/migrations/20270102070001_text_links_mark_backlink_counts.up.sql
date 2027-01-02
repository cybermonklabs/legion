-- The kept counts of the links into a question (backlink_counts) read text_links. Each change of a link into a
-- question or a part of one marks that question, as the triggers backlink_mark_block_refs_* do for block_refs,
-- which stay for the build before. text_links names a part of a question a block, and backlink_marks an ask_block. A
-- new name of the same target marks nothing.
--
-- It runs as its owner, so that a writer who may not see a link's target still marks it.
create function public.backlink_mark_text_links() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  kinds text[];
  ids text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct case when r.to_kind = 'block' and r.to_id like 'ask/%' then 'ask_block' else r.to_kind end as to_kind, r.to_id from new_rows r
          where r.to_kind in ('ask', 'ask_block') or r.to_kind = 'block' and r.to_id like 'ask/%') c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct case when r.to_kind = 'block' and r.to_id like 'ask/%' then 'ask_block' else r.to_kind end as to_kind, r.to_id from old_rows r
          where r.to_kind in ('ask', 'ask_block') or r.to_kind = 'block' and r.to_id like 'ask/%') c;
  else
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      (select r.from_kind, r.from_id, r.block_id, r.kind, case when r.to_kind = 'block' and r.to_id like 'ask/%' then 'ask_block' else r.to_kind end as to_kind, r.to_id from old_rows r
        except all select r.from_kind, r.from_id, r.block_id, r.kind, case when r.to_kind = 'block' and r.to_id like 'ask/%' then 'ask_block' else r.to_kind end as to_kind, r.to_id from new_rows r)
      union all
      (select r.from_kind, r.from_id, r.block_id, r.kind, case when r.to_kind = 'block' and r.to_id like 'ask/%' then 'ask_block' else r.to_kind end as to_kind, r.to_id from new_rows r
        except all select r.from_kind, r.from_id, r.block_id, r.kind, case when r.to_kind = 'block' and r.to_id like 'ask/%' then 'ask_block' else r.to_kind end as to_kind, r.to_id from old_rows r)
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  end if;
  perform public.backlink_mark_links(kinds, ids);
  return null;
end $$;

revoke all on function public.backlink_mark_text_links() from public;

set local lock_timeout = '3s';

create trigger backlink_mark_text_links_insert after insert on public.text_links
  referencing new table as new_rows for each statement execute function public.backlink_mark_text_links();
create trigger backlink_mark_text_links_update after update on public.text_links
  referencing old table as old_rows new table as new_rows for each statement execute function public.backlink_mark_text_links();
create trigger backlink_mark_text_links_delete after delete on public.text_links
  referencing old table as old_rows for each statement execute function public.backlink_mark_text_links();
create trigger backlink_mark_text_links_truncate before truncate on public.text_links
  for each statement execute function public.backlink_mark_truncate();

-- A count is trusted only while every write marks it, those of a session that replays another database's writes too.
alter table public.text_links
  enable always trigger backlink_mark_text_links_insert,
  enable always trigger backlink_mark_text_links_update,
  enable always trigger backlink_mark_text_links_delete,
  enable always trigger backlink_mark_text_links_truncate;
