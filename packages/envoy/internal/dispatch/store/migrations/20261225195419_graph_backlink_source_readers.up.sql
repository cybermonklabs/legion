-- A stored count without source-reader metadata is not reusable by a request reader.

alter table public.backlink_counts add column source_restricted boolean;

create or replace function public.dispatch_backlink_source_reader_changed() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  v_kind text := case tg_table_name when 'asks' then 'ask' else 'comment' end;
begin
  perform public.backlink_mark_pending('graph_node', array[v_kind || ':' || new.id::text]);
  if tg_table_name = 'asks' then
    perform public.backlink_mark_pending('graph_node', array(
      select 'ask_block:' || b.node_id from public.ask_blocks b where b.ask_id = new.id
    ));
    insert into public.backlink_marks (target_kind, target_id) values ('ask', new.id::text);
  else
    perform public.backlink_mark_pending('graph_node', array(
      select 'comment_block:' || b.node_id from public.comment_blocks b where b.comment_id = new.id
    ));
  end if;
  return null;
end
$$;

revoke all on function public.dispatch_backlink_source_reader_changed() from public;

create trigger dispatch_backlink_ask_source_reader_changed
  after update of reader_person on public.asks
  for each row when (old.reader_person is distinct from new.reader_person)
  execute function public.dispatch_backlink_source_reader_changed();
create trigger dispatch_backlink_comment_source_reader_changed
  after update of reader_person on public.comments
  for each row when (old.reader_person is distinct from new.reader_person)
  execute function public.dispatch_backlink_source_reader_changed();

alter table public.asks enable always trigger dispatch_backlink_ask_source_reader_changed;
alter table public.comments enable always trigger dispatch_backlink_comment_source_reader_changed;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (source_restricted) on public.backlink_counts to dispatch_reader;
  end if;
end
$$;
insert into public.backlink_pending (kind, key) values ('everything', '');

