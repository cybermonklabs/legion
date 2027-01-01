-- 20270101022739_deploys_current_and_receipts.up.sql
--
-- Each deploys row says whether it is the current build of its repository and program, and a row
-- that an Apply receipt stored carries that receipt (delivery/deploy_current.go,
-- delivery/deploy_receipts.go). deploys stays the one table of deploys, and this adds no table
-- (INFRA-10496's answer for #16232).
--
--   current            true on the one row of each (repo, program) that is current, false on every
--                      other row; deploys_current_pair holds one true row to a pair. Every writer of
--                      this release keeps it in the transaction of its write, under the pair's writer
--                      lock, and clears the old row before it sets the new one: the route's insert,
--                      with or without a receipt, and the delivery reconcile's insert or rerun. For
--                      a pair that holds no receipt it is the greatest (deployed_at, id), recomputed
--                      at each write; for a pair that holds one, a receipt row takes it only with a
--                      strictly later Apply completion. This migration sets it on the row that this
--                      release's reader picks today, the greatest (deployed_at, id) of each pair.
--   receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key
--                      the Apply that the receipt names: its origin repository's GitHub id, its run
--                      and attempt, and its record key. With repo and program they are the durable
--                      key, unique where it is set (deploys_receipt_key). run_id and run_attempt keep
--                      their meaning, the delivery reconciler's run.
--   archive_digest     the digest of the archive that the verifier read.
--   order_outcome      what the write observed: current, superseded, same_clock or order_unresolved.
--   receipt_stored_at  when the receipt was stored.
--                      The seven are set together or not at all (deploys_receipt_whole): a row with
--                      none of them is an unkeyed observation, as every row before this release is.
--
-- The release before this one neither reads nor writes these columns. Its writes store current
-- false and no receipt, which no index or check here refuses, and leave current behind on their
-- pair; `envoy-dispatch deploy-pointer switch` reconciles every pair under the writers' locks and
-- refuses while one disagrees. The switch is one row of release_pass_receipts, under the pass
-- deploy-pointer-switch (DeployPointerSwitchPass); until it stands, current is read as the greatest
-- (deployed_at, id) of deploys, as the release before this one reads it, and a post with a receipt
-- is refused.
--
-- One table, as 20261221052957 says why. The alter takes ACCESS EXCLUSIVE on deploys, which no
-- long read holds, and the two unique indexes are built in this transaction. The ids of deploys
-- come from one sequence, so it holds no more rows than the sequence has given. dispatch deploys
-- answers only the rows its caller can see, so its highest id on 2027-01-01 at 05:10Z, 10,223
-- (theorem-labs/agent-infra; cybermonklabs/legion's was 10,051), shows the sequence had given at
-- least that many. Each row is under 1 KiB, so deploys stays below store.LargeTableBytes (64 MiB)
-- up to 65,536 rows, six times that count, and this rests on that margin. The inline checks of
-- the new columns scan the stored rows under that lock, which every row passes with nulls, in
-- about the time of the index builds. deploys_receipt_whole is declared not valid, as
-- store/README.md asks of a constraint added in the release whose code depends on it.
--
-- The way back is an image rollback alone, before the switch. By hand, with no process of this
-- release serving, run 20270101022739_deploys_current_and_receipts.down.sql.
set local lock_timeout = '500ms';
alter table deploys
    add column current boolean not null default false,
    add column receipt_repository_id bigint check (receipt_repository_id >= 1),
    add column receipt_run_id bigint check (receipt_run_id >= 1),
    add column receipt_run_attempt bigint check (receipt_run_attempt >= 1),
    add column record_key text check (record_key ~ '^[a-z0-9-]{1,64}$'),
    add column archive_digest text check (archive_digest ~ '^sha256:[0-9a-f]{64}$'),
    add column order_outcome text check (order_outcome in ('current', 'superseded', 'same_clock', 'order_unresolved')),
    add column receipt_stored_at timestamptz,
    add constraint deploys_receipt_whole check (num_nulls(receipt_repository_id, receipt_run_id, receipt_run_attempt,
        record_key, archive_digest, order_outcome, receipt_stored_at) in (0, 7)) not valid;

update deploys set current = true
where id in (select distinct on (repo, program) id from deploys order by repo, program, deployed_at desc, id desc);

-- squawk-ignore require-concurrent-index-creation
create unique index deploys_current_pair on deploys (repo, program) where current;

-- squawk-ignore require-concurrent-index-creation
create unique index deploys_receipt_key
    on deploys (repo, program, receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key)
    where receipt_run_id is not null;

-- dispatch_reader reads a column only once a migration grants it by name
-- (20261224052013_dispatch_reader_columns), and none of these columns holds a credential: whether
-- a row is current, an Apply's workflow identifiers, its archive digest, what the write observed
-- about the order, and a time. The block returns where the role is absent, as every migration that
-- grants it does.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (current, receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key, archive_digest,
    order_outcome, receipt_stored_at) on public.deploys to dispatch_reader;
end
$$;
