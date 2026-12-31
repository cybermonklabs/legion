-- 20261229064715_deploy_receipts.up.sql
--
-- One deploys row for each eligible Apply that its recorder posts with a receipt, and a current
-- deploy for each repository and program that a later post never moves back to an older build
-- (delivery/deploy_receipts.go, delivery/deploy_current.go). deploys stays the one history table.
--
--   deploy_current     one row per (repo, program) with a deploy: deploy_id, the deploys row that
--                      is current. Every writer of this release sets it in the transaction of its
--                      write, under the pair's writer lock: the route's insert, with or without a
--                      receipt, and the delivery reconcile's insert or rerun. For a pair that holds
--                      no receipt it names the greatest (deployed_at, id), recomputed at each write;
--                      for a pair that holds one, a receipt row moves it only with a strictly later
--                      Apply completion. The migration fills it from the deploys this release's
--                      reader picks today, the greatest (deployed_at, id) of each pair.
--   deploy_receipts    one row per receipt: deploy_id, the deploys row it names, at most one receipt
--                      per row; the durable key (origin_repository_id, run_id, run_attempt,
--                      record_key, repo, program), unique; archive_digest; order_outcome, what the
--                      write observed (current, superseded, same_clock or order_unresolved); and
--                      stored_at.
--   deploy_current_switch
--                      one row once an operator switched the current reads to deploy_current and
--                      admitted receipts, together, for every server (envoy-dispatch deploy-pointer
--                      switch); no row before. Until then current reads the greatest (deployed_at,
--                      id) of deploys, as the release before this one does, and a post with a
--                      receipt is refused.
--
-- The tables are new. The release before this one neither reads nor writes them, so its deploy
-- writes leave deploy_current behind; the switch reconciles every pair under the writers' locks and
-- refuses while one disagrees. The foreign keys hold SHARE ROW EXCLUSIVE on deploys while the
-- migration commits, so a deploy write waits for it and no read does.
--
-- The way back is an image rollback alone, before the switch. By hand, with no process of this
-- release serving, run 20261229064715_deploy_receipts.down.sql.
create table deploy_current (
    repo text not null,
    program text not null,
    deploy_id bigint not null references deploys (id) on delete cascade,
    primary key (repo, program)
);

create table deploy_receipts (
    deploy_id bigint primary key references deploys (id) on delete cascade,
    repo text not null,
    program text not null,
    origin_repository_id bigint not null check (origin_repository_id >= 1),
    run_id bigint not null check (run_id >= 1),
    run_attempt bigint not null check (run_attempt >= 1),
    record_key text not null check (record_key ~ '^[a-z0-9-]{1,64}$'),
    archive_digest text not null check (archive_digest ~ '^sha256:[0-9a-f]{64}$'),
    order_outcome text not null check (order_outcome in ('current', 'superseded', 'same_clock', 'order_unresolved')),
    stored_at timestamptz not null default now()
);

create unique index deploy_receipts_key on deploy_receipts (origin_repository_id, run_id, run_attempt, record_key, repo, program);

create index deploy_receipts_pair on deploy_receipts (repo, program);

create table deploy_current_switch (
    singleton boolean primary key default true check (singleton),
    switched_at timestamptz not null default now()
);

insert into deploy_current (repo, program, deploy_id)
select distinct on (repo, program) repo, program, id
from deploys
order by repo, program, deployed_at desc, id desc;

-- dispatch_reader reads a column only once a migration grants it by name
-- (20261224052013_dispatch_reader_columns), and none of these columns holds a credential: a
-- repository, a program, a deploys row id, an Apply's workflow identifiers, its archive digest,
-- what the write observed about the order, and two times. The block returns where the role is absent,
-- as every migration that grants it does.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (repo, program, deploy_id) on public.deploy_current to dispatch_reader;
  grant select (deploy_id, repo, program, origin_repository_id, run_id, run_attempt, record_key,
    archive_digest, order_outcome, stored_at) on public.deploy_receipts to dispatch_reader;
  grant select (singleton, switched_at) on public.deploy_current_switch to dispatch_reader;
end
$$;
