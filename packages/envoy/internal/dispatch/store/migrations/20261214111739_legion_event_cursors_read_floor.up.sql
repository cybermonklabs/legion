-- 20261214111739_legion_event_cursors_read_floor.up.sql — the earliest stream end a whole read of a
-- Legion project read before it asked the daemon, kept while the cursor's baseline stands.
--
-- read_floor is the least of the notification stream's last sequences on the state lanes that the
-- whole reads of the project read before each asked its daemon (legion's writeReadStart), since
-- the cursor's baseline last moved; null for none. Every such read began after that baseline was
-- set, so a state message of the project stored above read_floor reached the stream after the
-- baseline, and a read that a cut or a restart ended before it recorded anything leaves the next
-- read that ordering (legion's placement step, wholeRead.floor). A read whose stream end could not be
-- read leaves it as it is.
--
-- legion_event_cursors_read_floor_stale, a trigger before updates naming last_seq, run, state_id
-- or state_url, sets it null where the update changes any of them: the baseline moved, and a later
-- read's floor orders the messages after the new one. An insert names the column itself, or leaves
-- it null.
--
-- Expand only (cmd/dispatch/README.md, "Database migrations"): a nullable column with no default is
-- a catalog change that rewrites no row, and the trigger reads and writes only the row its update
-- writes. The ALTER takes ACCESS EXCLUSIVE on legion_event_cursors for the catalog write alone, and
-- the trigger's creation SHARE ROW EXCLUSIVE, under the runner's lock_timeout. Rolling back past it
-- is an image rollback alone: the release before neither reads nor writes the column, and the
-- trigger only clears it.
alter table legion_event_cursors add column read_floor bigint;

create function legion_event_cursors_read_floor_stale() returns trigger
language plpgsql as $$
begin
  if new.last_seq is distinct from old.last_seq
    or new.run is distinct from old.run
    or new.state_id is distinct from old.state_id
    or new.state_url is distinct from old.state_url then
    new.read_floor := null;
  end if;
  return new;
end
$$;

create trigger legion_event_cursors_read_floor_stale
  before update of last_seq, run, state_id, state_url on legion_event_cursors
  for each row
  execute function legion_event_cursors_read_floor_stale();
