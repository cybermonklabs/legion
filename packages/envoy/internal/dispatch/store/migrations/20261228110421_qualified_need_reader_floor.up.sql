-- INFRA-3570: a Dispatch process below block schema 25 cannot register while a stored plan needs
-- another issue (packages/envoy/ARCHITECTURE.md: deploy Dispatch readers and writers that understand
-- qualified plan references to every replica, and a plan writer and a relationship writer validate
-- the same graph under the same dependency lock).
--
-- A plan task's qualified need (workflowstore.TaskNeed, stored in workflow_nodes.attributes under
-- tasks[*].qualified_needs[*]) can name another issue, and the wait graph
-- (workflowstore.NewDependencyGraph) then has an edge between two issues that no issue link holds.
-- Block schema 25 is the first whose relationship writer (parent and blocked_by changes, through
-- api's assertNoWaitPath) walks that graph. A build below 25 reads no qualified need, and its
-- relationship writer walks issue links alone, so beside such a need it accepts a link that closes
-- a cycle through the need. So this trigger refuses the registration of a process whose
-- server_processes.schema_version, the block schema it reads (pmdoc.SchemaVersion), is below 25
-- while any stored plan holds a need into another issue. A build at 25 or later never runs it (the
-- trigger's WHEN). A build that predates the column (20261101030537) names no schema_version, so
-- its row reads the default 0 and is refused too; its row also reads owner-lock protocol 0, and
-- server_processes_owner_lock_legacy_arrival, which fires first because BEFORE triggers fire in
-- name order, refuses it already.
--
-- Every earlier build registers in server_processes before it serves (20261115200014's comment).
-- A registration is an `insert ... on conflict (instance) do update`, which fires BEFORE INSERT
-- whether or not the row exists, and so is the return of a lapsed registration (processes' renew,
-- through admit). A refused fresh registration ends the process (its main exits 1). A refused
-- return is logged and tried again at the next heartbeat while the process keeps serving, and a
-- heartbeat of a live row is an UPDATE, which no INSERT trigger sees. So this floor keeps an
-- earlier build out of the fleet; it does not stop a process that registered before the first
-- such need was stored. For that process api's plan route and a take of a task that needs another
-- issue read the fleet (qualified_need_fleet_shares_graph, below) and refuse while its row is in
-- the window.
--
-- Which plans count: every stored plan node, not only the newest plan of each issue that the wait
-- graph reads (workflowstore.NewestPlan). A read that picked the newest plan would copy the Go
-- reader's order into SQL, and a drift between the two would refuse too little. Counting every plan
-- refuses too much only where an older plan of an issue named another issue and its newest plan
-- does not, which keeps an earlier build out a little longer. A need that names the plan's own
-- issue (attributes->>'issue', the issue api's resolvePlanNeed compares a need with) adds no edge
-- between issues, and a build at 25 writes such needs with no further gate, so it does not count.
-- A need whose issue is missing, or a plan with no issue, counts. A tasks or qualified_needs value
-- that is not an array reads as none, so a malformed row cannot fail a registration with a JSON
-- error. Earlier versions of a plan's tasks kept as value tuples in workflow_tuples are not read:
-- no wait graph reads them. The read scans every plan node, and it runs only for a registration
-- below 25.
--
-- The race with a plan write: before it reads, the function takes, exclusively, the deployment
-- dependency lock (pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0),
-- api's lockDeploymentIssueDependencies), which a plan writer and a relationship writer of a build
-- at 25 hold until they commit. A registration that arrives while a plan write that adds such a
-- need is in flight waits until that write commits or rolls back. Its read is a statement of its
-- own and, under READ COMMITTED (the isolation every Dispatch session runs at), takes a snapshot
-- after the wait, so it sees the need the write committed. A plan write that starts after the
-- registration took the lock waits until the registration commits.
--
-- The wait is bounded by the function's lock_timeout, 5 seconds, restored as the function returns,
-- after which the insert fails with 55P03 lock_not_available, as owner_lock_legacy_registration's
-- wait was (20261115200014): the registration holds the registry's lock (processes.registryLock)
-- while it waits, and every process's heartbeat takes that lock under a bound of 2 seconds. No
-- Dispatch path takes the registry's lock while it holds the dependency lock: the registry's lock is
-- taken first, in a transaction of its own, by a registration, a heartbeat and the dashboard prune,
-- and the dependency lock by the request transactions of the plan and relationship writers, which
-- take no registry lock. So the two locks are always taken in one order.
--
-- Every name is written with its schema, and every function it calls with pg_catalog: the function
-- runs under the caller's search_path, and a login that can create objects in schema public must
-- not be able to put a name of its own ahead of these.
--
-- Rolled back to a build that does not carry this migration, the functions and the trigger stay;
-- a build below 25 is then refused while such a need is stored, which is the point. The .down.sql
-- removes all three.
--
-- Locks: CREATE TRIGGER holds server_processes SHARE ROW EXCLUSIVE until the migration commits, so
-- a registration's insert and a heartbeat's update wait for that commit; reads do not. CREATE
-- FUNCTION locks no table, and the migration runs neither function.
create function public.qualified_need_reader_floor() returns trigger
language plpgsql
set lock_timeout = '5s'
as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  if exists (
    select
    from public.workflow_nodes node
    cross join lateral pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(node.attributes -> 'tasks') = 'array'
        then node.attributes -> 'tasks' else '[]'::pg_catalog.jsonb end) as task (body)
    cross join lateral pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(task.body -> 'qualified_needs') = 'array'
        then task.body -> 'qualified_needs' else '[]'::pg_catalog.jsonb end) as need (body)
    where node.kind = 'plan'
      and (need.body ->> 'issue') is distinct from (node.attributes ->> 'issue')
  ) then
    raise exception using
      errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a process at block schema %s, below the qualified-need floor 25: a stored plan needs work of another issue, which a build below block schema 25 does not read; use a build at block schema 25 or later (the qualified-need floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name, new.schema_version);
  end if;
  return new;
end $$;

-- The fleet read: true while every process of the fleet walks the graph that holds needs into
-- other issues, false while a server_processes row below block schema 25 has heartbeated within
-- window_secs. Callers pass processes.PruneAge (10 minutes), not processes.LiveWindow (15
-- seconds), as owner_lock_fleet_read's callers do for a row at owner-lock protocol 0
-- (20261115200014): a process whose heartbeat lapsed may still serve, so its row counts until the
-- prune loop deletes it. A row at schema_version 0, a build that predates the column, counts. A
-- null window counts every row below 25, so a caller's mistake refuses rather than admits.
--
-- Two callers, and only one holds the deployment dependency lock:
--   - api's plan route (resolvePlanNeed, api/plan_dependencies.go), before it adds a need into
--     another issue, which it then refuses with PLAN_INPUT. It reads while it holds the deployment
--     dependency lock and holds it until it commits, and a registration below 25 holds the same
--     lock from its BEFORE INSERT trigger (qualified_need_reader_floor) until it commits its row.
--     Whichever commits first, the other waited for the lock and then reads what it committed:
--     the plan route reads the row and refuses the need, or the registration reads the need and is
--     refused. Volatile, the default, written out because that read rests on it: under READ
--     COMMITTED a volatile function takes a snapshot of its own for its statement, so a call made
--     after the lock wait sees a row committed during it.
--   - a take of a task that needs another issue, local or outside (api's Take,
--     requireFleetSharesTaskNeeds in api/qualified_need_fleet.go), which it then refuses with 503
--     TASK_TAKE_FLEET_BEHIND. It reads without the dependency lock, on purpose: a take holds owner
--     locks, which a dependency write takes after the dependency locks, and api's
--     TestQualifiedTaskDependencyUsesOriginalAttempt requires that a take does not wait on that
--     lock. The need it reads is already stored, so the trigger already refuses every registration
--     below 25 that could commit after this read.
--
-- A process below 25 that registered before the need was stored keeps its row in the window while
-- it heartbeats: a heartbeat within LiveWindow is an UPDATE, LiveWindow is shorter than the
-- window, and a heartbeat after LiveWindow returns through the registration's insert, which the
-- trigger refuses while a need is stored. Not covered: a process below 25 whose heartbeat failed
-- for over PruneAge while it kept serving. The prune loop deletes its row, so this read no longer
-- counts it, and its return is refused, but d8e9c87e only logs a refused return and serves on
-- (processes.Registration.beat and renew at d8e9c87e,
-- packages/envoy/internal/dispatch/processes/processes.go:661-722).
--
-- Locks: an ACCESS SHARE read of server_processes; it takes no lock of its own.
create function public.qualified_need_fleet_shares_graph(window_secs double precision)
returns boolean
language sql volatile as $$
  select not exists (
    select from public.server_processes
    where schema_version < 25
      and (window_secs is null
        or heartbeat_at > pg_catalog.now() - pg_catalog.make_interval(secs => window_secs)))
$$;

create trigger server_processes_qualified_need_reader_floor before insert on public.server_processes
  for each row when (new.schema_version < 25) execute function public.qualified_need_reader_floor();
