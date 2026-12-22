-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:3da5722371e425911472e41aa54707d08cda4b26f0ca82b4c58ecd7195b52599
-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:0d2db67f772c34e6dff7eed48ad0b2a5ba62843388d07e9572f4d742efc2b06d
-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:fb90ad49d276e6aae87bdd553acf84630c75168405a631d76794c5d96944b34f
-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:0cda8436d2c45c1a0370197b40ce3106890e4f5415f6bda4cdf862bd42d43276
-- 20261211023100_refs_forms_result_relay_trigger.up.sql
-- Relay every deleted refs_forms_owed row for a surviving source into refs_result_forms_owed.
-- The previous release settles that first queue and clears both the Decisions and store forms
-- queues without restoring result block edges. It cannot clear this queue, which only a build
-- that reads `dispatch://result/<uuid>` drains. This build clears its own relayed row in the
-- statement after the delete from refs_forms_owed: a statement trigger fires after its statement,
-- so a delete beside that first delete would run before the relay. That statement is the one that
-- clears the Decisions and store forms queues (refs.settleRelayedFormsStatement, which
-- refs.queueSettleSourceOwed and ItemIndexing.queueRecordIndexed run). A physical document
-- removal clears those queues and this one in one statement (refs.ForgetDocument).
-- As in 20261206140100, a gone source owes no text, an issue message needs its issue, and a row
-- already owed keeps its enqueued_at. The statement trigger inserts once even for a bulk delete.
-- The forms duty drains this queue in the order docs.newFormsDrains gives, indexing each document
-- with this build's own pass (docs.drainFormsDocument), under its own lease, `refs-forms-result`
-- (docs.RefsFormsLease). The release before drains every queue but this one under
-- `refs-forms-store`, and older builds drain fewer under `refs-forms-decisions` or `refs-forms`;
-- under a shared lease a period such a build served would skip this build's pass (duty.Exclusive)
-- and leave this queue waiting. After a rollback to the release before the relay keeps writing
-- rows that build cannot clear, for a later build to drain.
-- This migration takes refs_forms_owed's SHARE ROW EXCLUSIVE trigger lock alone, bounded by the
-- migration runner's lock timeout, and holds that table's writes behind it until it commits. It
-- rewrites no stored row.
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
