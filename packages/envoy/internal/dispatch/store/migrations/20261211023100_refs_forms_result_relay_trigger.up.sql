-- 20261211023100_refs_forms_result_relay_trigger.up.sql
-- Relay every deleted refs_forms_owed row for a surviving source into refs_result_forms_owed.
-- The previous release settles that first queue and clears both the Decisions and store forms
-- queues without restoring result block edges. It cannot clear this queue, which only a build
-- that reads `dispatch://result/<uuid>` drains. This build clears its own relayed row in the
-- statement after the delete from refs_forms_owed: a statement trigger fires after its statement,
-- so a delete beside that first delete would run before the relay.
-- As in 20261206140100, a gone source owes no text, an issue message needs its issue, and a row
-- already owed keeps its enqueued_at. The statement trigger inserts once even for a bulk delete.
-- This migration takes refs_forms_owed's SHARE ROW EXCLUSIVE trigger lock alone, bounded by the
-- migration runner's lock timeout. It rewrites no stored row.
-- kept for one release: result-forms-ref-repair
create or replace function refs_result_forms_relay() returns trigger language plpgsql as $$
begin
  insert into refs_result_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger refs_forms_owed_result_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_result_forms_relay();
