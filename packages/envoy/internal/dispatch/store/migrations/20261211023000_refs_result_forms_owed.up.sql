-- replaces: 20261211023000_refs_result_forms_owed.up.sql sha256:b40a00cbbb1d0d80b5c669aaf412421b0e1715910fef27f87126503a73878e6b
-- 20261211023000_refs_result_forms_owed.up.sql
-- Text owed an index that reads `dispatch://result/<uuid>`; an `artifact` row is a document at
-- its latest version. The previous release deletes the result's block edge when it indexes that
-- text, then settles refs_forms_owed and clears the rows relayed into refs_decisions_forms_owed and
-- refs_store_forms_owed. It knows nothing of this queue, so 20261211023100's relay leaves the
-- source owed here until this build indexes its whole text, blocks included, and clears the row in
-- the statement that clears the other relayed queues (refs.queueSettleSourceOwed). It creates only
-- this table and its drain index, touching no row; the next migration locks refs_forms_owed.
-- kept for one release: result-forms-ref-repair
create table refs_result_forms_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
create index refs_result_forms_owed_enqueued on refs_result_forms_owed (enqueued_at, kind, id);
