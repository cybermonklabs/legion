-- 20270102083500_old_link_tables_closed.up.sql: text_links alone holds the links of texts from here on.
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
-- A text can still stand open here, because a server of an older build saved it after 20270102083000 had run, or because
-- its links are too many for one call. Nobody does it again after this file. So this file does, with the function of the
-- job, and refuses if one stays open. It refuses at once where no comparison shows both sides to be equal, for the reasons
-- that 20270102083000 names. Until it ends, no save writes a link or opens a text. Both locks wait for the saves that run.
--
-- old_links_closed refuses the write that fires it, and names text_links. repeats_text_link says which facts of
-- graph_tuples repeat a link of a text.
--
-- The release before writes none of the older places itself, so it serves beside this schema, and a rollback is an image
-- rollback to it. A release before that one cannot save a text here: dispatch-build-pins.txt holds the floor.
set local lock_timeout = '500ms';

update public.table_copies set ended_at = now() where copy = 'text_links';
lock table public.text_links, public.table_copy_open in share row exclusive mode;

do $$
declare
  text record;
  still_open text;
begin
  if (exists (select from public.table_copies where copy = 'text_links'
        and (copied_at is null or compared_at is null or place ->> 'stage' is distinct from 'both-ways'))
      or exists (select from public.table_copy_open where copy = 'text_links' and why = 'differs')
      or exists (select from public.text_links where to_kind in ('ask_block', 'comment_block', 'lens_block')))
    and (exists (select from public.refs) or exists (select from public.block_refs)
      or exists (select from public.comment_block_refs) or exists (select from public.ask_block_refs)) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'nothing shows that text_links holds every link of refs, block_refs, comment_block_refs and ask_block_refs',
      hint = 'Let the servers of legion-envoy-vRELEASE-2 run on this database, with no older one beside them, until table_copies.compared_at holds a time for text_links and its place names the stage both-ways. Where table_copy_open holds a text_links item as differs, find out why the two places differ. Then migrate again.';
  end if;
  for text in select kind, id from public.table_copy_open where copy = 'text_links' order by kind, id loop
    while public.text_links_follow(text.kind, text.id::uuid, true) loop
    end loop;
  end loop;
  select string_agg(format('%s %s %s', kind, id, detail), ', ' order by kind, id) into still_open
  from (select kind, id, detail from public.table_copy_open where copy = 'text_links' order by kind, id limit 20) item;
  if still_open is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'text_links does not hold every link of these texts: ' || still_open,
      hint = 'Each text stands with the code of its error. Repair its cause, then migrate again.';
  end if;
end
$$;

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
