-- 20270102065000_old_link_tables_closed.up.sql: text_links alone holds the links of texts from here on.
--
-- Until now each link of a text stood in text_links and in the older places too: the tables refs, block_refs,
-- comment_block_refs, ask_block_refs and message_block_refs, the passages beside them, and the facts of graph_tuples that
-- repeat a link. Triggers carried each write over, both ways, and a job compared the two sides. This file ends all of that,
-- and the next ones close the older places, one file for each table. Their rows stay until the release that deletes them.
-- Until then only the delete of a text takes rows away.
--
-- The order matters. A server of the release before still runs, and its saves write text_links. While a trigger carried
-- such a write into a closed table, the save would fail. So the functions of those triggers do nothing from this file on,
-- and each trigger goes with the file that locks its table. ended_at tells the job of the release before to stop. It
-- would find each later link in text_links alone, and the copy would take it away.
--
-- old_links_closed refuses the write that fires it, and names text_links. repeats_text_link says which facts of
-- graph_tuples repeat a link of a text.
--
-- The release before writes none of the older places itself, so it serves beside this schema, and a rollback is an image
-- rollback to it. A release before that one cannot save a text here: dispatch-build-pins.txt holds the floor.
set local lock_timeout = '500ms';

update public.table_copies set ended_at = now() where copy = 'text_links';
delete from public.table_copy_open where copy = 'text_links';

create or replace function public.text_links_back() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.text_links_back_decided() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.artifact_versions_owe_excerpts() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.text_links_follow_row() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;

create or replace function public.text_links_held(of_kind text, of_id uuid, of_kinds text[] default null) returns setof public.text_links
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if of_kinds is null then
    return query select l.* from public.text_links l where l.from_kind = of_kind and l.from_id = of_id;
  else
    return query select l.* from public.text_links l
      where l.from_kind = of_kind and l.from_id = of_id and l.kind <> 'mentions' and l.kind = any(of_kinds);
  end if;
end;
$$;

drop function public.text_links_follow(text, uuid, boolean);
drop function public.text_links_walk(text, uuid, jsonb);
drop function public.text_links_large(text, uuid);

create function public.old_links_closed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp
as $$
begin
  raise exception using errcode = 'object_not_in_prerequisite_state',
    message = pg_catalog.format('%s takes no link of a text any more', tg_table_name),
    hint = 'Write the link to text_links.';
end;
$$;

revoke execute on function public.old_links_closed() from public;

create function public.repeats_text_link(from_kind text, from_id text, kind text, to_kind text) returns boolean
language sql immutable parallel safe
return to_kind <> 'value' and (
  from_kind = 'block' and from_id not like 'lens/%'
    and kind in ('mentions', 'attests', 'needs', 'parent', 'serves', 'shaped', 'from_ask')
  or from_kind = 'ask' and kind = 'shaped');

grant execute on function public.repeats_text_link(text, text, text, text) to dispatch_app;
