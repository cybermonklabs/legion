-- Both columns have constant defaults: earlier rows read 0 without a table rewrite. Earlier
-- processes name their insert/select columns. A, B and C still advertise 0; only the build that
-- installs the active close advertises 1. The arrival gate is a new two-key advisory identity
-- ("GRPA", 0; store.GraphArrivalGateNamespace and GraphArrivalGateKey), not the owner-lock gate.
-- No graph table is altered. The preceding migration creates these side tables before any build
-- can write them.
alter table public.server_processes add column graph_transaction_protocol integer not null default 0;
alter table public.dashboard_builds add column graph_transaction_protocol integer not null default 0;

-- A dashboard publish keeps its own 60-second boot deadline, without a new retry or timeout.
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

-- BEFORE INSERT also fires for INSERT ... ON CONFLICT DO UPDATE: every old publish,
-- registration and lapsed/pruned process's readmission is an arrival. A plain heartbeat UPDATE
-- fires neither trigger. A publication later holds this same arrival gate shared.
create trigger dashboard_builds_graph_legacy_arrival before insert on public.dashboard_builds
  for each row when (new.graph_transaction_protocol < 1) execute function public.graph_legacy_build_arrival();
create trigger server_processes_graph_legacy_arrival before insert on public.server_processes
  for each row when (new.graph_transaction_protocol < 1) execute function public.graph_legacy_process_arrival();
