-- 20270102085500_text_editions_mark_backlink_counts.up.sql — a part that comes or goes marks the count of its question.
--
-- The kept counts of the links into a question (backlink_counts) read the parts of the question from text_editions.
-- Each statement that gives a question a part or takes one away marks that question, as the triggers
-- backlink_mark_ask_blocks_* do for ask_blocks, which stay for the build before. A link out of a part needs no mark
-- here: it is a row of text_links, whose own triggers mark what it reaches.
create function public.backlink_mark_text_editions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  asks text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct r.ask_id::text) into asks
    from new_rows r where r.ask_id is not null and r.words_in = 'item' and pg_catalog.cardinality(r.part_ids) > 0;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct r.ask_id::text) into asks
    from old_rows r where r.ask_id is not null and r.words_in = 'item' and pg_catalog.cardinality(r.part_ids) > 0;
  else
    select pg_catalog.array_agg(distinct c.ask_id::text) into asks
    from (
      (select r.ask_id, pg_catalog.unnest(r.part_ids) from old_rows r where r.ask_id is not null and r.words_in = 'item'
        except all select r.ask_id, pg_catalog.unnest(r.part_ids) from new_rows r where r.ask_id is not null and r.words_in = 'item')
      union all
      (select r.ask_id, pg_catalog.unnest(r.part_ids) from new_rows r where r.ask_id is not null and r.words_in = 'item'
        except all select r.ask_id, pg_catalog.unnest(r.part_ids) from old_rows r where r.ask_id is not null and r.words_in = 'item')
    ) c;
  end if;
  perform public.backlink_mark_links(pg_catalog.array_fill('ask'::text, array[coalesce(pg_catalog.cardinality(asks), 0)]), asks);
  return null;
end $$;

revoke all on function public.backlink_mark_text_editions() from public;

-- A save that holds the table makes this release try again, which costs less than saves that wait behind it.
set local lock_timeout = '3s';

create trigger backlink_mark_text_editions_insert after insert on public.text_editions
  referencing new table as new_rows for each statement execute function public.backlink_mark_text_editions();
create trigger backlink_mark_text_editions_update after update on public.text_editions
  referencing old table as old_rows new table as new_rows for each statement execute function public.backlink_mark_text_editions();
create trigger backlink_mark_text_editions_delete after delete on public.text_editions
  referencing old table as old_rows for each statement execute function public.backlink_mark_text_editions();
create trigger backlink_mark_text_editions_truncate before truncate on public.text_editions
  for each statement execute function public.backlink_mark_truncate();

-- A count is trusted only while every write marks it, those of a session that replays another database's writes too.
alter table public.text_editions
  enable always trigger backlink_mark_text_editions_insert,
  enable always trigger backlink_mark_text_editions_update,
  enable always trigger backlink_mark_text_editions_delete,
  enable always trigger backlink_mark_text_editions_truncate;
