-- 20261229063001_events_person_answers.up.sql: the triggers on events that keep the answers of
-- person_answers (20261229063000).
--
-- Every write of Dispatch appends an event, so each trigger's condition lets only an ask.answered
-- event call its function, and a call writes at most one row.
--   - An insert keeps the answer, unless the row already holds a lower event id of the same answer.
--   - An update of what a row is made from, and a delete, take the event's row away and keep the
--     answer's lowest remaining event, which events_ask_payload_id finds by the ask. No route makes
--     such a write. The publisher's own updates of an event set none of the columns named here.
--   - A truncate, which resets the event log, takes the rows of every answer away.
--
-- Locks: SHARE ROW EXCLUSIVE on events alone, for this short transaction. A statement here reads no
-- row of events: store.FillPersonAnswers writes the rows of the events stored before.
create function public.person_answers_event_written() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.person_answers_keep_events(array[new.id]);
  return null;
end;
$$;

create function public.person_answers_event_changed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.person_answers kept
  where kept.event_id = old.id
    and kept.ask_id = case when pg_input_is_valid(old.payload->>'id', 'uuid') then (old.payload->>'id')::uuid end;
  perform public.person_answers_keep_events(array(
    select e.id from public.events e
    where e.type = 'ask.answered' and e.payload->>'id' in (old.payload->>'id', new.payload->>'id')));
  return null;
end;
$$;

create function public.person_answers_events_truncated() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.person_answers where event_id is not null;
  return null;
end;
$$;

revoke execute on function public.person_answers_event_written() from public;
revoke execute on function public.person_answers_event_changed() from public;
revoke execute on function public.person_answers_events_truncated() from public;

create trigger person_answers_event_written
  after insert on public.events
  for each row
  when (new.type = 'ask.answered')
  execute function public.person_answers_event_written();

create trigger person_answers_event_updated
  after update of id, type, actor, payload, created_at on public.events
  for each row
  when ((old.type = 'ask.answered' or new.type = 'ask.answered')
    and (old.id, old.type, old.actor, old.payload, old.created_at)
      is distinct from (new.id, new.type, new.actor, new.payload, new.created_at))
  execute function public.person_answers_event_changed();

create trigger person_answers_event_deleted
  after delete on public.events
  for each row
  when (old.type = 'ask.answered')
  execute function public.person_answers_event_changed();

create trigger person_answers_events_truncated
  after truncate on public.events
  for each statement
  execute function public.person_answers_events_truncated();
