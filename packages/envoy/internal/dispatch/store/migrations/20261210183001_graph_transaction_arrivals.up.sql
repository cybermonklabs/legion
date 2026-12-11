-- Both columns have constant defaults: earlier rows read 0 without a table rewrite. Earlier
-- processes name their insert/select columns. No build of this tree writes either column, so every
-- row reads 0. The arrival gate is a new two-key advisory identity
-- ("GRPA", 0; store.GraphArrivalGateNamespace and GraphArrivalGateKey), not the owner-lock gate.
-- No graph table is altered. The preceding migration creates these side tables before any build
-- can write them.
-- squawk-ignore prefer-bigint-over-int -- Protocol selector, not an unbounded row counter.
alter table public.server_processes add column graph_transaction_protocol integer not null default 0;
-- squawk-ignore prefer-bigint-over-int -- Protocol selector, not an unbounded row counter.
alter table public.dashboard_builds add column graph_transaction_protocol integer not null default 0;

-- Every current build's dashboard publish (dashboard.Publish) inserts its dashboard_builds row with
-- graph_transaction_protocol 0, so dashboard_builds_z_graph_legacy_arrival runs this function,
-- which takes the gate, and the publish holds the gate until its transaction commits, after its
-- asset write. A registration or lapsed readmission that overlaps it waits up to
-- graph_legacy_process_arrival's 5 s lock_timeout and then fails with 55P03. The publish's own wait
-- has no bound here: it keeps its 60-second boot deadline, without a new retry or timeout.
create function public.graph_legacy_build_arrival() returns trigger language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1196576833, 0);
  insert into public.graph_legacy_arrivals (kind, id, seen_at)
    values ('build', new.build, pg_catalog.clock_timestamp())
  on conflict (kind, id) do update
    set arrival_id = excluded.arrival_id, seen_at = excluded.seen_at;
  update public.graph_head_state set phase = 'reconciling' where singleton and phase = 'complete';
  return new;
end $$;

-- Registration holds the registry lock that heartbeats also take. Bound its wait here as the
-- owner-lock arrival protocol does. The function setting is restored on return. A failed fresh
-- registration ends boot; a lapsed process's heartbeat retries readmission on its next tick.
create function public.graph_legacy_process_arrival() returns trigger language plpgsql
set lock_timeout = '5s' as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1196576833, 0);
  insert into public.graph_legacy_arrivals (kind, id, seen_at)
    values ('process', new.instance::text, pg_catalog.clock_timestamp())
  on conflict (kind, id) do update
    set arrival_id = excluded.arrival_id, seen_at = excluded.seen_at;
  update public.graph_head_state set phase = 'reconciling' where singleton and phase = 'complete';
  return new;
end $$;

-- BEFORE INSERT also fires for INSERT ... ON CONFLICT DO UPDATE: every publish, registration and
-- lapsed/pruned process's readmission whose row advertises protocol 0, as every build of this tree
-- does, is an arrival. A plain heartbeat UPDATE fires neither trigger.
--
-- Postgres fires the BEFORE INSERT triggers of a table in the order of their names, and each of
-- these two must fire after its table's owner lock arrival trigger
-- (dashboard_builds_owner_lock_legacy_arrival, server_processes_owner_lock_legacy_arrival,
-- 20261115200014): hence the z_ in each name. An arrival that waits for the owner lock gate then
-- holds no graph arrival gate, so a second arrival queues behind it at the owner lock gate, under
-- that gate's own bounds, as it did before these triggers. Fired first, these would hold the
-- graph arrival gate for as long as the arrival waits for the owner lock gate, and a registration
-- behind it would be refused here at 5 seconds instead. A rename that sorts either name before
-- its owner lock trigger breaks this.
create trigger dashboard_builds_z_graph_legacy_arrival before insert on public.dashboard_builds
  for each row when (new.graph_transaction_protocol < 1) execute function public.graph_legacy_build_arrival();
create trigger server_processes_z_graph_legacy_arrival before insert on public.server_processes
  for each row when (new.graph_transaction_protocol < 1) execute function public.graph_legacy_process_arrival();
