-- 20261215052812_legion_event_cursors_unplaced_seq.up.sql — the stream position a whole read's
-- replay gave a Legion project's cursor whose baseline the stream does not place, kept while that
-- position and that baseline stand; and one trigger that clears it and read_floor where the
-- baseline moves.
--
-- Nothing in the notification stream places the baseline of a cursor with no stream position
-- (stream_seq null): a state message of its store at or below last_seq, of another run, may be a
-- late publish of a row that baseline holds (legion's storeOrder). A whole read's replay of such a
-- cursor records the messages it places after the baseline, which it keeps until the read's own
-- record, and moves stream_seq past each (legion's replayOne). Where the read is not recorded then,
-- because the process stops or the database refuses the record, the next read finds a cursor with
-- a stream position whose baseline the stream still does not place.
--
-- unplaced_seq is the stream_seq such a move set, on a cursor with no stream position or with the
-- one such a move set before, or a later one a fill moved it to past a message that does not place
-- the baseline either; null for none. While stream_seq equals it, the next read's replay judges the
-- late rows past it as it judges them for a cursor with no stream position, takes every message
-- past it as stored after the baseline, and counts the store's messages at or below it only in the
-- order of the store's sequence (legion's cursor.baselineUnplaced). Every move of the cursor writes
-- the column, and a whole read that moves the cursor places its new baseline and writes it null, as
-- a write of the setting that resets the cursor does (legion's moveCursor, cursor.afterRead,
-- cursor.reset).
--
-- legion_event_cursors_baseline_moved, a trigger before updates naming last_seq, run, state_id or
-- state_url, sets unplaced_seq and read_floor (migration 20261214111739) null where the update
-- changes any of them: the baseline moved, as a write of an earlier build, which names neither
-- column, can move it, and a later read's floor orders the messages after the new baseline. It
-- takes the place of 20261214111739's legion_event_cursors_read_floor_stale, which cleared
-- read_floor alone on the same updates and which no release has run: one function clears both. An
-- insert names each column itself, or leaves it null.
--
-- Expand only (cmd/dispatch/README.md, "Database migrations"): a nullable column with no default is
-- a catalog change that rewrites no row, and the trigger reads and writes only the row its update
-- writes. The ALTER takes ACCESS EXCLUSIVE on legion_event_cursors for the catalog write alone, as
-- the drop of the trigger it replaces does, and the new trigger's creation SHARE ROW EXCLUSIVE, all
-- under the runner's lock_timeout. Rolling back past it is an image rollback alone: the release
-- before neither reads nor writes either column, and the trigger only clears them.
alter table legion_event_cursors add column unplaced_seq bigint;

drop trigger legion_event_cursors_read_floor_stale on legion_event_cursors;
drop function legion_event_cursors_read_floor_stale();

create function legion_event_cursors_baseline_moved() returns trigger
language plpgsql as $$
begin
  if new.last_seq is distinct from old.last_seq
    or new.run is distinct from old.run
    or new.state_id is distinct from old.state_id
    or new.state_url is distinct from old.state_url then
    new.read_floor := null;
    new.unplaced_seq := null;
  end if;
  return new;
end
$$;

create trigger legion_event_cursors_baseline_moved
  before update of last_seq, run, state_id, state_url on legion_event_cursors
  for each row
  execute function legion_event_cursors_baseline_moved();
