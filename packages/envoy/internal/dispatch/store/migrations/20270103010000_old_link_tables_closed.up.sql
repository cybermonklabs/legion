-- 20270103010000_old_link_tables_closed.up.sql: what refuses a new value in the seven old tables of links.
--
-- text_links holds each link of a text once. The tables refs, block_refs, comment_block_refs, ask_block_refs,
-- reference_excerpt_owed, reference_excerpt_backoff and reference_excerpt_freshness take no new value from here on, and
-- neither do the facts of graph_tuples that repeat such a link. Their rows stay until the release that deletes them. Until
-- then only the delete of a text takes rows away.
--
-- old_links_closed refuses the write that fires it, and names text_links. The next files install it, one for each table,
-- because most of these tables are seldom free and a migration locks no second one. repeats_text_link says which facts of
-- graph_tuples repeat a link of a text.
--
-- This file ends the triggers that write a row of text_links back into the old tables, before any file closes one: a save
-- of the release before, which still runs, would fail on the first closed table.
--
-- The release before writes none of these tables and no such fact, so it serves beside this schema, and a rollback is an
-- image rollback to it. A release before that one cannot save a text here: dispatch-build-pins.txt holds the floor.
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
