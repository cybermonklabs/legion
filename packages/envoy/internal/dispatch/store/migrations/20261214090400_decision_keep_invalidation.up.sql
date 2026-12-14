-- 20261214090400_decision_keep_invalidation.up.sql
--
-- A Keep's current input (decision_keep_inputs, 20261214090207_capture_records) holds only
-- while the decision_keeps row it was written with stands as it was written. A write of that row
-- by another transaction, the release before this one's Keep writes included, which write no
-- input, invalidates the input: decision_keeps_owe_input deletes it and owes the Keep
-- (decision_keep_owed). It owes the Keep too where no input stands at all, so a Keep that the
-- release before writes is owed from its first write. A Keep write of this release writes
-- decision_keeps first and its new input after it, in the same transaction, and that insert
-- settles the owed row (decision_keep_inputs_settle_owed), so the Keep holds exactly one current
-- input and owes nothing. An input this transaction wrote stands through its own later
-- decision_keeps writes.
--
-- The update trigger runs only where an update changes the key or a field the input binds to
-- (text_sha256, changed_version, kept_by, kept_at), so a write that leaves them as they are keeps
-- the input. Both triggers run at once, not at the commit, because the Keep write's input insert
-- that follows would otherwise collide with the input they delete. The deletes they make are judged
-- at the commit by decision_keep_inputs' lifetime guard (20261214090324_capture_lifetime_guards),
-- which admits a delete whose own transaction owed the Keep or wrote its new input. A delete of a
-- Keep, or the cascade of its document's removal, runs neither trigger: the input stays an orphan
-- for the orphan cleanup, and decision_keep_owed's foreign key takes the owed row with the Keep.
--
-- No row of decision_keeps is read or written here: a Keep stored before this migration has no
-- input and owes nothing until the capture's bootstrap visits it or a later write owes it.
--
-- Locks: create trigger on decision_keeps takes SHARE ROW EXCLUSIVE until the migration commits,
-- which waits for the Keep writes in flight under the runner's lock_timeout, and the trigger on
-- decision_keep_inputs locks a table only this change writes.
create function decision_keeps_owe_input() returns trigger language plpgsql as $$
begin
  delete from public.decision_keep_inputs i
   where i.artifact_id = new.artifact_id and i.block_id = new.block_id
     and i.writer_txid <> pg_current_xact_id();
  if not exists (select 1 from public.decision_keep_inputs i
                  where i.artifact_id = new.artifact_id and i.block_id = new.block_id) then
    insert into public.decision_keep_owed (artifact_id, block_id)
    values (new.artifact_id, new.block_id)
    on conflict (artifact_id, block_id) do update set owed_txid = excluded.owed_txid;
  end if;
  return null;
end $$;

create function decision_keep_inputs_settle_owed() returns trigger language plpgsql as $$
begin
  delete from public.decision_keep_owed o
   where o.artifact_id = new.artifact_id and o.block_id = new.block_id;
  return null;
end $$;

create trigger decision_keeps_owe_input_inserted
  after insert on decision_keeps
  for each row
  execute function decision_keeps_owe_input();

create trigger decision_keeps_owe_input_updated
  after update of artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at on decision_keeps
  for each row
  when ((old.artifact_id, old.block_id, old.text_sha256, old.changed_version, old.kept_by, old.kept_at)
        is distinct from (new.artifact_id, new.block_id, new.text_sha256, new.changed_version, new.kept_by, new.kept_at))
  execute function decision_keeps_owe_input();

create trigger decision_keep_inputs_settle_owed
  after insert on decision_keep_inputs
  for each row
  execute function decision_keep_inputs_settle_owed();
