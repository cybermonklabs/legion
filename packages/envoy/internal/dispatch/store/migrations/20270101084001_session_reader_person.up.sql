-- 20270101084001_session_reader_person.up.sql: the one person whose use of a session is recorded is its stored reader, unless
-- the session was used before its row was made.
--
-- The first form also waited for a moment in session_history_complete, from which every use of a session was known. An
-- operator had to write that moment before the first limited person, and nobody does any more. A session from before its
-- row still gives nobody (seen_before), since a second person can have used it then.
--
-- No stored row changes. A row that got its keys before this keeps them until its next write, and has no reader where
-- this would give one.
--
-- session_history_complete and the trigger on it stay: the release before reads the table in `row-security status`.
create or replace function public.dispatch_session_reader_person(person text, first_at timestamptz, seen_before boolean) returns text
language sql immutable parallel safe security invoker as $$
  select case when not seen_before then person end
$$;
