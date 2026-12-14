-- 20261211023000_refs_result_forms_owed.up.sql
-- Text owed an index that reads `dispatch://result/<uuid>`. The previous release deletes the
-- result's block edge when it indexes that text, then settles refs_forms_owed and clears the
-- rows relayed into refs_decisions_forms_owed and refs_store_forms_owed. It knows nothing of this
-- queue, so 20261211023100's relay leaves the source owed here until this build indexes its whole
-- text, its blocks included. This build clears the row after its delete from refs_forms_owed, in
-- the existing statement that clears the other relayed queues (refs.queueSettleSourceOwed).
-- This migration creates only the queue and its ordered-drain index; the next migration takes
-- refs_forms_owed's trigger lock in a separate transaction.
-- kept for one release: result-forms-ref-repair
create table refs_result_forms_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
create index refs_result_forms_owed_enqueued on refs_result_forms_owed (enqueued_at, kind, id);
