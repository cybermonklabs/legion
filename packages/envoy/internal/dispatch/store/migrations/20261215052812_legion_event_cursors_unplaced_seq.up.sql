-- 20261215052812_legion_event_cursors_unplaced_seq.up.sql — the stream position a whole read's
-- replay gave a Legion project's cursor whose baseline the stream does not place, kept while that
-- position and that baseline stand.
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
-- one such a move set before; null for none. While stream_seq equals it, the next read's replay
-- judges the late rows past it as it judges them for a cursor with no stream position, takes every
-- message past it as stored after the baseline, and counts the store's messages at or below it only
-- in the order of the store's sequence (legion's cursor.baselineUnplaced). A move of stream_seq to
-- another position leaves the two apart, and the column no longer counts. A whole read that moves the
-- cursor places its new baseline, and writes the column null, as a write of the setting that
-- resets the cursor does (legion's cursor.afterRead, cursor.reset).
--
-- legion_event_cursors_unplaced_seq_stale, a trigger before updates naming last_seq, run, state_id
-- or state_url, sets it null where the update changes any of them: the baseline moved, as a write
-- of an earlier build that names no unplaced_seq can move it. An insert names the column itself,
-- or leaves it null.
--
-- Expand only (cmd/dispatch/README.md, "Database migrations"): a nullable column with no default is
-- a catalog change that rewrites no row, and the trigger reads and writes only the row its update
-- writes. The ALTER takes ACCESS EXCLUSIVE on legion_event_cursors for the catalog write alone, and
-- the trigger's creation SHARE ROW EXCLUSIVE, under the runner's lock_timeout. Rolling back past it
-- is an image rollback alone: the release before neither reads nor writes the column, and the
-- trigger only clears it.
alter table legion_event_cursors add column unplaced_seq bigint;

create function legion_event_cursors_unplaced_seq_stale() returns trigger
language plpgsql as $$
begin
  if new.last_seq is distinct from old.last_seq
    or new.run is distinct from old.run
    or new.state_id is distinct from old.state_id
    or new.state_url is distinct from old.state_url then
    new.unplaced_seq := null;
  end if;
  return new;
end
$$;

create trigger legion_event_cursors_unplaced_seq_stale
  before update of last_seq, run, state_id, state_url on legion_event_cursors
  for each row
  execute function legion_event_cursors_unplaced_seq_stale();
