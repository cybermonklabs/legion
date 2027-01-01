-- 20261231213001_graph_tuples_person_nodes.up.sql: the trigger on graph_tuples that notes each tie
-- which can change person_nodes (20261231213000).
--
-- Its condition lets through a tie of a node to the person who wrote it or to a session it reached,
-- and a tie of a session to its person. Every write that a session proves states the last one again,
-- so its note carries the tie, and person_nodes_settle looks at the session's deliveries only where
-- the tie differs from the one before it.
--
-- No route ends a tie of a session to its person. Where a repair does, each comment the session
-- received is asked for every other session it reached, which takes long for a session of thousands.
--
-- A program that writes ties to people or to sessions in bulk commits at most about 1,000 in one
-- transaction: the time of the commit grows faster than their number (4,000 took 1.2 s, 16,000 took
-- 26.5 s).
--
-- The log only grows: a row that a repair deletes is one that a later row repeats, so a delete needs
-- no trigger. The release pass person-nodes-fill writes the rows of the ties stored before.
--
-- Locks: SHARE ROW EXCLUSIVE on graph_tuples alone, for this short transaction.
create function public.person_nodes_note_tie() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.kind = 'authored_by' then
    insert into public.person_node_notes (login, kind, id) values (new.to_id, new.from_kind, new.from_id);
  elsif new.kind = 'delivered_to' then
    insert into public.person_node_notes (session_id, kind, id) values (new.to_id, new.from_kind, new.from_id);
  else
    insert into public.person_node_notes (login, session_id, tie, asserted) values (new.to_id, new.from_id, new.seq, new.asserted);
  end if;
  return null;
end;
$$;

revoke execute on function public.person_nodes_note_tie() from public;

create constraint trigger person_nodes_note_tie
  after insert on public.graph_tuples
  deferrable initially deferred
  for each row
  when ((new.to_kind = 'person' and new.kind = 'authored_by')
    or (new.to_kind = 'session' and new.kind = 'delivered_to')
    or (new.to_kind = 'person' and new.kind = 'alias_of' and new.from_kind = 'session'))
  execute function public.person_nodes_note_tie();
