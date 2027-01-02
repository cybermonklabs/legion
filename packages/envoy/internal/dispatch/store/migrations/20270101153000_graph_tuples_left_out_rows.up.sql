-- A row of graph_tuples can hold no writer: it is then the actor of the row's event (dispatch_event_actor).
--
-- dispatch_visible_block_live_placement answers the first part_of of a block, by its seq, where the block's first state,
-- live, is read from that row, and null where it is not. "First" is the order of seq, never of the times. It reads with
-- its caller's rights, so the store census can ask it, which a login that holds dispatch_reader alone may run.
--
-- dispatch_block_live_placement gives the same answer with the rights of the tables' owner, because whoever sees the
-- block gets its state, also where the reader does not see the block that holds it. The writers of graph_tuples ask it, and
-- so must a read that takes a block's state or its join of its document from that row. It answers for any block, so the
-- statement that calls it must have checked that the reader sees the block. It is closed to PUBLIC and open to the request
-- role alone.
--
-- The file changes no stored row. legion-envoy-v91.0.0 is the first release that reads a row without a writer, and an
-- earlier one fails on such a row. A release from that one on that writes each row with its writer serves beside this
-- schema, and a rollback is an image rollback to it.
--
-- Dropping the constraint writes the catalog alone, but it waits for the open reads and writes of graph_tuples, and later
-- ones wait behind it. So a try gives up after half a second, with nothing applied, and the runner tries again. The
-- functions come first, so that the table is not locked while they are made.
set local lock_timeout = '500ms';

create function public.dispatch_visible_block_live_placement(block text) returns bigint
language sql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
  select placed.seq
  from (
    select first.seq, first.source_event
    from public.graph_tuples first
    where first.from_kind = 'block' and first.from_id = block and first.kind = 'part_of' and first.to_kind <> 'value'
    order by first.seq
    limit 1
  ) placed
  where placed.source_event <> 0 and coalesce((
    select stated.seq > placed.seq
       and (stated.to_id = 'gone' or stated.to_id <> 'live' and stated.source_event <> placed.source_event)
    from public.graph_tuples stated
    where stated.from_kind = 'block' and stated.from_id = block and stated.kind = 'state' and stated.to_kind = 'value'
    order by stated.seq
    limit 1
  ), true)
$$;
revoke execute on function public.dispatch_visible_block_live_placement(text) from public;
grant execute on function public.dispatch_visible_block_live_placement(text) to dispatch_app, dispatch_reader;

create function public.dispatch_block_live_placement(block text) returns bigint
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$ select public.dispatch_visible_block_live_placement(block) $$;
revoke execute on function public.dispatch_block_live_placement(text) from public;
grant execute on function public.dispatch_block_live_placement(text) to dispatch_app;

-- A build that reads who from this table alone fails on a row without one. legion-envoy-v91.0.0 is the first release that
-- reads the writer from the event everywhere.
-- squawk-ignore ban-drop-not-null
alter table public.graph_tuples alter column who drop not null;
