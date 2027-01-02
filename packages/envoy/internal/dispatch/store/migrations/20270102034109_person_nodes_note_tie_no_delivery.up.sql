-- 20270102034109_person_nodes_note_tie_no_delivery.up.sql: the trigger of person_nodes on graph_tuples passes over the
-- link delivered_to.
--
-- The triggers of 20270102034108 note each delivery from its own record, so the link made a second note of each.
--
-- drop trigger takes ACCESS EXCLUSIVE on graph_tuples, for a change of the catalog alone, and open transactions can delay
-- it. So the wait ends after 500 ms and the runner tries again.
set local lock_timeout = '500ms';
drop trigger person_nodes_note_tie on public.graph_tuples;

create or replace function public.person_nodes_note_tie() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.kind = 'authored_by' then
    insert into public.person_node_notes (login, kind, id) values (new.to_id, new.from_kind, new.from_id);
  else
    insert into public.person_node_notes (login, session_id, tie, asserted) values (new.to_id, new.from_id, new.seq, new.asserted);
  end if;
  return null;
end;
$$;

create constraint trigger person_nodes_note_tie
  after insert on public.graph_tuples
  deferrable initially deferred
  for each row
  when ((new.to_kind = 'person' and new.kind = 'authored_by')
    or (new.to_kind = 'person' and new.kind = 'alias_of' and new.from_kind = 'session'))
  execute function public.person_nodes_note_tie();
