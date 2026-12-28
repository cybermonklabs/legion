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
-- asset write. The publish waits for the gate with no bound of its own here: it keeps its 60-second
-- boot deadline, without a new retry or timeout. A registration or lapsed readmission that overlaps
-- it never waits for the gate: graph_legacy_process_arrival refuses it at once with GX012.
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

-- A registration, and a lapsed process's readmission, inserts its row while it holds the registry
-- lock (processes.registryLock), which every live process's heartbeat takes within a 2-second
-- bound. So it never waits for the gate while it holds that lock: it only tries the gate, and where
-- another transaction holds it, such as a dashboard publish through its asset write, it raises
-- GX012 at once, whose message names the gate. processes.Register takes GX012 as a refusal and
-- tries again, after its transaction has released the registry lock, within its admission bound;
-- a build without that retry ends its boot. A lapsed process's heartbeat retries readmission on
-- its next tick. Every error after the gate is raised unchanged.
create function public.graph_legacy_process_arrival() returns trigger language plpgsql as $$
begin
  if not pg_catalog.pg_try_advisory_xact_lock(1196576833, 0) then
    raise exception using errcode = 'GX012',
      message = 'the graph arrival gate is held by another arrival, such as a dashboard publish';
  end if;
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
-- 20261115200014): hence the z_ in each name. Since 20261221082654 retired the owner lock gate,
-- those triggers refuse owner-lock protocol 0 at once (23514), without taking a gate or writing
-- a mark. Firing them first preserves that refusal even when another transaction holds the graph
-- arrival gate. Owner-lock protocol 1 bypasses them and still reaches the graph arrival trigger
-- when the row advertises graph transaction protocol 0.
create trigger dashboard_builds_z_graph_legacy_arrival before insert on public.dashboard_builds
  for each row when (new.graph_transaction_protocol < 1) execute function public.graph_legacy_build_arrival();
create trigger server_processes_z_graph_legacy_arrival before insert on public.server_processes
  for each row when (new.graph_transaction_protocol < 1) execute function public.graph_legacy_process_arrival();

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (graph_transaction_protocol) on public.dashboard_builds to dispatch_reader;
  grant select (graph_transaction_protocol) on public.server_processes to dispatch_reader;
end
$$;
